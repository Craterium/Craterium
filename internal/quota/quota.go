// Package quota enforces per-server disk quotas: a limit on how much a
// server's folder (worlds, plugins, logs, everything in it) may hold.
// Backups are stored outside the folder (<data>/backups on each node) and do
// not count.
//
// The limit is soft. Hard limits need the file system's help (XFS or ext4
// project quotas, or a loop device per server), which needs root and setup on
// every node, and Docker's --storage-opt size does not apply to the bind
// mount a server's folder is. So the panel does what it can without that:
//
//   - It measures each folder in the background, not on every request: every
//     10 minutes for servers with a quota (2 minutes while a running one is
//     above the warning threshold), every 30 minutes for the others, at most
//     one walk per node at a time, and on demand (the refresh button, a start
//     of a server over its quota). A walk only lists folders and stats files.
//   - Between walks it adds what the panel itself writes (uploads, editor
//     saves, plugin installs, extracted archives, SFTP on the local node) to
//     the last measurement, so checks never need a walk of their own.
//   - Everything the panel writes is checked first and refused when it would
//     go over the quota (Reserve, Left, Grow).
//   - The world grows by itself while the server runs: past the warning
//     threshold the panel notifies; over the quota it notifies, refuses starts
//     and, only when the server is set to, stops it after a grace period.
//
// When a node cannot measure (an agent built before the disk.usage file
// operation) the usage is unknown and nothing is refused on its account.
package quota

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Node is what the service needs of a node's runtime (nodes.Runtime has it).
// Measuring needs Sizer too; a node without it reports no usage.
type Node interface {
	Status(id string) (serverrt.State, time.Time)
	Stop(id string) error
	Note(id, format string, a ...any)
}

// Sizer measures a server's folder (nodes.Local, agentlink.Remote). It
// returns backupfs.ErrSizeUnknown when the node cannot (an older agent).
type Sizer interface {
	ServerSize(ctx context.Context, serverID string) (int64, error)
}

// Servers lists and loads server records (*store.Store).
type Servers interface {
	Servers(ctx context.Context) ([]*store.Server, error)
	Server(ctx context.Context, id string) (*store.Server, error)
}

// States of a server's disk usage, for the UI.
const (
	StateUnknown = "unknown" // not measured (yet), or the node cannot
	StateOK      = "ok"
	StateWarning = "warning" // at or above the warning threshold
	StateOver    = "over"
)

// Status is a server's disk usage as last measured, plus what the panel wrote
// since.
type Status struct {
	// QuotaBytes is 0 for unlimited.
	QuotaBytes int64 `json:"quota_bytes"`
	// UsedBytes is -1 when unknown.
	UsedBytes  int64      `json:"used_bytes"`
	MeasuredAt *time.Time `json:"measured_at"`
	State      string     `json:"state"`
	// WarnPercent is the warning threshold.
	WarnPercent int `json:"warn_percent"`
	// Note explains an unknown usage ("the node's agent is too old ...").
	Note string `json:"note,omitempty"`
	// OverSince is when the server was first seen over its quota.
	OverSince *time.Time `json:"over_since,omitempty"`
	// StopAt is when a running server over its quota will be stopped (only
	// with a stop grace set).
	StopAt *time.Time `json:"stop_at,omitempty"`
}

// Error refuses a write or a start that the quota does not allow.
type Error struct {
	Used  int64 // bytes in the folder (estimate)
	Quota int64
	Need  int64 // bytes the write adds; 0 for a start
	Start bool
	// Restore: Need is what a backup holds (it replaces the folder).
	Restore bool
}

func (e *Error) Error() string {
	h := backupfs.HumanBytes
	if e.Restore {
		return fmt.Sprintf("This backup holds %s, more than the server's disk quota of %s. Ask an admin to raise the quota to restore it", h(e.Need), h(e.Quota))
	}
	if e.Start {
		return fmt.Sprintf("The server is over its disk quota: its folder holds %s of %s. Delete files (old worlds, logs, archives) or ask an admin to raise the quota, then start it", h(e.Used), h(e.Quota))
	}
	left := max(e.Quota-e.Used, 0)
	return fmt.Sprintf("This would exceed the server's disk quota: %s of %s used, %s left, and this needs %s. Delete files (old worlds, logs, archives) or ask an admin to raise the quota", h(e.Used), h(e.Quota), h(left), h(e.Need))
}

