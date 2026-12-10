package backup

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// fakeRT stands in for serverrt.Manager: it records commands and answers
// "save-all flush" like a Paper server (unless silent).
type fakeRT struct {
	base string
	backupfs.Disk

	mu       sync.Mutex
	state    serverrt.State
	cmds     []string
	subs     []chan serverrt.Event
	silent   bool
	noCmd    bool
	starts   int
	held     string
	stopping chan struct{}
}

func (f *fakeRT) Dir(id string) string { return filepath.Join(f.base, id) }
func (f *fakeRT) Status(string) (serverrt.State, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state, time.Time{}
}
func (f *fakeRT) Subscribe(string) (serverrt.Snapshot, <-chan serverrt.Event, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := make(chan serverrt.Event, 16)
	f.subs = append(f.subs, c)
	return serverrt.Snapshot{}, c, func() {}
}
func (f *fakeRT) Command(_ string, line string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state != serverrt.StateRunning {
		return serverrt.ErrNotRunning
	}
	f.cmds = append(f.cmds, line)
	if line == "save-all flush" && !f.silent {
		for _, c := range f.subs {
			c <- serverrt.Event{Type: "line", Line: "[12:00:01 INFO]: <Steve> Saved the game"} // chat, not the server
			c <- serverrt.Event{Type: "line", Line: "\x1b[0m[12:00:02 INFO]: Saved the game\x1b[0m"}
		}
	}
	return nil
}
func (f *fakeRT) CanCommand(string) bool                 { return !f.noCmd }
func (f *fakeRT) Note(string, string, ...any)            {}
func (f *fakeRT) WaitStopped(string, time.Duration) bool { return true }
func (f *fakeRT) Stop(string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = serverrt.StateStopped
	return nil
}
func (f *fakeRT) Start(*serverrt.Server) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held != "" {
		return serverrt.ErrHeld
	}
	f.starts++
	f.state = serverrt.StateRunning
	return nil
}
func (f *fakeRT) Hold(_, reason string) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.held = reason
	return func() { f.mu.Lock(); f.held = ""; f.mu.Unlock() }, nil
}

type env struct {
	st  *store.Store
	rt  *fakeRT
	svc *Service
	srv *store.Server
	dir string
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
	node, err := st.EnsureLocalNode(ctx, "local", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &store.Server{NodeID: node.ID, Name: "Survival", Runtime: "native", Software: "paper", Kind: "server",
		MCVersion: "1.21.10", MemoryMB: 1024, Port: 30001, InstallState: store.InstallInstalled}
	if err := st.CreateServer(ctx, srv, ""); err != nil {
		t.Fatal(err)
	}
	rt := &fakeRT{base: filepath.Join(data, "servers"), state: serverrt.StateStopped}
	rt.Disk = backupfs.Disk{Root: filepath.Join(data, "backups"), ServerDir: rt.Dir}
	svc := New(st, func(string) Node { return rt }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.saveTimeout = 200 * time.Millisecond
	// one second apart, so "newest" is well defined
	var clockMu sync.Mutex
	clock := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)
	svc.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		clock = clock.Add(time.Second)
		return clock
	}
	dir := rt.Dir(srv.ID)
	write(t, dir, "server.properties", "motd=one\n", 0o644)
	write(t, dir, "world/level.dat", "level one", 0o644)
	write(t, dir, ".craterium/console.log", "log", 0o600)
	return &env{st: st, rt: rt, svc: svc, srv: srv, dir: dir}
}

// path is where a backup's archive is on the (local) node disk.
func (e *env) path(b *store.Backup) string {
	return filepath.Join(e.rt.Root, b.ServerID, b.File)
}

