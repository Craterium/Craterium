package countdown

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

type fakeRT struct {
	mu      sync.Mutex
	state   serverrt.State
	cmds    []string
	echoes  []string
	notes   []string
	starts  int
	stops   int
	canCmd  bool
	onCmd   func(n int) // called after the n-th command (1-based), unlocked
	stopErr error
}

func (f *fakeRT) Status(string) (serverrt.State, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state, time.Time{}
}
func (f *fakeRT) CanCommand(string) bool { return f.canCmd }
func (f *fakeRT) CommandEcho(_, line, echo string) error {
	f.mu.Lock()
	if f.state != serverrt.StateRunning {
		f.mu.Unlock()
		return serverrt.ErrNotRunning
	}
	f.cmds = append(f.cmds, line)
	f.echoes = append(f.echoes, echo)
	n, hook := len(f.cmds), f.onCmd
	f.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	return nil
}
func (f *fakeRT) Note(_ string, format string, a ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notes = append(f.notes, format)
}
func (f *fakeRT) Stop(string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	f.state = serverrt.StateStopped
	return f.stopErr
}
func (f *fakeRT) WaitStopped(string, time.Duration) bool { return true }
func (f *fakeRT) Start(*serverrt.Server) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	f.state = serverrt.StateRunning
	return nil
}
func (f *fakeRT) set(s serverrt.State) {
	f.mu.Lock()
	f.state = s
	f.mu.Unlock()
}
func (f *fakeRT) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.cmds)
}

type env struct {
	st  *store.Store
	bk  *backup.Service
	s   *Service
	rt  *fakeRT
	srv *store.Server

	mu      sync.Mutex
	players []int // answers of Online in turn; the last one repeats
	cheap   bool
	asked   int
}

func newEnv(t *testing.T, version string) *env {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	node, _ := st.EnsureLocalNode(ctx, "local", []byte("x"))
	srv := &store.Server{NodeID: node.ID, Name: "Survival", Runtime: "native", Software: "paper", Kind: "server",
		MCVersion: version, MemoryMB: 1024, Port: 30001, InstallState: store.InstallInstalled}
	if err := st.CreateServer(ctx, srv, ""); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bk := backup.New(st, func(string) backup.Node { return nil }, log)
	e := &env{st: st, bk: bk, srv: srv, rt: &fakeRT{state: serverrt.StateRunning, canCmd: true}, players: []int{3}}
	e.s = New(st, bk, log)
	e.s.SetTick(time.Millisecond, time.Second)
	e.s.Online = func(context.Context, *store.Server) (int, bool, bool) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.asked++
		n := e.players[0]
		if len(e.players) > 1 {
			e.players = e.players[1:]
		}
		return n, e.cheap, n >= 0
	}
	return e
}

func (e *env) start(t *testing.T, action string, seconds int) (*Status, chan Result) {
	t.Helper()
	done := make(chan Result, 1)
	st, err := e.s.Start(Request{Server: e.srv, Runtime: e.rt, Action: action, Seconds: seconds, Source: SourcePanel, By: "alice",
		Done: func(r Result) { done <- r }})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return st, done
}

func wait(t *testing.T, done chan Result) Result {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the countdown did not end")
	}
	return Result{}
}

func TestRestartWarnsAtMarks(t *testing.T) {
	e := newEnv(t, "1.21.10")
	st, done := e.start(t, Restart, 15)
	if st == nil || st.Action != Restart || st.Seconds != 15 || st.By != "alice" || st.Source != SourcePanel {
		t.Fatalf("status %+v", st)
	}
	if op := e.bk.Current(e.srv.ID); op == nil || op.Kind != Restart {
		t.Errorf("the task lock is not held: %+v", op)
	}
	r := wait(t, done)
	if r.Err != nil || r.Action != Restart || r.Early != "" {
		t.Fatalf("result %+v", r)
	}
	want := []string{`tellraw @a {"text":"Server restarts in 15 seconds.","color":"gold"}`,
		`tellraw @a {"text":"Server restarts in 10 seconds.","color":"red"}`}
	for i := 10; i >= 1; i-- {
		want = append(want, `title @a actionbar {"text":"Server restarts in `+Duration(i)+`.","color":"red"}`)
	}
	// the chat line at 10 s comes before the action bar
	got := e.rt.commands()
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("commands\n%q\nwant\n%q", got, want)
	}
	if e.rt.stops != 1 || e.rt.starts != 1 {
		t.Errorf("stops %d starts %d", e.rt.stops, e.rt.starts)
	}
	if !strings.Contains(e.rt.echoes[0], "Server restarts in 15 seconds.") || strings.Contains(e.rt.echoes[0], "tellraw") {
		t.Errorf("console echo %q", e.rt.echoes[0])
	}
	if e.s.Status(e.srv.ID) != nil || e.bk.Current(e.srv.ID) != nil {
		t.Error("still registered after the end")
	}
}

