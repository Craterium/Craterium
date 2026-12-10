package schedule

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

type fakeRT struct {
	backupfs.Disk
	base   string
	mu     sync.Mutex
	state  serverrt.State
	cmds   []string
	starts int
	stops  int
}

func (f *fakeRT) Dir(id string) string { return filepath.Join(f.base, id) }
func (f *fakeRT) Status(string) (serverrt.State, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state, time.Time{}
}
func (f *fakeRT) Subscribe(string) (serverrt.Snapshot, <-chan serverrt.Event, func()) {
	return serverrt.Snapshot{}, make(chan serverrt.Event), func() {}
}
func (f *fakeRT) Command(_ string, line string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state != serverrt.StateRunning {
		return serverrt.ErrNotRunning
	}
	f.cmds = append(f.cmds, line)
	return nil
}
func (f *fakeRT) CommandEcho(id, line, _ string) error   { return f.Command(id, line) }
func (f *fakeRT) CanCommand(string) bool                 { return true }
func (f *fakeRT) Note(string, string, ...any)            {}
func (f *fakeRT) WaitStopped(string, time.Duration) bool { return true }
func (f *fakeRT) Hold(string, string) (func(), error)    { return func() {}, nil }
func (f *fakeRT) Stop(string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	f.state = serverrt.StateStopped
	return nil
}
func (f *fakeRT) Start(*serverrt.Server) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	f.state = serverrt.StateRunning
	return nil
}

