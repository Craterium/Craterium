// Package crashwatch restarts servers that crashed and says why they did.
//
// It runs in the panel for servers on every node: it sees the local
// runtime's states and the states mirrored from agents, and acts through the
// same calls a user's Start button uses. Agents need nothing new, so old ones
// keep working.
//
// After a crash (a non-zero exit, a kill by the system, or an exit after an
// error a crash report or the log shows) it reads the newest crash report
// written since the start (crash-reports/, then hs_err_pid*.log) through the
// file operations, or else the console history, analyses it with
// pkg/crashinfo, and then either schedules a restart with a growing wait, or
// gives up: after more than the server's limit of crashes in its window, or
// at once when the cause comes back on every start (a wrong Java version, a
// missing mod). A stop by a user, a schedule, sleep, a backup or restore hold
// or a failed install never counts: those pass through "stopping" or never
// reach "crashed". A start that did not come from here resets the count.
package crashwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/crashinfo"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/files"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Runtime is what the watch needs of a node (nodes.Runtime has it).
type Runtime interface {
	Status(id string) (serverrt.State, time.Time)
	Subscribe(id string) (serverrt.Snapshot, <-chan serverrt.Event, func())
	Start(s *serverrt.Server) error
	Note(id, format string, a ...any)
	Held(id string) string
	FileOp(ctx context.Context, serverID, op string, params, out any) error
}

// Store reads servers and writes the audit log.
type Store interface {
	Server(ctx context.Context, id string) (*store.Server, error)
	Audit(ctx context.Context, userID, action, target, detail string)
}

// Limits of the per-server settings.
const (
	MaxRestarts      = 10
	MaxWindowMinutes = 1440
)

const (
	// reportSlack allows for a node clock that is a little off the panel's.
	reportSlack = 2 * time.Minute
	// noStartWindow: without a known start time, crash reports this recent count.
	noStartWindow = 15 * time.Minute
	// analyzeTimeout bounds reading the files (a remote node may be slow).
	analyzeTimeout = 20 * time.Second
	// waitAtMost: a restart waiting for a hold (backup, restore) or an
	// offline node gives up after this.
	waitAtMost = 30 * time.Minute
	// demandEvery bounds on-demand analyses per server.
	demandEvery = 30 * time.Second
)

// DefaultBackoff is the wait before the 1st, 2nd, 3rd ... restart.
var DefaultBackoff = []time.Duration{10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}

// Status of the automatic restart of a server; nil when nothing is pending.
type Status struct {
	// State: "scheduled" (At is when), "waiting" (for a hold or the node;
	// Reason says which), "gave_up" (At is when).
	State   string    `json:"state"`
	At      time.Time `json:"at"`
	Attempt int       `json:"attempt"`
	Max     int       `json:"max"`
	// Crashes counted within the window.
	Crashes int    `json:"crashes"`
	Reason  string `json:"reason,omitempty"`
}

// Analysis is why a server crashed.
type Analysis struct {
	crashinfo.Result
	// At is when the panel saw the crash (or read the report, on demand).
	At time.Time `json:"at"`
	// File is the report in the server folder ("" = from the console).
	File     string    `json:"file,omitempty"`
	FileTime time.Time `json:"file_time,omitzero"`
	// Note explains a limit of the analysis (node offline, file too large).
	Note string `json:"note,omitempty"`
}

// Brief is the part of an analysis the server list carries.
type Brief struct {
	At    time.Time `json:"at"`
	Title string    `json:"title"`
}

type entry struct {
	startedAt time.Time
	selfStart bool // the next "starting" is ours
	crashes   []time.Time
	timer     *time.Timer
	gen       int // invalidates a timer that fired late
	waitSince time.Time
	status    *Status
	analysis  *Analysis
	demandAt  time.Time
}

// Watch is safe for concurrent use. Set the fields before State or Crashed
// is called.
type Watch struct {
	Store   Store
	Runtime func(nodeID string) Runtime
	// CanStart refuses starts (the disk quota); nil allows all.
	CanStart func(ctx context.Context, v *store.Server) error
	Notify   *notify.Bus
	Log      *slog.Logger
	Backoff  []time.Duration
	// Retry is how often a waiting restart looks again (default 15 s).
	Retry time.Duration
	// KeepDown reports a server someone was stopping with a warning
	// (internal/countdown): a crash during that countdown is not restarted.
	// nil: none.
	KeepDown func(id string) bool

	now     func() time.Time
	after   func(d time.Duration, f func()) *time.Timer
	mu      sync.Mutex
	servers map[string]*entry
	wg      sync.WaitGroup // handlers in flight (tests)
}