func TestStopWithSayOnOldServers(t *testing.T) {
	for _, version := range []string{"1.12.2", "", "b1.7.3"} {
		e := newEnv(t, version)
		_, done := e.start(t, Stop, 6)
		if r := wait(t, done); r.Err != nil || r.Action != Stop {
			t.Fatalf("%q: %+v", version, r)
		}
		want := []string{"say Server stops in 6 seconds.", "say Server stops in 5 seconds.", "say Server stops in 4 seconds.",
			"say Server stops in 3 seconds.", "say Server stops in 2 seconds.", "say Server stops in 1 second."}
		if got := e.rt.commands(); !slices.Equal(got, want) {
			t.Errorf("%q: %q", version, got)
		}
		if e.rt.stops != 1 || e.rt.starts != 0 {
			t.Errorf("%q: stops %d starts %d", version, e.rt.stops, e.rt.starts)
		}
	}
}

func TestNobodyOnlineSkips(t *testing.T) {
	e := newEnv(t, "1.21.10")
	e.players = []int{0}
	_, err := e.s.Start(Request{Server: e.srv, Runtime: e.rt, Action: Restart, Seconds: 300})
	if !errors.Is(err, ErrNobodyOnline) {
		t.Fatalf("err %v", err)
	}
	if len(e.rt.commands()) != 0 || e.bk.Current(e.srv.ID) != nil || e.s.Status(e.srv.ID) != nil {
		t.Error("something was started")
	}
	// unknown counts never skip
	e.players = []int{-1}
	_, done := e.start(t, Restart, 3)
	if r := wait(t, done); r.Early != "" || r.Err != nil {
		t.Errorf("unknown count: %+v", r)
	}
}

func TestEveryoneLeavesRestartsEarly(t *testing.T) {
	e := newEnv(t, "1.12.2")
	// online at the start (Start, first mark), gone at the next mark
	e.players = []int{2, 2, 0}
	_, done := e.start(t, Restart, 65)
	r := wait(t, done)
	if r.Err != nil || r.Action != Restart || r.Early != "nobody is online" {
		t.Fatalf("result %+v", r)
	}
	if got := e.rt.commands(); !slices.Equal(got, []string{"say Server restarts in 65 seconds."}) {
		t.Errorf("commands %q", got)
	}
	if e.rt.stops != 1 || e.rt.starts != 1 {
		t.Errorf("stops %d starts %d", e.rt.stops, e.rt.starts)
	}
}

func TestCheapCountsArePolledBetweenMarks(t *testing.T) {
	e := newEnv(t, "1.21.10")
	e.s.poll = 5
	e.cheap = true
	e.players = []int{2, 2, 2, 0} // Start, mark 900, poll at 895, poll at 890
	_, done := e.start(t, Stop, 900)
	r := wait(t, done)
	if r.Early != "nobody is online" || r.Action != Stop {
		t.Fatalf("result %+v", r)
	}
	if len(e.rt.commands()) != 1 {
		t.Errorf("commands %q", e.rt.commands())
	}
}