type env struct {
	st  *store.Store
	rt  *fakeRT
	s   *Scheduler
	srv *store.Server
	now time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	data := t.TempDir()
	st, err := store.OpenSQLite(ctx, filepath.Join(data, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	node, _ := st.EnsureLocalNode(ctx, "local", []byte("x"))
	srv := &store.Server{NodeID: node.ID, Name: "Survival", Runtime: "native", Software: "paper", Kind: "server",
		MCVersion: "1.21.10", MemoryMB: 1024, Port: 30001, InstallState: store.InstallInstalled}
	if err := st.CreateServer(ctx, srv, ""); err != nil {
		t.Fatal(err)
	}
	rt := &fakeRT{base: filepath.Join(data, "servers"), state: serverrt.StateStopped}
	rt.Disk = backupfs.Disk{Root: filepath.Join(data, "backups"), ServerDir: rt.Dir}
	os.MkdirAll(rt.Dir(srv.ID), 0o750)
	os.WriteFile(filepath.Join(rt.Dir(srv.ID), "server.properties"), []byte("motd=x\n"), 0o644)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bk := backup.New(st, func(string) backup.Node { return rt }, log)
	e := &env{st: st, rt: rt, srv: srv, now: time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)}
	e.s = New(st, func(string) Runtime { return rt }, bk, log)
	e.s.now = func() time.Time { return e.now }
	e.s.tick = time.Millisecond
	if err := e.s.SetLocation(ctx, time.UTC); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) add(t *testing.T, v *store.Schedule) *store.Schedule {
	t.Helper()
	v.ServerID, v.Enabled = e.srv.ID, true
	if err := e.s.Plan(v); err != nil {
		t.Fatal(err)
	}
	if err := e.st.CreateSchedule(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	return v
}

func (e *env) get(t *testing.T, id string) *store.Schedule {
	v, err := e.st.Schedule(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCatchUp(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	recent := e.add(t, &store.Schedule{Kind: store.ScheduleCommand, Cron: "0 4 * * *", Payload: "say hi"})
	old := e.add(t, &store.Schedule{Kind: store.ScheduleCommand, Cron: "0 4 * * *", Payload: "say hi"})
	// the panel was down: one run 6 h ago, one 2 days ago
	sixAgo, twoDays := e.now.Add(-6*time.Hour), e.now.Add(-50*time.Hour)
	e.st.SetScheduleNext(ctx, recent.ID, &sixAgo)
	e.st.SetScheduleNext(ctx, old.ID, &twoDays)

	e.s.catchUp(ctx)
	if v := e.get(t, recent.ID); !v.NextRun.Equal(sixAgo) || v.LastStatus != "" {
		t.Errorf("recent miss should stay due: %+v", v)
	}
	if v := e.get(t, old.ID); v.LastStatus != store.RunSkipped || !v.NextRun.Equal(time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)) {
		t.Errorf("old miss should be skipped and planned for tomorrow: %+v", v)
	}
	due, _ := e.st.DueSchedules(ctx, e.now)
	if len(due) != 1 || due[0].ID != recent.ID {
		t.Errorf("due: %v", due)
	}
}

func TestLoopRunsDueOnce(t *testing.T) {
	e := newEnv(t)
	e.rt.state = serverrt.StateRunning
	v := e.add(t, &store.Schedule{Kind: store.ScheduleCommand, Cron: "*/5 * * * *", Payload: "# comment\n/say one\n\nsave-all\n"})
	// due 3 minutes ago
	e.now = time.Date(2026, 11, 29, 9, 58, 0, 0, time.UTC)
	past := time.Date(2026, 11, 29, 9, 55, 0, 0, time.UTC)
	e.st.SetScheduleNext(context.Background(), v.ID, &past)

	ctx, cancel := context.WithCancel(context.Background())
	e.s.Start(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for e.get(t, v.ID).LastStatus == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	e.s.Wait()
	got := e.get(t, v.ID)
	if got.LastStatus != store.RunOK || !got.NextRun.Equal(time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("after the run: %+v", got)
	}
	if want := []string{"say one", "save-all"}; !slices.Equal(e.rt.cmds, want) {
		t.Errorf("commands %v, want %v", e.rt.cmds, want)
	}
}

func TestCommandAndRestartSkipStoppedServer(t *testing.T) {
	e := newEnv(t)
	for _, kind := range []string{store.ScheduleCommand, store.ScheduleRestart} {
		v := e.add(t, &store.Schedule{Kind: kind, Cron: "@daily", Payload: "say x"})
		e.s.RunNow(v)
		e.s.Wait()
		if got := e.get(t, v.ID); got.LastStatus != store.RunSkipped {
			t.Errorf("%s on a stopped server: %+v", kind, got)
		}
	}
	if e.rt.starts != 0 {
		t.Error("a stopped server was started")
	}
}

func TestRestartWithCountdown(t *testing.T) {
	e := newEnv(t)
	e.st.SetServerSoftware(context.Background(), e.srv.ID, "paper", "server", "1.12.2", "")
	e.rt.state = serverrt.StateRunning
	v := e.add(t, &store.Schedule{Kind: store.ScheduleRestart, Cron: "0 5 * * *", WarnSeconds: 65})
	if err := e.s.RunNow(v); err != nil {
		t.Fatal(err)
	}
	e.s.Wait()
	if got := e.get(t, v.ID); got.LastStatus != store.RunOK {
		t.Fatalf("restart: %+v", got)
	}
	// an old server: plain say at every mark
	want := []string{"say Server restarts in 65 seconds.", "say Server restarts in 1 minute.", "say Server restarts in 30 seconds.",
		"say Server restarts in 10 seconds.", "say Server restarts in 5 seconds.", "say Server restarts in 4 seconds.",
		"say Server restarts in 3 seconds.", "say Server restarts in 2 seconds.", "say Server restarts in 1 second."}
	if !slices.Equal(e.rt.cmds, want) {
		t.Errorf("countdown %q", e.rt.cmds)
	}
	if e.rt.stops != 1 || e.rt.starts != 1 {
		t.Errorf("stops %d starts %d", e.rt.stops, e.rt.starts)
	}
}

func TestScheduledBackupAndNoOverlap(t *testing.T) {
	e := newEnv(t)
	v := e.add(t, &store.Schedule{Kind: store.ScheduleBackup, Cron: "0 4 * * *", Keep: 3, Name: "nightly"})
	// a restart holds the server's task lock: the backup waits for it, it does not fail
	unlock, err := e.s.bk.TryLock(e.srv.ID, backup.Operation{Kind: "restart"})
	if err != nil {
		t.Fatal(err)
	}
	e.s.RunNow(v)
	if err := e.s.RunNow(v); err != ErrRunning {
		t.Errorf("second RunNow: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := e.get(t, v.ID); got.LastStatus != "" {
		t.Errorf("ran while the server was busy: %+v", got)
	}
	unlock()
	e.s.Wait()
	if got := e.get(t, v.ID); got.LastStatus != store.RunOK {
		t.Fatalf("backup run: %+v", got)
	}
	list, _ := e.st.Backups(context.Background(), e.srv.ID)
	if len(list) != 1 || list[0].Kind != store.BackupScheduled || list[0].ScheduleID != v.ID || list[0].Note != "nightly" {
		t.Errorf("backups %+v", list)
	}
}

func TestOfflineNodeFailsClearly(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	// a second server on a node whose agent is away; the first one runs fine
	node, _ := e.st.CreateNode(ctx, "remote", []byte("y"))
	away := &store.Server{NodeID: node.ID, Name: "Away", Runtime: "native", Software: "paper", Kind: "server",
		MCVersion: "1.21.10", MemoryMB: 1024, Port: 30002, InstallState: store.InstallInstalled}
	if err := e.st.CreateServer(ctx, away, ""); err != nil {
		t.Fatal(err)
	}
	offline := &fakeRT{base: e.rt.base, state: serverrt.StateUnknown}
	e.s.nodes = func(id string) Runtime {
		if id == node.ID {
			return offline
		}
		return e.rt
	}
	e.rt.state = serverrt.StateRunning
	for _, kind := range []string{store.ScheduleBackup, store.ScheduleRestart, store.ScheduleCommand} {
		v := &store.Schedule{ServerID: away.ID, Enabled: true, Kind: kind, Cron: "0 4 * * *", Payload: "say hi"}
		e.s.Plan(v)
		e.st.CreateSchedule(ctx, v)
		e.s.RunNow(v)
		e.s.Wait()
		if got := e.get(t, v.ID); got.LastStatus != store.RunFailed || !strings.Contains(got.LastError, "node is offline") {
			t.Errorf("%s on an offline node: %s %q", kind, got.LastStatus, got.LastError)
		}
	}
	ok := e.add(t, &store.Schedule{Kind: store.ScheduleCommand, Cron: "0 4 * * *", Payload: "say hi"})
	e.s.RunNow(ok)
	e.s.Wait()
	if got := e.get(t, ok.ID); got.LastStatus != store.RunOK {
		t.Errorf("server on the local node: %s %q", got.LastStatus, got.LastError)
	}
}

func TestScheduledRestartUsesTellrawAndSkipsEmpty(t *testing.T) {
	e := newEnv(t)
	e.rt.state = serverrt.StateRunning
	v := e.add(t, &store.Schedule{Kind: store.ScheduleRestart, Cron: "0 5 * * *", WarnSeconds: 12})
	e.s.RunNow(v)
	e.s.Wait()
	if got := e.get(t, v.ID); got.LastStatus != store.RunOK {
		t.Fatalf("restart: %+v", got)
	}
	if len(e.rt.cmds) != 12 || e.rt.cmds[0] != `tellraw @a {"text":"Server restarts in 12 seconds.","color":"gold"}` ||
		!strings.HasPrefix(e.rt.cmds[len(e.rt.cmds)-1], "title @a actionbar ") {
		t.Errorf("commands %q", e.rt.cmds)
	}

	// nobody online: restarted at once, without warnings
	e.rt.cmds = nil
	e.s.countdown().Online = func(context.Context, *store.Server) (int, bool, bool) { return 0, true, true }
	v = e.add(t, &store.Schedule{Kind: store.ScheduleRestart, Cron: "0 6 * * *", WarnSeconds: 600})
	e.s.RunNow(v)
	e.s.Wait()
	if got := e.get(t, v.ID); got.LastStatus != store.RunOK || len(e.rt.cmds) != 0 || e.rt.starts != 2 {
		t.Errorf("empty server: %+v %q starts %d", got, e.rt.cmds, e.rt.starts)
	}
}