// New makes a watch.
func New(st Store, rt func(nodeID string) Runtime, bus *notify.Bus, log *slog.Logger) *Watch {
	return &Watch{Store: st, Runtime: rt, Notify: bus, Log: log, now: time.Now, after: time.AfterFunc, servers: map[string]*entry{}}
}

func (w *Watch) entry(id string) *entry {
	e := w.servers[id]
	if e == nil {
		e = &entry{}
		w.servers[id] = e
	}
	return e
}

func (w *Watch) backoff(n int) time.Duration {
	b := w.Backoff
	if len(b) == 0 {
		b = DefaultBackoff
	}
	return b[min(max(n-1, 0), len(b)-1)]
}

// limits clamps a server's settings.
func limits(v *store.Server) (int, time.Duration) {
	n := min(max(v.CrashMax, 1), MaxRestarts)
	m := min(max(v.CrashWindowMinutes, 1), MaxWindowMinutes)
	return n, time.Duration(m) * time.Minute
}

// SetBackoff replaces the waits before restarts while the watch runs.
func (w *Watch) SetBackoff(d ...time.Duration) {
	w.mu.Lock()
	w.Backoff = d
	w.mu.Unlock()
}

// SetCanStart sets CanStart once the watch may already be running.
func (w *Watch) SetCanStart(f func(ctx context.Context, v *store.Server) error) {
	w.mu.Lock()
	w.CanStart = f
	w.mu.Unlock()
}

// SetKeepDown sets KeepDown once the watch may already be running.
func (w *Watch) SetKeepDown(f func(id string) bool) {
	w.mu.Lock()
	w.KeepDown = f
	w.mu.Unlock()
}

// State records a state of a server (local listener or agent mirror). A
// start that did not come from the watch resets the crash count.
func (w *Watch) State(id string, st serverrt.State) {
	if w == nil || st != serverrt.StateStarting {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	e := w.entry(id)
	e.startedAt = w.now()
	if e.selfStart {
		e.selfStart = false
		return
	}
	w.reset(e)
}

// reset forgets crashes and a pending restart. Hold w.mu.
func (w *Watch) reset(e *entry) {
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
	e.gen++
	e.crashes = nil
	e.status = nil
	e.waitSince = time.Time{}
}

// Reset is a start by a user: the count starts over.
func (w *Watch) Reset(id string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if e := w.servers[id]; e != nil {
		w.reset(e)
	}
}

// Cancel drops a pending restart; it reports whether one was pending.
func (w *Watch) Cancel(id, by string) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	e := w.servers[id]
	pending := e != nil && e.status != nil && e.status.State != "gave_up"
	if pending {
		if e.timer != nil {
			e.timer.Stop()
			e.timer = nil
		}
		e.gen++
		e.status = nil
	}
	w.mu.Unlock()
	if pending {
		if v, rt := w.server(context.Background(), id); rt != nil && v != nil {
			rt.Note(id, "Automatic restart canceled by %s.", cmpOr(by, "a user"))
		}
	}
	return pending
}

// Forget drops a deleted server.
func (w *Watch) Forget(id string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if e := w.servers[id]; e != nil {
		w.reset(e)
		delete(w.servers, id)
	}
}

// Status is the restart status of a server, or nil.
func (w *Watch) Status(id string) *Status {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if e := w.servers[id]; e != nil && e.status != nil {
		s := *e.status
		return &s
	}
	return nil
}

// Brief is the latest crash of a server in short, or nil.
func (w *Watch) Brief(id string) *Brief {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	e := w.servers[id]
	if e == nil || e.analysis == nil {
		return nil
	}
	return &Brief{At: e.analysis.At, Title: title(e.analysis)}
}

func title(a *Analysis) string {
	if c := a.Cause(); c != nil {
		return c.Title
	}
	if a.Exception != "" {
		return a.Exception
	}
	return "Unknown cause"
}

