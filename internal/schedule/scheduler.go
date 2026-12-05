// Package schedule runs timed tasks per server: backups, restarts (with an
// optional in-game countdown) and console commands, on cron expressions in the
// panel's schedule time zone. One loop serves every schedule; the next run of
// each is stored, so a restarted panel knows what it missed.
package schedule

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // time zones on hosts without zoneinfo (Windows, slim containers)

	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Runtime is what the scheduler needs from a server's node (nodes.Runtime,
// local or remote).
type Runtime interface {
	Status(id string) (serverrt.State, time.Time)
	Command(id, line string) error
	CanCommand(id string) bool
	Note(id, format string, a ...any)
	Stop(id string) error
	WaitStopped(id string, d time.Duration) bool
	Start(s *serverrt.Server) error
}

// Nodes finds the runtime of a node; nil when the node has no runtime.
type Nodes func(nodeID string) Runtime

// MaxWarnSeconds bounds the restart countdown.
const MaxWarnSeconds = 30 * 60

// ErrRunning is returned by RunNow while the schedule is already running.
var ErrRunning = errors.New("this schedule is running right now")

type Scheduler struct {
	st    *store.Store
	nodes Nodes
	bk    *backup.Service
	log   *slog.Logger
	now   func() time.Time

	wake chan struct{}
	wg   sync.WaitGroup

	mu       sync.Mutex
	ctx      context.Context // set by Start
	loc      *time.Location
	running  map[string]bool        // schedule ids
	serverMu map[string]*sync.Mutex // runs of one server go one after another

	stopTimeout time.Duration
	tick        time.Duration // countdown unit (a second; shorter in tests)

	// Notify gets schedule.failed (nil: none).
	Notify *notify.Bus
	// CanStart refuses a scheduled restart before the server is stopped (its
	// disk quota); nil allows all.
	CanStart func(ctx context.Context, v *store.Server) error
}

// New creates a scheduler for the servers of every node.
func New(st *store.Store, nodes Nodes, bk *backup.Service, log *slog.Logger) *Scheduler {
	return &Scheduler{
		st: st, nodes: nodes, bk: bk, log: log, now: time.Now,
		wake: make(chan struct{}, 1), loc: time.Local, ctx: context.Background(),
		running: map[string]bool{}, serverMu: map[string]*sync.Mutex{},
		stopTimeout: 75 * time.Second, tick: time.Second,
	}
}

// LoadLocation resolves the schedule time zone setting ("" = the panel host's zone).
func LoadLocation(name string) (*time.Location, error) {
	if name == "" {
		return time.Local, nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("unknown time zone %q; use a name like Europe/Berlin or UTC", name)
	}
	return loc, nil
}

// ZoneName names a time zone for people: the IANA name, also for the host's own
// zone ("Local" says nothing), else its offset.
func ZoneName(loc *time.Location) string {
	if loc != time.Local {
		return loc.String()
	}
	if tz := os.Getenv("TZ"); tz != "" && !strings.HasPrefix(tz, ":") {
		return tz
	}
	if p, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if _, name, ok := strings.Cut(p, "zoneinfo/"); ok {
			return name
		}
	}
	return time.Now().In(loc).Format("UTC-07:00")
}

// Location is the time zone cron expressions are evaluated in.
func (s *Scheduler) Location() *time.Location {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loc
}

// SetLocation switches the time zone and plans every schedule again.
func (s *Scheduler) SetLocation(ctx context.Context, loc *time.Location) error {
	s.mu.Lock()
	s.loc = loc
	s.mu.Unlock()
	list, err := s.st.EnabledSchedules(ctx)
	if err != nil {
		return err
	}
	for _, v := range list {
		if err := s.Plan(v); err == nil {
			_ = s.st.SetScheduleNext(ctx, v.ID, v.NextRun)
		}
	}
	s.Changed()
	return nil
}

// Plan sets v.NextRun from its cron expression and enabled flag (nil when disabled).
func (s *Scheduler) Plan(v *store.Schedule) error {
	e, err := Parse(v.Cron)
	if err != nil {
		return err
	}
	v.NextRun = nil
	if v.Enabled {
		if n := e.Next(s.now().In(s.Location())); !n.IsZero() {
			n = n.UTC()
			v.NextRun = &n
		}
	}
	return nil
}