func TestCancel(t *testing.T) {
	e := newEnv(t, "1.21.10")
	e.rt.onCmd = func(n int) {
		if n == 1 {
			go e.s.Cancel(e.srv.ID, "bob")
		}
	}
	_, done := e.start(t, Restart, 600)
	r := wait(t, done)
	if !errors.Is(r.Err, ErrCanceled) || r.Action != "" || r.By != "bob" {
		t.Fatalf("result %+v", r)
	}
	got := e.rt.commands()
	if len(got) != 2 || !strings.Contains(got[1], "Restart canceled.") {
		t.Errorf("commands %q", got)
	}
	if e.rt.stops != 0 {
		t.Error("stopped after a cancel")
	}
	// the lock is free again
	unlock, err := e.bk.TryLock(e.srv.ID, backup.Operation{Kind: "backup"})
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	if e.s.Cancel(e.srv.ID, "bob") {
		t.Error("canceled twice")
	}
}

func TestNowDuringCountdown(t *testing.T) {
	e := newEnv(t, "1.21.10")
	e.rt.onCmd = func(n int) {
		if n == 1 {
			go e.s.Now(e.srv.ID, Stop, "carol")
		}
	}
	_, done := e.start(t, Restart, 900)
	r := wait(t, done)
	if r.Err != nil || r.Action != Stop || r.Early != "now" || r.By != "carol" {
		t.Fatalf("result %+v", r)
	}
	if e.rt.stops != 1 || e.rt.starts != 0 {
		t.Errorf("stops %d starts %d", e.rt.stops, e.rt.starts)
	}
}

func TestOneCountdownAndTheTaskLock(t *testing.T) {
	e := newEnv(t, "1.21.10")
	// a backup holds the server: refused
	unlock, _ := e.bk.TryLock(e.srv.ID, backup.Operation{Kind: "backup"})
	if _, err := e.s.Start(Request{Server: e.srv, Runtime: e.rt, Action: Restart, Seconds: 60}); !errors.Is(err, backup.ErrBusy) {
		t.Errorf("during a backup: %v", err)
	}
	unlock()

	release := make(chan struct{})
	e.rt.onCmd = func(n int) {
		if n == 1 {
			<-release
		}
	}
	_, done := e.start(t, Stop, 60)
	time.Sleep(10 * time.Millisecond)
	if _, err := e.s.Start(Request{Server: e.srv, Runtime: e.rt, Action: Restart, Seconds: 60}); !errors.Is(err, ErrActive) {
		t.Errorf("second countdown: %v", err)
	}
	// a backup, restore or copy is refused while it counts down
	if _, err := e.bk.TryLock(e.srv.ID, backup.Operation{Kind: "copy"}); !errors.Is(err, backup.ErrBusy) {
		t.Errorf("copy during the countdown: %v", err)
	}
	if !e.s.StopPending(e.srv.ID) {
		t.Error("a stop countdown is pending")
	}
	close(release)
	e.s.Cancel(e.srv.ID, "")
	wait(t, done)
	if e.s.StopPending(e.srv.ID) {
		t.Error("nothing pending after a cancel")
	}
}

func TestServerCrashesDuringStop(t *testing.T) {
	e := newEnv(t, "1.21.10")
	e.rt.onCmd = func(n int) {
		if n == 1 {
			e.rt.set(serverrt.StateCrashed)
		}
	}
	_, done := e.start(t, Stop, 120)
	r := wait(t, done)
	if !errors.Is(r.Err, ErrStopped) || e.rt.stops != 0 {
		t.Fatalf("result %+v stops %d", r, e.rt.stops)
	}
	// the crash watch asks once whether to leave it down
	if !e.s.StopPending(e.srv.ID) || e.s.StopPending(e.srv.ID) {
		t.Error("StopPending after a crash during a stop countdown should answer true once")
	}

	// a restart countdown leaves the crash to the crash watch
	e.rt.set(serverrt.StateRunning)
	e.rt.cmds = nil
	_, done = e.start(t, Restart, 120)
	if r := wait(t, done); !errors.Is(r.Err, ErrStopped) || e.s.StopPending(e.srv.ID) {
		t.Errorf("restart: %+v", r)
	}
}