// Defaults.
const (
	DefaultInterval     = 10 * time.Minute
	DefaultWarnPercent  = 90
	nearInterval        = 2 * time.Minute  // running and above the warning threshold
	idleInterval        = 30 * time.Minute // no quota: only for the usage shown
	failedRetry         = 5 * time.Minute
	unsupportedRetry    = 30 * time.Minute
	staleAfter          = 15 * time.Second // a changed folder is measured again after this
	refreshMin          = 10 * time.Second // on-demand measurements at most this often
	startRecheck        = 30 * time.Second // a start over the quota measures again if older
	defaultSyncTimeout  = 30 * time.Second
	defaultWalkTimeout  = 3 * time.Minute
	defaultTick         = 30 * time.Second
	overClearPercent    = 98 // "over" ends below this share of the quota
	warnClearPercentGap = 5  // "warning" ends this many points below the threshold
)

// Service measures folders and enforces quotas.
type Service struct {
	st   Servers
	node func(nodeID string) Node
	log  *slog.Logger

	// Notify gets server.disk_warning and server.disk_over (nil: none).
	Notify *notify.Bus
	// Interval is how often a server with a quota is measured.
	Interval time.Duration
	// WarnPercent is the warning threshold in percent of the quota.
	WarnPercent int

	tick        time.Duration
	syncTimeout time.Duration // a check that has to measure first waits this long
	walkTimeout time.Duration // one measurement
	now         func() time.Time

	mu      sync.Mutex
	entries map[string]*entry
	slots   map[string]chan struct{} // one walk per node at a time
	workers map[string]bool          // nodes with a background worker running
}

type entry struct {
	used        int64     // bytes at the last measurement
	at          time.Time // last successful measurement
	tried       time.Time // last attempt, successful or not
	delta       int64     // bytes the panel wrote (or reserved) since
	err         string    // last attempt failed
	unsupported bool      // the node cannot measure
	stale       bool      // changed in a way delta does not track (deletes, restores)
	busy        chan struct{}

	warned    bool
	over      bool
	overSince time.Time
	stopped   bool
}

// New makes a service. node returns a node's runtime, or nil.
func New(st Servers, node func(nodeID string) Node, log *slog.Logger) *Service {
	return &Service{
		st: st, node: node, log: log,
		Interval: DefaultInterval, WarnPercent: DefaultWarnPercent,
		tick: defaultTick, syncTimeout: defaultSyncTimeout, walkTimeout: defaultWalkTimeout, now: time.Now,
		entries: map[string]*entry{}, slots: map[string]chan struct{}{}, workers: map[string]bool{},
	}
}

func (s *Service) entryLocked(id string) *entry {
	e, ok := s.entries[id]
	if !ok {
		e = &entry{}
		s.entries[id] = e
	}
	return e
}

func (s *Service) warnPercent() int {
	if s.WarnPercent <= 0 || s.WarnPercent > 100 {
		return DefaultWarnPercent
	}
	return s.WarnPercent
}

// ---- measuring ----

// measure walks a server's folder on its node. Concurrent calls for one
// server share one walk; walks on one node run one after the other.
func (s *Service) measure(ctx context.Context, v *store.Server) {
	s.mu.Lock()
	e := s.entryLocked(v.ID)
	if e.busy != nil {
		ch := e.busy
		s.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
		}
		return
	}
	done := make(chan struct{})
	e.busy = done
	slot, ok := s.slots[v.NodeID]
	if !ok {
		slot = make(chan struct{}, 1)
		s.slots[v.NodeID] = slot
	}
	s.mu.Unlock()

	var size int64
	var deltaAtStart int64
	err := func() error {
		n := s.node(v.NodeID)
		if n == nil {
			return errors.New("the node is offline")
		}
		sz, ok := n.(Sizer)
		if !ok {
			return backupfs.ErrSizeUnknown
		}
		select {
		case slot <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		defer func() { <-slot }()
		s.mu.Lock()
		deltaAtStart = e.delta
		s.mu.Unlock()
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.walkTimeout)
		defer cancel()
		var err error
		size, err = sz.ServerSize(wctx, v.ID)
		return err
	}()

	s.mu.Lock()
	now := s.now()
	e.tried = now
	switch {
	case err == nil:
		// writes during the walk may or may not be in size: keep them counted
		e.used, e.at, e.err, e.unsupported, e.stale = size, now, "", false, false
		e.delta -= deltaAtStart
	case errors.Is(err, backupfs.ErrSizeUnknown):
		e.unsupported, e.err = true, ""
	default:
		e.err = err.Error()
	}
	e.busy = nil
	close(done)
	s.mu.Unlock()
	if err != nil && !errors.Is(err, backupfs.ErrSizeUnknown) && ctx.Err() == nil {
		s.log.Debug("measure server folder", "server", v.ID, "err", err)
	}
}