// Changed wakes the loop after schedules were created, edited or deleted.
func (s *Scheduler) Changed() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Missed reports whether a run planned for next, which the panel missed (it was
// not running), should still happen at now: only if it is late by less than one
// interval of the schedule, so it runs at most once and never right before the
// following regular run would.
func Missed(e *Expr, next, now time.Time) bool {
	following := e.Next(next)
	if following.IsZero() {
		return false
	}
	return now.Sub(next) < following.Sub(next)
}

// Start catches up on runs missed while the panel was down and starts the loop.
func (s *Scheduler) Start(ctx context.Context) {
	s.mu.Lock()
	s.ctx = ctx
	s.mu.Unlock()
	if kv, err := s.st.Settings(ctx); err == nil {
		if loc, err := LoadLocation(kv[store.SettingScheduleTZ]); err == nil {
			s.mu.Lock()
			s.loc = loc
			s.mu.Unlock()
		} else {
			s.log.Warn("schedule time zone", "err", err)
		}
	}
	s.catchUp(ctx)
	go s.loop(ctx)
}

func (s *Scheduler) catchUp(ctx context.Context) {
	list, err := s.st.EnabledSchedules(ctx)
	if err != nil {
		s.log.Warn("load schedules", "err", err)
		return
	}
	now := s.now()
	for _, v := range list {
		e, err := Parse(v.Cron)
		if err != nil {
			_ = s.st.FinishScheduleRun(ctx, v.ID, now, store.RunFailed, "Invalid cron expression: "+err.Error())
			_ = s.st.SetScheduleNext(ctx, v.ID, nil)
			continue
		}
		if v.NextRun != nil && !v.NextRun.After(now) {
			if Missed(e, v.NextRun.In(s.Location()), now.In(s.Location())) {
				continue // still due: the loop runs it once
			}
			_ = s.st.FinishScheduleRun(ctx, v.ID, now, store.RunSkipped,
				"Missed at "+v.NextRun.In(s.Location()).Format("2006-01-02 15:04")+" while the panel was not running.")
		}
		if v.NextRun == nil || !v.NextRun.After(now) {
			if s.Plan(v) == nil {
				_ = s.st.SetScheduleNext(ctx, v.ID, v.NextRun)
			}
		}
	}
}

func (s *Scheduler) loop(ctx context.Context) {
	for {
		now := s.now()
		due, err := s.st.DueSchedules(ctx, now)
		if err != nil && ctx.Err() == nil {
			s.log.Warn("load due schedules", "err", err)
		}
		for _, v := range due {
			// plan the next run from now, so a late run is not repeated
			if s.Plan(v) == nil {
				_ = s.st.SetScheduleNext(ctx, v.ID, v.NextRun)
			} else {
				_ = s.st.SetScheduleNext(ctx, v.ID, nil)
			}
			s.dispatch(ctx, v)
		}
		wait := time.Minute // also picks up clock jumps
		if next, err := s.st.NextScheduleRun(ctx); err == nil && next != nil {
			wait = min(wait, max(next.Sub(s.now()), 0)+50*time.Millisecond)
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-s.wake:
			t.Stop()
		case <-t.C:
		}
	}
}

// RunNow runs a schedule immediately, outside its cron times.
func (s *Scheduler) RunNow(v *store.Schedule) error {
	s.mu.Lock()
	ctx := s.ctx
	busy := s.running[v.ID]
	s.mu.Unlock()
	if busy {
		return ErrRunning
	}
	s.dispatch(ctx, v)
	return nil
}

// Wait blocks until every started run finished (for tests and shutdown).
func (s *Scheduler) Wait() { s.wg.Wait() }

func (s *Scheduler) dispatch(ctx context.Context, v *store.Schedule) {
	s.mu.Lock()
	if s.running[v.ID] {
		s.mu.Unlock()
		s.log.Info("schedule still running, skipping this run", "schedule", v.ID)
		_ = s.st.FinishScheduleRun(ctx, v.ID, s.now(), store.RunSkipped, "The previous run was still going.")
		return
	}
	s.running[v.ID] = true
	m := s.serverMu[v.ServerID]
	if m == nil {
		m = &sync.Mutex{}
		s.serverMu[v.ServerID] = m
	}
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.running, v.ID)
			s.mu.Unlock()
		}()
		m.Lock()
		defer m.Unlock()
		at := s.now()
		status, err := s.run(ctx, v)
		text := ""
		if err != nil {
			text = err.Error()
			s.log.Warn("schedule run", "schedule", v.ID, "server", v.ServerID, "kind", v.Kind, "status", status, "err", err)
			if status == store.RunFailed {
				name := v.Name
				if name == "" {
					name = "The " + v.Kind + " schedule"
				}
				s.Notify.Publish(notify.Event{Type: notify.ScheduleFailed, ServerID: v.ServerID, Key: v.ID, Message: name + ": " + text})
			}
		}
		fctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.st.FinishScheduleRun(fctx, v.ID, at, status, text); err != nil && !errors.Is(err, store.ErrNotFound) {
			s.log.Warn("store schedule run", "schedule", v.ID, "err", err)
		}
	}()
}

var (
	errNotRunning = errors.New("the server is not running")
	errNoRuntime  = errors.New("the server's node has no runtime")
	// the runs of servers on other nodes go on; this one is recorded as failed
	errOffline = errors.New("the node is offline: its agent is not connected")
)