// Latest returns the analysis of the latest crash. Without one (the panel
// restarted since) and while the server is crashed, it reads the newest
// crash report now, at most every demandEvery.
func (w *Watch) Latest(ctx context.Context, v *store.Server) *Analysis {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	e := w.entry(v.ID)
	if e.analysis != nil {
		a := *e.analysis
		w.mu.Unlock()
		return &a
	}
	if w.now().Sub(e.demandAt) < demandEvery {
		w.mu.Unlock()
		return nil
	}
	e.demandAt = w.now()
	w.mu.Unlock()
	rt := w.runtime(v)
	if rt == nil {
		return nil
	}
	if st, _ := rt.Status(v.ID); st != serverrt.StateCrashed {
		return nil
	}
	a := w.analyze(ctx, rt, v, time.Time{}, true)
	if a == nil {
		return nil
	}
	w.mu.Lock()
	if e.analysis == nil {
		e.analysis = a
	}
	w.mu.Unlock()
	return a
}

func (w *Watch) runtime(v *store.Server) Runtime {
	if w.Runtime == nil {
		return nil
	}
	return w.Runtime(v.NodeID)
}

func (w *Watch) server(ctx context.Context, id string) (*store.Server, Runtime) {
	v, err := w.Store.Server(ctx, id)
	if err != nil {
		return nil, nil
	}
	return v, w.runtime(v)
}

// Crashed is notify.ServerWatch's OnCrash: a server crashed (state
// "crashed") or ended on its own (running → stopped). It analyses the
// crash, decides on a restart and publishes ev with both added. It returns
// at once; the work runs in the background.
func (w *Watch) Crashed(ev notify.Event, prev, state string) {
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer func() {
			if p := recover(); p != nil {
				w.Log.Error("crash handling panicked", "server", ev.ServerID, "panic", p)
				w.Notify.Publish(ev)
			}
		}()
		w.handle(ev, prev, state)
	}()
}

func (w *Watch) handle(ev notify.Event, prev, state string) {
	ctx, cancel := context.WithTimeout(context.Background(), analyzeTimeout)
	defer cancel()
	id := ev.ServerID
	v, rt := w.server(ctx, id)
	if v == nil || rt == nil {
		w.Notify.Publish(ev)
		return
	}
	w.mu.Lock()
	since := w.entry(id).startedAt
	w.mu.Unlock()
	if since.IsZero() {
		_, since = rt.Status(id) // the runtime's start time (a panel restart since)
	}
	an := w.analyze(ctx, rt, v, since, false)

	crash := state == string(serverrt.StateCrashed)
	if !crash && an != nil && (an.File != "" || an.Crashed && !an.StopRequested) {
		// exited with code 0 after an error: Spigot's and Paper's watchdog
		// shut the server down cleanly when it hangs
		crash = true
		ev.Type, ev.Message = notify.ServerCrashed, "The server shut itself down after an error."
		if prev == string(serverrt.StateStarting) {
			ev.Type = notify.ServerStartFailed
		}
	}
	if !crash {
		w.Notify.Publish(ev)
		return
	}
	w.mu.Lock()
	if an != nil {
		w.entry(id).analysis = an
	}
	w.mu.Unlock()
	if an != nil {
		if s := an.Summary(); s != "" {
			ev.Message = strings.TrimSpace(ev.Message + " " + s)
		}
	}
	if what := w.decide(v, rt, an); what != "" {
		ev.Message = strings.TrimSpace(ev.Message + " " + what)
	}
	w.Notify.Publish(ev)
}