// known returns the usage (measurement plus writes since) and whether there
// is a measurement at all. Callers hold s.mu.
func (e *entry) known() (int64, bool) {
	if e == nil || e.at.IsZero() {
		return 0, false
	}
	return max(e.used+e.delta, 0), true
}

// ensure measures v when it never was (or is marked changed), waiting at most
// syncTimeout. It returns the usage and whether it is known.
func (s *Service) ensure(ctx context.Context, v *store.Server, maxAge time.Duration) (int64, bool) {
	s.mu.Lock()
	e := s.entryLocked(v.ID)
	need := e.at.IsZero() || e.stale || (maxAge > 0 && s.now().Sub(e.at) > maxAge)
	// a node that cannot measure is not asked on every request
	if e.unsupported && s.now().Sub(e.tried) < unsupportedRetry {
		need = false
	}
	s.mu.Unlock()
	if need {
		mctx, cancel := context.WithTimeout(ctx, s.syncTimeout)
		s.measure(mctx, v)
		cancel()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries[v.ID].known()
}

// ---- checks for what the panel writes ----

// Reservation is space taken from a server's quota for a write in progress.
// A nil *Reservation is valid (no quota, or usage unknown).
type Reservation struct {
	s  *Service
	id string
	n  int64
}

// Done settles the reservation with the bytes the write really added (0 when
// it failed).
func (r *Reservation) Done(actual int64) {
	if r == nil {
		return
	}
	r.s.mu.Lock()
	if e, ok := r.s.entries[r.id]; ok {
		e.delta += actual - r.n
	}
	r.s.mu.Unlock()
}

// Reserve checks that n more bytes fit in v's quota and counts them until the
// next measurement. Concurrent writes each reserve, so together they cannot
// overshoot. It returns *Error when they do not fit; nil, nil when v has no
// quota or its usage is unknown.
func (s *Service) Reserve(ctx context.Context, v *store.Server, n int64) (*Reservation, error) {
	q := v.DiskQuotaBytes()
	if s == nil || q == 0 {
		return nil, nil
	}
	if _, ok := s.ensure(ctx, v, 0); !ok {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entryLocked(v.ID)
	used, ok := e.known()
	if !ok {
		return nil, nil
	}
	if n > 0 && used+n > q {
		return nil, &Error{Used: used, Quota: q, Need: n}
	}
	e.delta += n
	return &Reservation{s: s, id: v.ID, n: n}, nil
}

// Left is the space left in v's quota (possibly negative), for writes whose
// size is only known while they run (extract, compress). ok is false without
// a quota or a known usage.
func (s *Service) Left(ctx context.Context, v *store.Server) (left int64, ok bool) {
	q := v.DiskQuotaBytes()
	if s == nil || q == 0 {
		return 0, false
	}
	used, ok := s.ensure(ctx, v, 0)
	if !ok {
		return 0, false
	}
	return q - used, true
}

// Grow takes n bytes for a write that is happening now (SFTP). It never
// measures: without a known usage the write is allowed.
func (s *Service) Grow(id string, quota, n int64) error {
	if s == nil || quota <= 0 || n <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entryLocked(id)
	used, ok := e.known()
	if !ok {
		return nil
	}
	if used+n > quota {
		return &Error{Used: used, Quota: quota, Need: n}
	}
	e.delta += n
	return nil
}

// Added counts n bytes the panel wrote without a reservation (an archive
// extracted up to Left).
func (s *Service) Added(id string, n int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if e, ok := s.entries[id]; ok && !e.at.IsZero() {
		e.delta += n
	}
	s.mu.Unlock()
}

// Changed marks v's folder as changed in a way the panel did not count
// (files deleted, a backup restored, an SFTP session ended): it is measured
// again soon, and before the next check that needs it.
func (s *Service) Changed(id string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.entryLocked(id).stale = true
	s.mu.Unlock()
}

// Forget drops what is known about a deleted server.
func (s *Service) Forget(id string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	delete(s.entries, id)
	s.mu.Unlock()
}

// CheckStart refuses to start a server that is over its quota. A server
// that looks over is measured again first (files may have been deleted over
// SFTP or by the server itself), unless that was just done.
func (s *Service) CheckStart(ctx context.Context, v *store.Server) error {
	q := v.DiskQuotaBytes()
	if s == nil || q == 0 {
		return nil
	}
	used, ok := s.ensure(ctx, v, 0)
	if !ok || used <= q {
		return nil
	}
	if used, ok = s.ensure(ctx, v, startRecheck); !ok || used <= q {
		return nil
	}
	return &Error{Used: used, Quota: q, Start: true}
}

// CheckRestore refuses a backup that does not fit v's quota. A restore
// replaces the whole folder, so only what the backup holds counts: unpacked,
// or, for backups that did not record it, the archive's size (it unpacks to
// at least that much).
func (s *Service) CheckRestore(_ context.Context, v *store.Server, unpacked, packed int64) error {
	q := v.DiskQuotaBytes()
	if s == nil || q == 0 {
		return nil
	}
	need := unpacked
	if need <= 0 {
		need = packed
	}
	if need > q {
		return &Error{Quota: q, Need: need, Restore: true}
	}
	return nil
}

// ---- status ----

// Status is v's usage as known now; it never measures.
func (s *Service) Status(v *store.Server) Status {
	st := Status{QuotaBytes: v.DiskQuotaBytes(), UsedBytes: -1, State: StateUnknown, WarnPercent: DefaultWarnPercent}
	if s == nil {
		return st
	}
	st.WarnPercent = s.warnPercent()
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[v.ID]
	used, ok := e.known()
	switch {
	case ok:
		at := e.at
		st.UsedBytes, st.MeasuredAt = used, &at
		st.State = s.stateOf(used, st.QuotaBytes)
	case e != nil && e.unsupported:
		st.Note = "This node's agent cannot measure server folders. Update the agent to see the usage and enforce the quota on the server's own growth."
	case e != nil && e.err != "":
		st.Note = "The folder could not be measured: " + e.err + "."
	}
	if e != nil && e.over && !e.overSince.IsZero() && st.State == StateOver {
		since := e.overSince
		st.OverSince = &since
		if v.DiskStopMinutes > 0 && !e.stopped {
			at := since.Add(time.Duration(v.DiskStopMinutes) * time.Minute)
			st.StopAt = &at
		}
	}
	return st
}

func (s *Service) stateOf(used, q int64) string {
	switch {
	case q == 0:
		return StateOK
	case used > q:
		return StateOver
	case used*100 >= q*int64(s.warnPercent()):
		return StateWarning
	}
	return StateOK
}

// Refresh measures v now (at most every few seconds) and returns its status.
func (s *Service) Refresh(ctx context.Context, v *store.Server) Status {
	s.mu.Lock()
	e := s.entryLocked(v.ID)
	recent := !e.stale && !e.tried.IsZero() && s.now().Sub(e.tried) < refreshMin
	s.mu.Unlock()
	if !recent {
		mctx, cancel := context.WithTimeout(ctx, s.walkTimeout)
		s.measure(mctx, v)
		cancel()
		s.evaluate(v)
	}
	return s.Status(v)
}

// ---- background ----

// Run measures servers and watches their growth until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(s.tick)
	defer t.Stop()
	s.Sweep(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Sweep(ctx)
		}
	}
}