// run executes one run and returns its status (ok, failed, skipped).
func (s *Scheduler) run(ctx context.Context, v *store.Schedule) (string, error) {
	srv, err := s.st.Server(ctx, v.ServerID)
	if err != nil {
		return store.RunFailed, err
	}
	var rt Runtime
	if s.nodes != nil {
		rt = s.nodes(srv.NodeID)
	}
	if rt == nil {
		return store.RunFailed, errNoRuntime
	}
	if st, _ := rt.Status(srv.ID); st == serverrt.StateUnknown {
		return store.RunFailed, errOffline
	}
	switch v.Kind {
	case store.ScheduleBackup:
		_, err := s.bk.Run(ctx, backup.Request{Server: srv, Kind: store.BackupScheduled, ScheduleID: v.ID, Keep: v.Keep, Note: v.Name})
		return result(err)
	case store.ScheduleCommand:
		if st, _ := rt.Status(srv.ID); st != serverrt.StateRunning {
			return store.RunSkipped, errNotRunning
		}
		for _, line := range Commands(v.Payload) {
			if err := rt.Command(srv.ID, line); err != nil {
				return store.RunFailed, err
			}
		}
		return store.RunOK, nil
	case store.ScheduleRestart:
		if s.CanStart != nil {
			// refuse before stopping it: it could not start again
			if err := s.CanStart(ctx, srv); err != nil {
				return store.RunFailed, err
			}
		}
		return s.restart(ctx, rt, srv, v)
	}
	return store.RunFailed, fmt.Errorf("unknown schedule kind %q", v.Kind)
}

func result(err error) (string, error) {
	if err != nil {
		return store.RunFailed, err
	}
	return store.RunOK, nil
}

// Commands splits a command payload into console commands: one per line, blank
// lines and lines starting with # left out, a leading slash removed.
func Commands(payload string) []string {
	var out []string
	for l := range strings.SplitSeq(payload, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		out = append(out, strings.TrimPrefix(l, "/"))
	}
	return out
}

// countdown marks, in seconds before the restart
var countdown = []int{1800, 900, 600, 300, 120, 60, 30, 10, 5, 4, 3, 2, 1}

func (s *Scheduler) restart(ctx context.Context, rt Runtime, srv *store.Server, v *store.Schedule) (string, error) {
	if st, _ := rt.Status(srv.ID); st != serverrt.StateRunning {
		return store.RunSkipped, errNotRunning
	}
	unlock, err := s.bk.Lock(ctx, srv.ID, backup.Operation{Kind: "restart", Step: "countdown"})
	if err != nil {
		return store.RunFailed, err
	}
	defer unlock()
	// a backup may have run while we waited for the lock; check again
	if st, _ := rt.Status(srv.ID); st != serverrt.StateRunning {
		return store.RunSkipped, errNotRunning
	}
	if v.Name != "" {
		rt.Note(srv.ID, "Scheduled restart (%s).", v.Name)
	} else {
		rt.Note(srv.ID, "Scheduled restart.")
	}
	if warn := min(v.WarnSeconds, MaxWarnSeconds); warn > 0 && srv.Kind != "proxy" && rt.CanCommand(srv.ID) {
		left := warn
		marks := []int{warn}
		for _, m := range countdown {
			if m < warn {
				marks = append(marks, m)
			}
		}
		for _, m := range marks {
			if err := sleep(ctx, time.Duration(left-m)*s.tick); err != nil {
				return store.RunFailed, err
			}
			left = m
			if err := rt.Command(srv.ID, "say "+RestartMessage(m)); err != nil {
				break // stopped in the meantime; the state check below decides
			}
		}
		if err := sleep(ctx, time.Duration(left)*s.tick); err != nil {
			return store.RunFailed, err
		}
	}
	if st, _ := rt.Status(srv.ID); st != serverrt.StateRunning {
		return store.RunSkipped, errors.New("the server stopped during the countdown")
	}
	s.bk.SetStep(srv.ID, "stopping")
	if err := rt.Stop(srv.ID); err != nil && !errors.Is(err, serverrt.ErrNotRunning) {
		return store.RunFailed, err
	}
	if !rt.WaitStopped(srv.ID, s.stopTimeout) {
		return store.RunFailed, fmt.Errorf("the server did not stop within %s", s.stopTimeout)
	}
	s.bk.SetStep(srv.ID, "starting")
	fresh, err := s.st.Server(ctx, srv.ID) // settings may have changed meanwhile
	if err != nil {
		return store.RunFailed, err
	}
	return result(rt.Start(fresh.Spec()))
}

// RestartMessage is the in-game warning m seconds before a restart.
func RestartMessage(m int) string {
	switch {
	case m >= 120 && m%60 == 0:
		return fmt.Sprintf("Server restarts in %d minutes.", m/60)
	case m == 60:
		return "Server restarts in 1 minute."
	case m == 1:
		return "Server restarts in 1 second."
	}
	return fmt.Sprintf("Server restarts in %d seconds.", m)
}

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