// decide counts the crash and schedules a restart or gives up. It returns a
// sentence for the notification ("" when the policy is off).
func (w *Watch) decide(v *store.Server, rt Runtime, an *Analysis) string {
	if !v.CrashRestart {
		return ""
	}
	w.mu.Lock()
	keepDown := w.KeepDown
	w.mu.Unlock()
	if keepDown != nil && keepDown(v.ID) {
		rt.Note(v.ID, "Not restarting after the crash: the server was being stopped.")
		return "Not restarted: it was being stopped."
	}
	maxN, window := limits(v)
	now := w.now()
	w.mu.Lock()
	e := w.entry(v.ID)
	e.crashes = slices.DeleteFunc(e.crashes, func(t time.Time) bool { return now.Sub(t) > window })
	e.crashes = append(e.crashes, now)
	n := len(e.crashes)
	if e.timer != nil {
		e.timer.Stop()
		e.timer = nil
	}
	e.gen++
	gen := e.gen
	if an != nil && an.Permanent() {
		c := an.Cause()
		reason := c.Title + ". This happens again on every start, so it was not restarted."
		e.status = &Status{State: "gave_up", At: now, Attempt: n - 1, Max: maxN, Crashes: n, Reason: reason}
		w.mu.Unlock()
		rt.Note(v.ID, "\x1b[31mNot restarting after the crash:\x1b[0m %s. This happens again on every start. %s", c.Title, c.Fix)
		w.Store.Audit(context.Background(), "", "server.crash_gave_up", v.ID, c.Title)
		w.Notify.Publish(notify.Event{Type: notify.ServerCrashLoop, ServerID: v.ID, NodeID: v.NodeID, At: now,
			Message: reason + " " + c.Fix})
		return "Not restarted: this happens on every start."
	}
	if n > maxN {
		mins := int(window / time.Minute)
		reason := fmt.Sprintf("Gave up after %d crashes in %s.", n, plural(mins, "minute"))
		e.status = &Status{State: "gave_up", At: now, Attempt: maxN, Max: maxN, Crashes: n, Reason: reason}
		w.mu.Unlock()
		rt.Note(v.ID, "\x1b[31m%s\x1b[0m It stays down until someone starts it.", reason)
		w.Store.Audit(context.Background(), "", "server.crash_gave_up", v.ID, reason)
		msg := reason + " It stays down until someone starts it."
		if an != nil {
			if s := an.Summary(); s != "" {
				msg += " " + s
			}
		}
		w.Notify.Publish(notify.Event{Type: notify.ServerCrashLoop, ServerID: v.ID, NodeID: v.NodeID, At: now, Message: msg})
		return reason
	}
	d := w.backoff(n)
	e.status = &Status{State: "scheduled", At: now.Add(d), Attempt: n, Max: maxN, Crashes: n}
	e.waitSince = time.Time{}
	e.timer = w.after(d, func() { w.fire(v.ID, gen) })
	w.mu.Unlock()
	rt.Note(v.ID, "Restarting after a crash (%d of %d) in %s.", n, maxN, human(d))
	return fmt.Sprintf("Restarting in %s (%d of %d).", human(d), n, maxN)
}

// fire runs a scheduled restart.
func (w *Watch) fire(id string, gen int) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	w.mu.Lock()
	e := w.servers[id]
	if e == nil || e.gen != gen || e.status == nil {
		w.mu.Unlock()
		return
	}
	e.timer = nil
	st := *e.status
	w.mu.Unlock()

	v, rt := w.server(ctx, id)
	if v == nil || !v.CrashRestart {
		w.mu.Lock()
		if e.gen == gen {
			e.status = nil
		}
		w.mu.Unlock()
		return
	}
	wait := func(reason string) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if e.gen != gen {
			return
		}
		if e.waitSince.IsZero() {
			e.waitSince = w.now()
		}
		if w.now().Sub(e.waitSince) > waitAtMost {
			e.status = &Status{State: "gave_up", At: w.now(), Attempt: st.Attempt, Max: st.Max, Crashes: st.Crashes, Reason: "Gave up waiting: " + reason}
			return
		}
		e.status = &Status{State: "waiting", At: w.now(), Attempt: st.Attempt, Max: st.Max, Crashes: st.Crashes, Reason: reason}
		retry := cmpOr(w.Retry, 15*time.Second)
		e.timer = w.after(retry, func() { w.fire(id, gen) })
	}
	if rt == nil {
		wait("The node is offline.")
		return
	}
	switch s, _ := rt.Status(id); s {
	case serverrt.StateCrashed, serverrt.StateStopped:
	case serverrt.StateUnknown:
		wait("The node is offline.")
		return
	default: // someone started (or is installing) it meanwhile
		w.mu.Lock()
		if e.gen == gen {
			e.status = nil
		}
		w.mu.Unlock()
		return
	}
	if held := rt.Held(id); held != "" {
		wait("The server is busy: " + held + ".")
		return
	}
	giveUp := func(reason string) {
		w.mu.Lock()
		if e.gen == gen {
			e.status = &Status{State: "gave_up", At: w.now(), Attempt: st.Attempt, Max: st.Max, Crashes: st.Crashes, Reason: reason}
		}
		w.mu.Unlock()
		rt.Note(id, "\x1b[31mAutomatic restart failed:\x1b[0m %s", reason)
	}
	w.mu.Lock()
	canStart := w.CanStart
	w.mu.Unlock()
	if canStart != nil {
		if err := canStart(ctx, v); err != nil {
			giveUp(capitalize(err.Error()) + ".")
			return
		}
	}
	w.mu.Lock()
	if e.gen != gen {
		w.mu.Unlock()
		return
	}
	e.selfStart = true
	w.mu.Unlock()
	rt.Note(id, "Starting again after a crash (%d of %d).", st.Attempt, st.Max)
	if err := rt.Start(v.Spec()); err != nil {
		w.mu.Lock()
		e.selfStart = false
		w.mu.Unlock()
		if errors.Is(err, serverrt.ErrRunning) {
			w.mu.Lock()
			if e.gen == gen {
				e.status = nil
			}
			w.mu.Unlock()
			return
		}
		giveUp(capitalize(err.Error()) + ".")
		w.Log.Warn("automatic restart failed", "server", id, "err", err)
		return
	}
	w.mu.Lock()
	if e.gen == gen {
		e.status = nil
		e.waitSince = time.Time{}
	}
	w.mu.Unlock()
	w.Store.Audit(ctx, "", "server.crash_restart", id, fmt.Sprintf("after a crash, %d of %d", st.Attempt, st.Max))
}