// Sweep starts a measurement of every server that is due, one worker per
// node, and evaluates the quota of every server with what is known.
func (s *Service) Sweep(ctx context.Context) {
	list, err := s.st.Servers(ctx)
	if err != nil {
		return
	}
	now := s.now()
	due := map[string][]*store.Server{}
	ids := map[string]bool{}
	s.mu.Lock()
	for _, v := range list {
		ids[v.ID] = true
		if v.InstallState == store.InstallPending {
			continue // no folder yet
		}
		e := s.entryLocked(v.ID)
		if e.busy == nil && s.dueLocked(v, e, now) {
			due[v.NodeID] = append(due[v.NodeID], v)
		}
	}
	for id := range s.entries {
		if !ids[id] {
			delete(s.entries, id)
		}
	}
	var start []string
	for nodeID, vs := range due {
		if s.workers[nodeID] {
			continue // the last round is still walking
		}
		s.workers[nodeID] = true
		start = append(start, nodeID)
		// longest waiting first
		sort.SliceStable(vs, func(a, b int) bool { return s.entries[vs[a].ID].tried.Before(s.entries[vs[b].ID].tried) })
	}
	s.mu.Unlock()

	for _, nodeID := range start {
		vs := due[nodeID]
		go func() {
			defer func() {
				s.mu.Lock()
				delete(s.workers, nodeID)
				s.mu.Unlock()
			}()
			for _, v := range vs {
				if ctx.Err() != nil {
					return
				}
				s.measure(ctx, v)
				s.evaluate(v)
			}
		}()
	}
	for _, v := range list {
		s.evaluate(v)
	}
}