func TestRefusals(t *testing.T) {
	e := newEnv(t, "1.21.10")
	try := func(req Request) error {
		req.Server, req.Runtime = cmpOrServer(req.Server, e.srv), e.rt
		_, err := e.s.Start(req)
		return err
	}
	if err := try(Request{Action: "kill", Seconds: 60}); err == nil {
		t.Error("kill accepted")
	}
	if err := try(Request{Action: Stop, Seconds: MaxSeconds + 1}); err == nil {
		t.Error("too long accepted")
	}
	proxy := *e.srv
	proxy.Kind = "proxy"
	if err := try(Request{Server: &proxy, Action: Stop, Seconds: 60}); !errors.Is(err, ErrProxy) {
		t.Errorf("proxy: %v", err)
	}
	e.rt.canCmd = false
	if err := try(Request{Action: Stop, Seconds: 60}); !errors.Is(err, ErrNoCommands) {
		t.Errorf("no commands: %v", err)
	}
	e.rt.canCmd = true
	e.rt.set(serverrt.StateStopped)
	if err := try(Request{Action: Stop, Seconds: 60}); !errors.Is(err, ErrNotRunning) {
		t.Errorf("stopped: %v", err)
	}
}

func cmpOrServer(a, b *store.Server) *store.Server {
	if a != nil {
		return a
	}
	return b
}

func TestRunForProxiesActsAtOnce(t *testing.T) {
	e := newEnv(t, "")
	proxy := *e.srv
	proxy.Kind = "proxy"
	r := e.s.Run(context.Background(), Request{Server: &proxy, Runtime: e.rt, Action: Restart, Seconds: 300, Source: SourceSchedule})
	if r.Err != nil || r.Action != Restart || len(e.rt.commands()) != 0 || e.rt.starts != 1 {
		t.Errorf("result %+v cmds %q", r, e.rt.commands())
	}
}

func TestTemplates(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t, "1.21.10")
	for _, bad := range []string{"§cRestart in {time}", "two\nlines", strings.Repeat("x", MaxText+1), "a‮b"} {
		if _, err := CleanTemplate(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if c, err := CleanTemplate("  "); err != nil || c != "" {
		t.Errorf("empty: %q %v", c, err)
	}
	e.st.SetSettings(ctx, map[string]string{SettingRestartText: `Neustart in {time}! "quoted"`, SettingStopText: "§4bad"})
	tx := e.s.texts(ctx)
	if tx.Restart != `Neustart in {time}! "quoted"` || tx.Stop != DefaultStopText {
		t.Errorf("texts %+v", tx)
	}
	if got := Message(tx, Restart, 300); got != `Neustart in 5 minutes! "quoted"` {
		t.Errorf("message %q", got)
	}
	_, done := e.start(t, Restart, 11)
	wait(t, done)
	if got := e.rt.commands()[0]; got != `tellraw @a {"text":"Neustart in 11 seconds! \"quoted\"","color":"gold"}` {
		t.Errorf("command %q", got)
	}
	for sec, want := range map[int]string{300: "5 minutes", 60: "1 minute", 90: "90 seconds", 30: "30 seconds", 1: "1 second", 1800: "30 minutes"} {
		if got := Duration(sec); got != want {
			t.Errorf("%d: %q", sec, got)
		}
	}
}

func TestRich(t *testing.T) {
	for v, want := range map[string]bool{"1.21.10": true, "1.13": true, "1.12.2": false, "26.1": true, "26.3.1": true,
		"25w14a": true, "17w50a": false, "": false, "b1.7.3": false, "latest": false} {
		if got := Rich(&store.Server{Kind: "server", MCVersion: v}); got != want {
			t.Errorf("%q: %v", v, got)
		}
	}
	if Rich(&store.Server{Kind: "proxy", MCVersion: "1.21.10"}) {
		t.Error("proxy")
	}
}

func TestMarks(t *testing.T) {
	c, b := Marks(900, true)
	for _, m := range []int{900, 600, 300, 120, 60, 30, 10} {
		if !c[m] {
			t.Errorf("chat mark %d missing", m)
		}
	}
	if c[5] || len(b) != 10 || !b[1] || !b[10] {
		t.Errorf("rich marks %v %v", c, b)
	}
	c, b = Marks(60, false)
	if len(b) != 0 || !c[60] || !c[30] || !c[1] || c[120] {
		t.Errorf("say marks %v %v", c, b)
	}
}