func (e *env) backup(t *testing.T, req Request) *store.Backup {
	t.Helper()
	if req.Server == nil {
		req.Server = e.srv
	}
	if req.Kind == "" {
		req.Kind = store.BackupManual
	}
	b, err := e.svc.Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBackupStoppedServer(t *testing.T) {
	e := newEnv(t)
	b := e.backup(t, Request{Note: "before update"})
	if b.Status != store.BackupDone || b.Size == 0 || len(b.SHA256) != 64 || len(b.Warnings) != 0 {
		t.Fatalf("backup %+v", b)
	}
	if len(e.rt.cmds) != 0 {
		t.Errorf("commands sent to a stopped server: %v", e.rt.cmds)
	}
	fi, err := os.Stat(e.path(b))
	if err != nil || fi.Size() != b.Size {
		t.Fatalf("archive file: %v %v", fi, err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("archive mode %v", fi.Mode())
	}
	if fi, _ := os.Stat(e.rt.Root); fi.Mode().Perm() != 0o700 {
		t.Errorf("backups dir mode %v", fi.Mode())
	}
	got, _ := e.st.Backup(context.Background(), b.ID)
	if got.Status != store.BackupDone || got.Note != "before update" || got.File == "" {
		t.Errorf("stored %+v", got)
	}
}

func TestBackupRunningServerPausesSaving(t *testing.T) {
	e := newEnv(t)
	e.rt.state = serverrt.StateRunning
	b := e.backup(t, Request{})
	if want := []string{"save-off", "save-all flush", "save-on"}; !slices.Equal(e.rt.cmds, want) {
		t.Errorf("commands %v, want %v", e.rt.cmds, want)
	}
	if len(b.Warnings) != 0 {
		t.Errorf("warnings %q", b.Warnings)
	}

	// no "Saved the game": wait for the timeout, warn, and still turn saving back on
	e.rt.cmds, e.rt.silent = nil, true
	b = e.backup(t, Request{})
	if b.Status != store.BackupDone || len(b.Warnings) != 1 || e.rt.cmds[len(e.rt.cmds)-1] != "save-on" {
		t.Errorf("silent server: %+v, commands %v", b, e.rt.cmds)
	}

	// commands impossible (adopted on Windows): archive anyway, with a warning
	e.rt.cmds, e.rt.noCmd = nil, true
	b = e.backup(t, Request{})
	if b.Status != store.BackupDone || len(b.Warnings) != 1 || len(e.rt.cmds) != 0 {
		t.Errorf("no console: %+v, commands %v", b, e.rt.cmds)
	}
}

func TestBackupRefusedWhileInstalling(t *testing.T) {
	e := newEnv(t)
	e.rt.state = serverrt.StateInstalling
	if _, err := e.svc.Run(context.Background(), Request{Server: e.srv, Kind: store.BackupManual}); err == nil {
		t.Fatal("backup while installing")
	}
}

func TestOneTaskPerServer(t *testing.T) {
	e := newEnv(t)
	unlock, err := e.svc.TryLock(e.srv.ID, Operation{Kind: "restart"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Start(Request{Server: e.srv, Kind: store.BackupManual}); err != ErrBusy {
		t.Errorf("second task: %v", err)
	}
	if op := e.svc.Current(e.srv.ID); op == nil || op.Kind != "restart" {
		t.Errorf("current %+v", op)
	}
	unlock()
	b, err := e.svc.Start(Request{Server: e.srv, Kind: store.BackupManual})
	if err != nil || b.Status != store.BackupRunning {
		t.Fatalf("start: %v %+v", err, b)
	}
	// wait for it
	u2, err := e.svc.Lock(context.Background(), e.srv.ID, Operation{Kind: "test"})
	if err != nil {
		t.Fatal(err)
	}
	u2()
	got, _ := e.st.Backup(context.Background(), b.ID)
	if got.Status != store.BackupDone {
		t.Errorf("async backup %+v", got)
	}
}

func kinds(t *testing.T, e *env) (manual, sched, safety int) {
	list, _ := e.st.Backups(context.Background(), e.srv.ID)
	for _, b := range list {
		switch b.Kind {
		case store.BackupManual:
			manual++
		case store.BackupScheduled:
			sched++
		case store.BackupSafety:
			safety++
		}
		if b.File != "" {
			if _, err := os.Stat(e.path(b)); err != nil {
				t.Errorf("listed backup without a file: %v", err)
			}
		}
	}
	return
}

func TestRetention(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	sch := &store.Schedule{ServerID: e.srv.ID, Kind: store.ScheduleBackup, Cron: "0 4 * * *", Keep: 2, Enabled: true}
	if err := e.st.CreateSchedule(ctx, sch); err != nil {
		t.Fatal(err)
	}
	e.backup(t, Request{Note: "manual 1"})
	var last *store.Backup
	for range 4 {
		last = e.backup(t, Request{Kind: store.BackupScheduled, ScheduleID: sch.ID, Keep: 2})
	}
	if m, s, _ := kinds(t, e); m != 1 || s != 2 {
		t.Fatalf("after keep=2: manual %d scheduled %d", m, s)
	}
	if _, err := e.st.Backup(ctx, last.ID); err != nil {
		t.Error("the newest scheduled backup was pruned")
	}
	files, _ := filepath.Glob(filepath.Join(e.rt.Root, e.srv.ID, "*.tar.zst"))
	if len(files) != 3 {
		t.Errorf("%d files on disk, want 3", len(files))
	}

	// the global limit prunes scheduled backups first and never manual ones
	e.st.SetSettings(ctx, map[string]string{store.SettingBackupMax: "2"})
	e.backup(t, Request{Note: "manual 2"})
	if m, s, _ := kinds(t, e); m != 2 || s != 0 {
		t.Fatalf("after limit 2: manual %d scheduled %d", m, s)
	}
	// manual backups beyond the limit are refused
	if _, err := e.svc.Run(ctx, Request{Server: e.srv, Kind: store.BackupManual}); err == nil {
		t.Error("manual backup over the limit")
	}
	// a scheduled one is still taken (and kept: it is the newest)
	e.backup(t, Request{Kind: store.BackupScheduled, ScheduleID: sch.ID, Keep: 2})
	if m, s, _ := kinds(t, e); m != 2 || s != 1 {
		t.Fatalf("scheduled over the limit: manual %d scheduled %d", m, s)
	}
}

func waitIdle(t *testing.T, e *env) {
	t.Helper()
	u, err := e.svc.Lock(context.Background(), e.srv.ID, Operation{Kind: "test"})
	if err != nil {
		t.Fatal(err)
	}
	u()
}

func TestRestore(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	b := e.backup(t, Request{Note: "good state"})

	// the world changes after the backup; the server runs
	write(t, e.dir, "world/level.dat", "level two", 0o644)
	write(t, e.dir, "griefed.txt", "x", 0o644)
	os.WriteFile(filepath.Join(e.dir, ".craterium/console.log"), []byte("current log"), 0o600)
	e.rt.state = serverrt.StateRunning

	if err := e.svc.StartRestore(e.srv, b, ""); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, e)

	if got, _ := os.ReadFile(filepath.Join(e.dir, "world/level.dat")); string(got) != "level one" {
		t.Errorf("level.dat = %q", got)
	}
	if _, err := os.Stat(filepath.Join(e.dir, "griefed.txt")); err == nil {
		t.Error("a file newer than the backup survived the restore")
	}
	if got, _ := os.ReadFile(filepath.Join(e.dir, ".craterium/console.log")); string(got) != "current log" {
		t.Errorf(".craterium was not kept: %q", got)
	}
	if e.rt.starts != 1 || e.rt.held != "" {
		t.Errorf("starts %d, held %q", e.rt.starts, e.rt.held)
	}
	// the safety backup holds the state from before the restore
	list, _ := e.st.Backups(ctx, e.srv.ID)
	var safety *store.Backup
	for _, x := range list {
		if x.Kind == store.BackupSafety {
			safety = x
		}
	}
	if safety == nil || safety.Note != SafetyNote(b) {
		t.Fatalf("no safety backup: %+v", list)
	}
	check := t.TempDir()
	f, _ := os.Open(e.path(safety))
	backupfs.Extract(f, check)
	f.Close()
	if got, _ := os.ReadFile(filepath.Join(check, "griefed.txt")); string(got) != "x" {
		t.Error("safety backup does not hold the pre-restore files")
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(e.dir), ".re*"))
	if len(leftovers) != 0 {
		t.Errorf("leftovers: %v", leftovers)
	}
}

func TestRestoreDamagedBackupKeepsFiles(t *testing.T) {
	e := newEnv(t)
	b := e.backup(t, Request{})
	write(t, e.dir, "world/level.dat", "level two", 0o644)
	// flip a byte in the archive
	p := e.path(b)
	data, _ := os.ReadFile(p)
	data[len(data)-5] ^= 0xff
	os.WriteFile(p, data, 0o600)

	if err := e.svc.StartRestore(e.srv, b, ""); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, e)
	if got, _ := os.ReadFile(filepath.Join(e.dir, "world/level.dat")); string(got) != "level two" {
		t.Errorf("a failed restore changed the files: %q", got)
	}
	if e.rt.held != "" || e.rt.starts != 0 {
		t.Errorf("held %q starts %d", e.rt.held, e.rt.starts)
	}
}

func TestRecoverInterruptedSwap(t *testing.T) {
	e := newEnv(t)
	parent := filepath.Dir(e.dir)
	// crash after the old folder was moved aside, before the new one moved in
	os.Rename(e.dir, filepath.Join(parent, ".replaced-"+e.srv.ID))
	os.MkdirAll(filepath.Join(parent, ".restore-"+e.srv.ID), 0o750)
	b := &store.Backup{ServerID: e.srv.ID, Kind: store.BackupManual}
	e.st.CreateBackup(context.Background(), b)
	os.MkdirAll(filepath.Join(e.rt.Root, e.srv.ID), 0o700)
	os.WriteFile(filepath.Join(e.rt.Root, e.srv.ID, "x.tar.zst.partial"), nil, 0o600)

	e.rt.Disk.Recover(slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.svc.Recover(context.Background())
	if got, _ := os.ReadFile(filepath.Join(e.dir, "world/level.dat")); string(got) != "level one" {
		t.Errorf("server folder not rolled back: %q", got)
	}
	entries, _ := os.ReadDir(parent)
	if len(entries) != 1 {
		t.Errorf("leftovers in %s: %v", parent, entries)
	}
	if got, _ := e.st.Backup(context.Background(), b.ID); got.Status != store.BackupFailed {
		t.Errorf("running backup after recover: %+v", got)
	}
	if p, _ := filepath.Glob(filepath.Join(e.rt.Root, "*", "*.partial")); len(p) != 0 {
		t.Errorf("partial files: %v", p)
	}
}

// memS3 is an object store without auth checks, enough to see what the service
// uploads, downloads and deletes (the client itself is tested in pkg/s3).
type memS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (m *memS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	switch r.Method {
	case "PUT":
		b, _ := io.ReadAll(r.Body)
		m.objects[key] = b
	case "GET":
		b, ok := m.objects[key]
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.Write(b)
	case "DELETE":
		delete(m.objects, key)
		w.WriteHeader(204)
	}
}

func TestS3UploadAndRestore(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	m := &memS3{objects: map[string][]byte{}}
	ts := httptest.NewServer(m)
	defer ts.Close()
	e.st.SetSettings(ctx, map[string]string{
		store.SettingS3Enabled: "true", store.SettingS3Endpoint: ts.URL, store.SettingS3Bucket: "bucket",
		store.SettingS3AccessKey: "a", store.SettingS3SecretKey: "b", store.SettingS3PathStyle: "true",
		store.SettingS3Prefix: "/panel/", store.SettingS3KeepLocal: "false",
	})
	b := e.backup(t, Request{})
	if b.File != "" || !strings.HasPrefix(b.RemoteKey, "panel/"+e.srv.ID+"/") || len(m.objects) != 1 || len(b.Warnings) != 0 {
		t.Fatalf("after upload: %+v, objects %d", b, len(m.objects))
	}
	if files, _ := filepath.Glob(filepath.Join(e.rt.Root, e.srv.ID, "*")); len(files) != 0 {
		t.Errorf("local copy kept: %v", files)
	}

	// restore straight from S3
	write(t, e.dir, "world/level.dat", "level two", 0o644)
	if err := e.svc.StartRestore(e.srv, b, ""); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, e)
	if got, _ := os.ReadFile(filepath.Join(e.dir, "world/level.dat")); string(got) != "level one" {
		t.Errorf("restore from S3: %q", got)
	}

	if err := e.svc.Delete(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.objects[b.RemoteKey]; ok {
		t.Error("object not deleted")
	}

	// S3 unreachable: the backup stays local, with a warning
	ts.Close()
	e.st.SetSettings(ctx, map[string]string{store.SettingS3KeepLocal: "true"})
	b = e.backup(t, Request{})
	if b.Status != store.BackupDone || b.File == "" || b.RemoteKey != "" || len(b.Warnings) != 1 {
		t.Errorf("failed upload: %+v", b)
	}
}

func write(t *testing.T, dir, rel, content string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}