// dueLocked reports whether v should be measured now.
func (s *Service) dueLocked(v *store.Server, e *entry, now time.Time) bool {
	if e.tried.IsZero() {
		return true
	}
	since := now.Sub(e.tried)
	if e.stale {
		return since >= staleAfter
	}
	if e.unsupported {
		return since >= unsupportedRetry
	}
	every := idleInterval
	if q := v.DiskQuotaBytes(); q > 0 {
		every = s.Interval
		if used, ok := e.known(); ok && used*100 >= q*int64(s.warnPercent()) && s.running(v) {
			every = min(every, nearInterval)
		}
	}
	if e.err != "" {
		every = min(every, failedRetry)
	}
	return since >= every
}

func (s *Service) running(v *store.Server) bool {
	n := s.node(v.NodeID)
	if n == nil {
		return false
	}
	st, _ := n.Status(v.ID)
	return st == serverrt.StateRunning || st == serverrt.StateStarting
}

// evaluate notifies when v crosses the warning threshold or its quota, and
// stops it when it stayed over for its grace period.
func (s *Service) evaluate(v *store.Server) {
	q := v.DiskQuotaBytes()
	running := s.running(v)
	now := s.now()
	var events []notify.Event
	stop := false
	s.mu.Lock()
	e := s.entries[v.ID]
	used, ok := e.known()
	if q == 0 || !ok {
		if e != nil && q == 0 {
			e.warned, e.over, e.overSince, e.stopped = false, false, time.Time{}, false
		}
		s.mu.Unlock()
		return
	}
	h := backupfs.HumanBytes
	warn := int64(s.warnPercent())
	pct := float64(used) * 100 / float64(q)
	switch {
	case used > q:
		if !e.over {
			e.over, e.overSince, e.stopped, e.warned = true, now, false, true
			msg := fmt.Sprintf("Its folder holds %s, over its %s quota (%.0f%%). Starts are refused until files are deleted or the quota is raised.", h(used), h(q), pct)
			if v.DiskStopMinutes > 0 {
				msg += fmt.Sprintf(" A running server is stopped after %s over the quota.", minutes(v.DiskStopMinutes))
			}
			events = append(events, notify.Event{Type: notify.ServerDiskOver, ServerID: v.ID, Message: msg})
		}
		grace := time.Duration(v.DiskStopMinutes) * time.Minute
		// only on a measurement taken after the grace began: the folder may
		// have shrunk meanwhile
		if v.DiskStopMinutes > 0 && running && !e.stopped && now.Sub(e.overSince) >= grace && e.at.After(e.overSince) {
			e.stopped = true
			stop = true
		}
	case used*100 >= q*warn:
		if e.over && used*100 < q*overClearPercent {
			e.over, e.overSince, e.stopped = false, time.Time{}, false
		}
		if !e.warned {
			e.warned = true
			events = append(events, notify.Event{Type: notify.ServerDiskWarning, ServerID: v.ID,
				Message: fmt.Sprintf("Its folder holds %s of its %s quota (%.0f%%).", h(used), h(q), pct)})
		}
	default:
		e.over, e.overSince, e.stopped = false, time.Time{}, false
		if used*100 < q*(warn-warnClearPercentGap) {
			e.warned = false
		}
	}
	s.mu.Unlock()

	for _, ev := range events {
		s.Notify.Publish(ev)
	}
	n := s.node(v.NodeID)
	if n == nil {
		return
	}
	if len(events) > 0 && running {
		if events[0].Type == notify.ServerDiskOver {
			n.Note(v.ID, "\x1b[31mDisk quota exceeded:\x1b[0m the folder holds %s of %s. The server keeps running for now, but cannot be started again until it is below the quota.", h(used), h(q))
		} else {
			n.Note(v.ID, "\x1b[33mDisk quota:\x1b[0m the folder holds %s of %s (%.0f%%).", h(used), h(q), pct)
		}
	}
	if stop {
		n.Note(v.ID, "\x1b[31mDisk quota exceeded for %s:\x1b[0m stopping the server (the world is saved). Delete files or raise the quota to start it again.", minutes(v.DiskStopMinutes))
		s.log.Info("stopping server over its disk quota", "server", v.ID, "used", used, "quota", q)
		if err := n.Stop(v.ID); err != nil && !errors.Is(err, serverrt.ErrNotRunning) {
			s.log.Warn("stop server over its disk quota", "server", v.ID, "err", err)
		}
		s.Notify.Publish(notify.Event{Type: notify.ServerDiskOver, ServerID: v.ID, Key: "stopped",
			Message: fmt.Sprintf("Stopped after %s over its disk quota: its folder holds %s of %s.", minutes(v.DiskStopMinutes), h(used), h(q))})
	}
}

func minutes(n int) string {
	if n == 1 {
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", n)
}