// ---- reading the crash ----

// analyze reads the newest crash report written since the start (or any,
// when anyAge), else the console history.
func (w *Watch) analyze(ctx context.Context, rt Runtime, v *store.Server, since time.Time, anyAge bool) *Analysis {
	now := w.now()
	cutoff := since.Add(-reportSlack)
	if since.IsZero() {
		cutoff = now.Add(-noStartWindow)
	}
	if anyAge {
		cutoff = time.Time{}
	}
	a := &Analysis{At: now}
	var note string
	if file, entry, err := newestReport(ctx, rt, v.ID, cutoff); err != nil {
		note = err.Error()
	} else if file != "" {
		var tf fileops.TextFile
		if err := rt.FileOp(ctx, v.ID, fileops.OpRead, fileops.PathParams{Path: file}, &tf); err != nil {
			note = "Could not read " + file + ": " + err.Error()
		} else {
			a.Result = crashinfo.Analyze(tf.Content)
			a.File, a.FileTime = file, entry.ModTime
		}
	}
	snap, _, unsub := rt.Subscribe(v.ID)
	unsub()
	logRes := crashinfo.AnalyzeLog(snap.History)
	if a.File == "" {
		if len(snap.History) == 0 && anyAge {
			return nil
		}
		a.Result = logRes
		if note == "" {
			note = "No crash report was written; this comes from the console."
		}
	} else if len(a.Matches) == 0 && len(logRes.Matches) > 0 {
		// the console has what the report lacks (a Docker out-of-memory kill)
		a.Matches = logRes.Matches
		if a.Culprit == nil {
			a.Culprit = logRes.Culprit
		}
	}
	a.Note = note
	if a.Matches == nil {
		a.Matches = []crashinfo.Match{}
	}
	return a
}

// newestReport finds the newest crash report or JVM error log modified
// after cutoff. Old agents answer list and read like new ones.
func newestReport(ctx context.Context, rt Runtime, id string, cutoff time.Time) (string, files.Entry, error) {
	var best files.Entry
	pick := func(dir string, ok func(string) bool) error {
		var l fileops.Listing
		if err := rt.FileOp(ctx, id, fileops.OpList, fileops.PathParams{Path: dir}, &l); err != nil {
			var fe *fileops.Error
			if errors.As(err, &fe) && fe.Code == fileops.CodeNotFound {
				return nil
			}
			return err
		}
		for _, en := range l.Entries {
			if en.Type == "file" && ok(en.Name) && en.ModTime.After(cutoff) && en.ModTime.After(best.ModTime) {
				best = en
				best.Path = path.Join(strings.Trim(dir, "/"), en.Name)
			}
		}
		return nil
	}
	if err := pick("crash-reports", crashinfo.IsCrashReport); err != nil {
		return "", best, fmt.Errorf("Could not list the crash reports: %w", err)
	}
	if best.Name == "" {
		if err := pick("/", crashinfo.IsJVMError); err != nil {
			return "", best, fmt.Errorf("Could not list the server folder: %w", err)
		}
	}
	if best.Name == "" {
		return "", best, nil
	}
	if best.Size > files.MaxEditSize {
		return "", best, fmt.Errorf("%s is too large to read (%d MB)", best.Name, best.Size>>20)
	}
	return best.Path, best, nil
}

// ---- text ----

func human(d time.Duration) string {
	if d < time.Minute {
		return fmt.Sprintf("%d s", int(d.Seconds()))
	}
	if d%time.Minute == 0 {
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return fmt.Sprintf("%d min %d s", int(d.Minutes()), int(d.Seconds())%60)
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func capitalize(s string) string {
	s = strings.TrimSuffix(s, ".")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func cmpOr[T comparable](a, b T) T {
	var zero T
	if a != zero {
		return a
	}
	return b
}
