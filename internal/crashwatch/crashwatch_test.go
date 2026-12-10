package crashwatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/files"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

type fakeRT struct {
	mu       sync.Mutex
	state    serverrt.State
	started  time.Time
	history  []string
	notes    []string
	starts   int
	held     string
	startErr error
	files    map[string]files.Entry // path → entry
	content  map[string]string
	listErr  error
}

func (f *fakeRT) Status(string) (serverrt.State, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state, f.started
}

func (f *fakeRT) Subscribe(string) (serverrt.Snapshot, <-chan serverrt.Event, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return serverrt.Snapshot{History: append([]string(nil), f.history...), State: f.state}, nil, func() {}
}

func (f *fakeRT) Start(*serverrt.Server) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return f.startErr
	}
	f.starts++
	f.state = serverrt.StateStarting
	return nil
}

func (f *fakeRT) Note(_ string, format string, a ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notes = append(f.notes, fmt.Sprintf(format, a...))
}

func (f *fakeRT) Held(string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held
}

func (f *fakeRT) FileOp(_ context.Context, _ string, op string, params, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := params.(fileops.PathParams)
	var res any
	switch op {
	case fileops.OpList:
		if f.listErr != nil {
			return f.listErr
		}
		dir := strings.Trim(p.Path, "/")
		l := fileops.Listing{Path: dir, Entries: []files.Entry{}}
		found := dir == ""
		for path, e := range f.files {
			d, _, ok := strings.Cut(path, "/")
			if !ok {
				d = ""
			}
			if strings.HasPrefix(path, dir+"/") {
				found = true
			}
			if d == dir {
				l.Entries = append(l.Entries, e)
			}
		}
		if !found {
			return &fileops.Error{Code: fileops.CodeNotFound, Message: "That file or folder does not exist."}
		}
		res = l
	case fileops.OpRead:
		c, ok := f.content[p.Path]
		if !ok {
			return &fileops.Error{Code: fileops.CodeNotFound, Message: "nope"}
		}
		res = fileops.TextFile{Entry: f.files[p.Path], Content: c}
	default:
		return errors.New("unexpected op " + op)
	}
	b, _ := json.Marshal(res)
	return json.Unmarshal(b, out)
}

func (f *fakeRT) set(st serverrt.State) {
	f.mu.Lock()
	f.state = st
	f.mu.Unlock()
}

func (f *fakeRT) lastNote() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.notes) == 0 {
		return ""
	}
	return f.notes[len(f.notes)-1]
}

type fakeStore map[string]*store.Server

func (s fakeStore) Audit(context.Context, string, string, string, string) {}

func (s fakeStore) Server(_ context.Context, id string) (*store.Server, error) {
	if v, ok := s[id]; ok {
		c := *v
		return &c, nil
	}
	return nil, store.ErrNotFound
}

type harness struct {
	t     *testing.T
	w     *Watch
	rt    *fakeRT
	sw    *notify.ServerWatch
	bus   *notify.Bus
	now   time.Time
	timer []func()
	delay []time.Duration
	v     *store.Server
}

func newHarness(t *testing.T) *harness {
	h := &harness{t: t, rt: &fakeRT{state: serverrt.StateStopped, files: map[string]files.Entry{}, content: map[string]string{}},
		bus: notify.NewBus(64), now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	h.v = &store.Server{ID: "s1", NodeID: "n1", Name: "Survival", InstallState: store.InstallInstalled, CrashRestart: true, CrashMax: 3, CrashWindowMinutes: 10}
	st := fakeStore{"s1": h.v}
	h.w = New(st, func(string) Runtime { return h.rt }, h.bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.w.now = func() time.Time { return h.now }
	h.w.after = func(d time.Duration, f func()) *time.Timer {
		h.timer = append(h.timer, f)
		h.delay = append(h.delay, d)
		return time.NewTimer(time.Hour)
	}
	h.sw = notify.NewServerWatch(h.bus)
	h.sw.OnCrash = h.w.Crashed
	return h
}

// state moves the fake server to st and tells both watchers, like main does.
func (h *harness) state(st serverrt.State) {
	h.rt.set(st)
	h.sw.Observe("s1", string(st))
	h.w.State("s1", st)
	h.w.wg.Wait()
}

func (h *harness) events() []notify.Event {
	var out []notify.Event
	for {
		select {
		case ev := <-h.bus.Events():
			out = append(out, ev)
		default:
			return out
		}
	}
}

// fireLast runs the newest timer.
func (h *harness) fireLast() {
	h.t.Helper()
	if len(h.timer) == 0 {
		h.t.Fatal("no timer")
	}
	f := h.timer[len(h.timer)-1]
	h.timer = h.timer[:len(h.timer)-1]
	f()
}

func (h *harness) run() {
	h.state(serverrt.StateStopped) // baseline
	h.state(serverrt.StateStarting)
	h.state(serverrt.StateRunning)
}

func TestRestartsThenGivesUp(t *testing.T) {
	h := newHarness(t)
	h.run()
	h.events()
	h.rt.history = []string{"[12:00:00] [Server thread/ERROR]: Encountered an unexpected exception", "java.lang.OutOfMemoryError: Java heap space"}

	for n, wait := range []time.Duration{10 * time.Second, 30 * time.Second, time.Minute} {
		h.state(serverrt.StateCrashed)
		st := h.w.Status("s1")
		if st == nil || st.State != "scheduled" || st.Attempt != n+1 || st.Max != 3 || !st.At.Equal(h.now.Add(wait)) {
			t.Fatalf("crash %d: status %+v", n+1, st)
		}
		if want := fmt.Sprintf("Restarting after a crash (%d of 3) in %s.", n+1, human(wait)); h.rt.lastNote() != want {
			t.Errorf("note %q, want %q", h.rt.lastNote(), want)
		}
		evs := h.events()
		if len(evs) != 1 || evs[0].Type != notify.ServerCrashed || !strings.Contains(evs[0].Message, "Out of memory (Java heap)") || !strings.Contains(evs[0].Message, "Restarting in") {
			t.Fatalf("crash %d events: %+v", n+1, evs)
		}
		h.fireLast()
		if h.rt.starts != n+1 {
			t.Fatalf("starts %d", h.rt.starts)
		}
		if h.w.Status("s1") != nil {
			t.Errorf("status after start: %+v", h.w.Status("s1"))
		}
		// our own start does not reset the count
		h.state(serverrt.StateStarting)
		h.state(serverrt.StateRunning)
		h.now = h.now.Add(time.Minute)
		h.events()
	}
	h.state(serverrt.StateCrashed)
	st := h.w.Status("s1")
	if st == nil || st.State != "gave_up" || st.Crashes != 4 || !strings.Contains(st.Reason, "Gave up after 4 crashes in 10 minutes") {
		t.Fatalf("status %+v", st)
	}
	evs := h.events()
	types := []string{}
	for _, e := range evs {
		types = append(types, e.Type)
	}
	if len(evs) != 2 || !strings.Contains(strings.Join(types, ","), notify.ServerCrashLoop) {
		t.Fatalf("events %v", evs)
	}
	if len(h.timer) != 0 {
		t.Errorf("timer left: %d", len(h.timer))
	}
	if a := h.w.Latest(context.Background(), h.v); a == nil || a.Cause() == nil || a.Cause().Rule != "oom_heap" || a.File != "" {
		t.Errorf("analysis %+v", a)
	}
	if b := h.w.Brief("s1"); b == nil || b.Title != "Out of memory (Java heap)" {
		t.Errorf("brief %+v", b)
	}

	// a start by a user resets the count
	h.state(serverrt.StateStarting)
	if h.w.Status("s1") != nil {
		t.Error("manual start kept the status")
	}
	h.state(serverrt.StateRunning)
	h.state(serverrt.StateCrashed)
	if st := h.w.Status("s1"); st == nil || st.State != "scheduled" || st.Attempt != 1 {
		t.Errorf("after reset: %+v", st)
	}
}

func TestWindowForgetsOldCrashes(t *testing.T) {
	h := newHarness(t)
	h.run()
	for range 5 {
		h.state(serverrt.StateCrashed)
		if st := h.w.Status("s1"); st == nil || st.State != "scheduled" || st.Attempt != 1 {
			t.Fatalf("status %+v", st)
		}
		h.fireLast()
		h.state(serverrt.StateStarting)
		h.state(serverrt.StateRunning)
		h.now = h.now.Add(11 * time.Minute)
	}
}

func TestPermanentCauseGivesUpAtOnce(t *testing.T) {
	h := newHarness(t)
	h.run()
	h.events()
	h.rt.history = []string{"Error: LinkageError occurred while loading main class io.papermc.paperclip.Main",
		"\tjava.lang.UnsupportedClassVersionError: io/papermc/paperclip/Main has been compiled by a more recent version of the Java Runtime (class file version 65.0), this version of the Java Runtime only recognizes class file versions up to 61.0"}
	h.state(serverrt.StateCrashed)
	st := h.w.Status("s1")
	if st == nil || st.State != "gave_up" || !strings.Contains(st.Reason, "Java 17 is too old") {
		t.Fatalf("status %+v", st)
	}
	if !strings.Contains(h.rt.lastNote(), "Not restarting") {
		t.Errorf("note %q", h.rt.lastNote())
	}
	evs := h.events()
	if len(evs) != 2 || evs[0].Type != notify.ServerCrashLoop || !strings.Contains(evs[0].Message, "Java 21") {
		t.Fatalf("events %+v", evs)
	}
}

func TestStopInGameIsNoCrash(t *testing.T) {
	h := newHarness(t)
	h.run()
	h.events()
	h.rt.history = []string{"[20:15:44] [Server thread/INFO]: Alex issued server command: /stop", "[20:15:44] [Server thread/INFO]: Stopping the server", "[craterium] Server stopped."}
	h.state(serverrt.StateStopped)
	if st := h.w.Status("s1"); st != nil {
		t.Fatalf("restart after /stop: %+v", st)
	}
	evs := h.events()
	if len(evs) != 1 || evs[0].Type != notify.ServerStoppedUnexpectedly {
		t.Fatalf("events %+v", evs)
	}
	if h.w.Brief("s1") != nil {
		t.Error("analysis kept for a stop")
	}
}

func TestWatchdogShutdownIsACrash(t *testing.T) {
	h := newHarness(t)
	h.run()
	h.events()
	h.rt.history = []string{"[21:03:41] [Paper Watchdog Thread/ERROR]: The server has stopped responding! This is (probably) not a Paper bug.", "[21:04:46] [Server thread/INFO]: Stopping server", "[craterium] Server stopped."}
	h.state(serverrt.StateStopped)
	if st := h.w.Status("s1"); st == nil || st.State != "scheduled" {
		t.Fatalf("status %+v", st)
	}
	evs := h.events()
	if len(evs) != 1 || evs[0].Type != notify.ServerCrashed || !strings.Contains(evs[0].Message, "shut itself down") {
		t.Fatalf("events %+v", evs)
	}
	// the restart finds the server stopped and starts it
	h.fireLast()
	if h.rt.starts != 1 {
		t.Error("not started")
	}
}

func TestCrashReportSinceStart(t *testing.T) {
	h := newHarness(t)
	h.run()
	started := h.now
	old := files.Entry{Name: "crash-2026-12-01_10.00.00-server.txt", Path: "crash-reports/crash-2026-12-01_10.00.00-server.txt", Type: "file", Size: 10, ModTime: started.Add(-48 * time.Hour)}
	h.rt.files[old.Path] = old
	h.rt.content[old.Path] = "---- Minecraft Crash Report ----\nDescription: Old\n\njava.lang.StackOverflowError\n"
	h.state(serverrt.StateCrashed)
	a := h.w.Latest(context.Background(), h.v)
	if a == nil || a.File != "" || a.Description == "Old" {
		t.Fatalf("an old report was used: %+v", a)
	}

	h.fireLast()
	h.state(serverrt.StateStarting)
	h.state(serverrt.StateRunning)
	h.now = h.now.Add(time.Hour)
	cur := files.Entry{Name: "crash-2026-12-10_13.00.00-server.txt", Path: "crash-reports/crash-2026-12-10_13.00.00-server.txt", Type: "file", Size: 10, ModTime: h.now.Add(-30 * time.Second)}
	h.rt.files[cur.Path] = cur
	h.rt.content[cur.Path] = "---- Minecraft Crash Report ----\nTime: 2026-12-10 13:00:00\nDescription: Exception in server tick loop\n\njava.util.ConcurrentModificationException\n\tat net.example.Foo.bar(Foo.java:1) ~[Regions-1.0.jar:?]\n"
	h.rt.history = []string{"[craterium] Out of memory: the container hit its 2048 MB limit."}
	h.state(serverrt.StateCrashed)
	a = h.w.Latest(context.Background(), h.v)
	if a == nil || a.File != cur.Path || a.Cause() == nil || a.Cause().Rule != "concurrent_modification" || a.Culprit == nil || a.Culprit.Name != "Regions" {
		t.Fatalf("analysis %+v", a)
	}
	if !a.FileTime.Equal(cur.ModTime) {
		t.Errorf("file time %v", a.FileTime)
	}
}

func TestJVMErrorAndConsoleFallback(t *testing.T) {
	h := newHarness(t)
	h.run()
	e := files.Entry{Name: "hs_err_pid77.log", Path: "hs_err_pid77.log", Type: "file", Size: 10, ModTime: h.now.Add(time.Second)}
	h.rt.files[e.Path] = e
	h.rt.content[e.Path] = "#\n# There is insufficient memory for the Java Runtime Environment to continue.\n# Native memory allocation (mmap) failed to map 268435456 bytes\n"
	h.state(serverrt.StateCrashed)
	if a := h.w.Latest(context.Background(), h.v); a == nil || a.File != "hs_err_pid77.log" || a.Cause().Rule != "native_memory" {
		t.Fatalf("%+v", a)
	}

	// an offline node: the console history is all there is
	h2 := newHarness(t)
	h2.run()
	h2.rt.listErr = errors.New("the node is offline: its agent is not connected")
	h2.rt.history = []string{"[craterium] Out of memory: the container hit its 2048 MB limit. Give the server more RAM or fewer plugins."}
	h2.state(serverrt.StateCrashed)
	a := h2.w.Latest(context.Background(), h2.v)
	if a == nil || a.Cause() == nil || a.Cause().Rule != "docker_oom" || !strings.Contains(a.Note, "offline") {
		t.Fatalf("%+v", a)
	}
}

func TestHeldWaitsThenStarts(t *testing.T) {
	h := newHarness(t)
	h.run()
	h.state(serverrt.StateCrashed)
	h.rt.held = "restoring a backup"
	h.fireLast()
	if st := h.w.Status("s1"); st == nil || st.State != "waiting" || !strings.Contains(st.Reason, "restoring a backup") {
		t.Fatalf("status %+v", st)
	}
	if h.rt.starts != 0 {
		t.Fatal("started while held")
	}
	h.rt.held = ""
	h.fireLast()
	if h.rt.starts != 1 || h.w.Status("s1") != nil {
		t.Fatalf("starts %d, status %+v", h.rt.starts, h.w.Status("s1"))
	}
	// waiting too long gives up
	h.state(serverrt.StateStarting)
	h.state(serverrt.StateRunning)
	h.state(serverrt.StateCrashed)
	h.rt.held = "backing up"
	h.fireLast()
	h.now = h.now.Add(waitAtMost + time.Minute)
	h.fireLast()
	if st := h.w.Status("s1"); st == nil || st.State != "gave_up" {
		t.Fatalf("status %+v", st)
	}
}

func TestQuotaAndStartErrors(t *testing.T) {
	h := newHarness(t)
	h.w.CanStart = func(context.Context, *store.Server) error { return errors.New("the server is over its disk quota") }
	h.run()
	h.state(serverrt.StateCrashed)
	h.fireLast()
	if st := h.w.Status("s1"); st == nil || st.State != "gave_up" || st.Reason != "The server is over its disk quota." || h.rt.starts != 0 {
		t.Fatalf("status %+v", st)
	}
}

func TestOffAndCancelAndManualStart(t *testing.T) {
	h := newHarness(t)
	h.v.CrashRestart = false
	h.run()
	h.events()
	h.state(serverrt.StateCrashed)
	if h.w.Status("s1") != nil || len(h.timer) != 0 {
		t.Fatal("restart with the policy off")
	}
	if evs := h.events(); len(evs) != 1 || evs[0].Type != notify.ServerCrashed {
		t.Fatalf("events %+v", evs)
	}

	h.v.CrashRestart = true
	h.state(serverrt.StateStarting)
	h.state(serverrt.StateRunning)
	h.state(serverrt.StateCrashed)
	if !h.w.Cancel("s1", "Alice") || h.w.Status("s1") != nil || h.rt.lastNote() != "Automatic restart canceled by Alice." {
		t.Fatalf("cancel: %+v %q", h.w.Status("s1"), h.rt.lastNote())
	}
	h.fireLast() // a stale timer does nothing
	if h.rt.starts != 0 {
		t.Fatal("started after cancel")
	}
	if h.w.Cancel("s1", "Alice") {
		t.Error("cancel twice")
	}

	// started by hand before the timer: the timer does nothing
	h.state(serverrt.StateStarting)
	h.state(serverrt.StateRunning)
	h.state(serverrt.StateCrashed)
	f := h.timer[len(h.timer)-1]
	h.state(serverrt.StateStarting)
	f()
	if h.rt.starts != 0 {
		t.Fatal("double start")
	}

	// turned off while waiting
	h.state(serverrt.StateRunning)
	h.state(serverrt.StateCrashed)
	h.v.CrashRestart = false
	h.fireLast()
	if h.rt.starts != 0 || h.w.Status("s1") != nil {
		t.Fatal("started with the policy off")
	}
}

func TestStartFailedWhileStartingCounts(t *testing.T) {
	h := newHarness(t)
	h.state(serverrt.StateStopped)
	h.state(serverrt.StateStarting)
	h.events()
	h.state(serverrt.StateCrashed)
	evs := h.events()
	if len(evs) != 1 || evs[0].Type != notify.ServerStartFailed {
		t.Fatalf("events %+v", evs)
	}
	if st := h.w.Status("s1"); st == nil || st.State != "scheduled" {
		t.Fatalf("status %+v", st)
	}
	// a start that ends without a crash (Docker could not pull) is no crash
	h2 := newHarness(t)
	h2.state(serverrt.StateStopped)
	h2.state(serverrt.StateStarting)
	h2.state(serverrt.StateStopped)
	if h2.w.Status("s1") != nil {
		t.Fatal("restart after a failed pull")
	}
}

func TestLatestOnDemand(t *testing.T) {
	h := newHarness(t)
	h.rt.state = serverrt.StateCrashed
	e := files.Entry{Name: "crash-2026-11-01_10.00.00-server.txt", Path: "crash-reports/crash-2026-11-01_10.00.00-server.txt", Type: "file", Size: 10, ModTime: h.now.Add(-24 * time.Hour)}
	h.rt.files[e.Path] = e
	h.rt.content[e.Path] = "---- Minecraft Crash Report ----\nDescription: Ticking entity\n\njava.lang.NullPointerException\n"
	a := h.w.Latest(context.Background(), h.v)
	if a == nil || a.File != e.Path || a.Cause().Rule != "ticking_entity" {
		t.Fatalf("%+v", a)
	}
	// running servers are not read on demand
	h2 := newHarness(t)
	h2.rt.state = serverrt.StateRunning
	if a := h2.w.Latest(context.Background(), h2.v); a != nil {
		t.Errorf("%+v", a)
	}
}

func TestNilWatch(t *testing.T) {
	var w *Watch
	w.State("x", serverrt.StateStarting)
	w.Reset("x")
	w.Forget("x")
	if w.Cancel("x", "") || w.Status("x") != nil || w.Brief("x") != nil || w.Latest(context.Background(), &store.Server{}) != nil {
		t.Error("nil watch")
	}
}

func TestKeepDownWhileStoppingWithWarning(t *testing.T) {
	h := newHarness(t)
	h.run()
	h.events()
	stopping := true
	h.w.KeepDown = func(id string) bool { return id == "s1" && stopping }
	h.state(serverrt.StateCrashed)
	if st := h.w.Status("s1"); st != nil || len(h.timer) != 0 {
		t.Fatalf("restart planned while a stop counted down: %+v", st)
	}
	evs := h.events()
	if len(evs) != 1 || !strings.Contains(evs[0].Message, "Not restarted: it was being stopped.") {
		t.Errorf("events %+v", evs)
	}
	// without a stop pending the next crash restarts as usual
	stopping = false
	h.run()
	h.state(serverrt.StateCrashed)
	if st := h.w.Status("s1"); st == nil || st.State != "scheduled" {
		t.Errorf("status %+v", st)
	}
}
