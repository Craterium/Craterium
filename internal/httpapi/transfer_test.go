package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/agentlink"
	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/config"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// ---- two fake nodes ----

// fakeNode is a node's runtime without processes: folders, backups (the
// real backupfs.Disk), file operations, states and holds. fakeLocal adds what
// the panel's own node has (BackupStore), fakeAgent what an agent with
// backup.store has (receive over a stream, register).
type fakeNode struct {
	nodes.Runtime // anything not used here panics
	disk          backupfs.Disk
	dir           string

	mu    sync.Mutex
	state map[string]serverrt.State
	held  map[string]string
	notes []string

	failReplace error // BackupReplace fails with it
}

func newFakeNode(t *testing.T) *fakeNode {
	root := t.TempDir()
	f := &fakeNode{dir: filepath.Join(root, "servers"), state: map[string]serverrt.State{}, held: map[string]string{}}
	f.disk = backupfs.Disk{Root: filepath.Join(root, "backups"), ServerDir: func(id string) string { return filepath.Join(f.dir, id) }}
	return f
}

func (f *fakeNode) write(t *testing.T, id, p, content string) {
	t.Helper()
	full := filepath.Join(f.dir, id, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *fakeNode) read(id, p string) string {
	b, err := os.ReadFile(filepath.Join(f.dir, id, p))
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

func (f *fakeNode) exists(id, p string) bool {
	_, err := os.Lstat(filepath.Join(f.dir, id, p))
	return err == nil
}

func (f *fakeNode) Status(id string) (serverrt.State, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if st, ok := f.state[id]; ok {
		return st, time.Time{}
	}
	return serverrt.StateStopped, time.Time{}
}
func (f *fakeNode) setState(id string, st serverrt.State) {
	f.mu.Lock()
	f.state[id] = st
	f.mu.Unlock()
}
func (f *fakeNode) Subscribe(string) (serverrt.Snapshot, <-chan serverrt.Event, func()) {
	return serverrt.Snapshot{}, make(chan serverrt.Event), func() {}
}
func (f *fakeNode) CanCommand(string) bool    { return false }
func (f *fakeNode) HasDocker() bool           { return true }
func (f *fakeNode) Command(_, _ string) error { return nil }
func (f *fakeNode) Note(_, format string, a ...any) {
	f.mu.Lock()
	f.notes = append(f.notes, format)
	f.mu.Unlock()
}
func (f *fakeNode) Start(s *serverrt.Server) error {
	if why := f.Held(s.ID); why != "" {
		return errors.New("held: " + why)
	}
	f.setState(s.ID, serverrt.StateRunning)
	return nil
}
func (f *fakeNode) Stop(id string) error {
	f.setState(id, serverrt.StateStopped)
	return nil
}
func (f *fakeNode) WaitStopped(id string, _ time.Duration) bool {
	st, _ := f.Status(id)
	return st == serverrt.StateStopped
}
func (f *fakeNode) Hold(id, reason string) (func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held[id] != "" {
		return nil, serverrt.ErrHeld
	}
	f.held[id] = reason
	return func() {
		f.mu.Lock()
		delete(f.held, id)
		f.mu.Unlock()
	}, nil
}
func (f *fakeNode) Held(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held[id]
}
func (f *fakeNode) Delete(_ context.Context, id string) error {
	if f.Held(id) != "" {
		return serverrt.ErrBusy
	}
	return os.RemoveAll(filepath.Join(f.dir, id))
}
func (f *fakeNode) FileOp(ctx context.Context, id, op string, params, out any) error {
	root, err := os.OpenRoot(filepath.Join(f.dir, id))
	if err != nil {
		return &fileops.Error{Code: fileops.CodeConflict, Message: "The server has no files yet."}
	}
	defer root.Close()
	raw, _ := json.Marshal(params)
	res, err := fileops.DoContext(ctx, root, op, raw)
	if err != nil || out == nil {
		return err
	}
	b, _ := json.Marshal(res)
	return json.Unmarshal(b, out)
}
func (f *fakeNode) Upload(_ context.Context, id, p string, r io.Reader) (int64, error) {
	root, err := os.OpenRoot(filepath.Join(f.dir, id))
	if err != nil {
		return 0, err
	}
	defer root.Close()
	return fileops.Upload(root, p, r)
}
func (f *fakeNode) BackupArchive(ctx context.Context, id string, req backupfs.ArchiveRequest) (backupfs.ArchiveResult, error) {
	return f.disk.BackupArchive(ctx, id, req)
}
func (f *fakeNode) BackupUpload(ctx context.Context, id, file string, t backupfs.S3Target) error {
	return f.disk.BackupUpload(ctx, id, file, t)
}
func (f *fakeNode) BackupRemove(ctx context.Context, id, file string) error {
	return f.disk.BackupRemove(ctx, id, file)
}
func (f *fakeNode) BackupOpen(ctx context.Context, id, file string) (io.ReadCloser, int64, error) {
	return f.disk.BackupOpen(ctx, id, file)
}
func (f *fakeNode) BackupReplace(ctx context.Context, id string, src backupfs.Source) ([]string, error) {
	if f.failReplace != nil {
		return nil, f.failReplace
	}
	if st, _ := f.Status(id); st != serverrt.StateStopped {
		return nil, errors.New("not stopped")
	}
	return f.disk.BackupReplace(ctx, id, src)
}

// archives lists the files in the node's backups folder of a server.
func (f *fakeNode) archives(id string) []string {
	m, _ := filepath.Glob(filepath.Join(f.disk.Root, id, "*"))
	for k := range m {
		m[k] = filepath.Base(m[k])
	}
	return m
}

// fakeLocal cannot be compared, like nodes.Local: comparing runtimes panics.
type fakeLocal struct {
	*fakeNode
	_ [0]func()
}

func (f fakeLocal) BackupStore(ctx context.Context, id, file string, r io.Reader) (int64, string, error) {
	return f.disk.BackupStore(ctx, id, file, r)
}

type fakeAgent struct {
	*fakeNode
	canReceive  bool
	failReceive error
	registered  map[string]bool
}

func (f *fakeAgent) CanReceiveBackups() (bool, bool) { return f.canReceive, true }
func (f *fakeAgent) BackupReceive(ctx context.Context, id, file string, r io.Reader, size int64, sha string) error {
	if f.failReceive != nil {
		io.CopyN(io.Discard, r, size/2)
		return f.failReceive
	}
	if !f.registered[id] {
		return errors.New("this node does not know that server")
	}
	return f.disk.BackupReceive(ctx, id, file, r, size, sha)
}
func (f *fakeAgent) Register(_ context.Context, s *serverrt.Server) error {
	if s.InstallState != serverrt.InstallInstalled {
		return errors.New("registered as not installed")
	}
	f.registered[s.ID] = true
	return nil
}

// ---- the panel ----

type transferPanel struct {
	admin  *testPanel
	st     *store.Store
	srv    *Server
	local  *fakeNode
	agent  *fakeAgent
	lnode  string
	anode  string
	mainID string
}

func newTransferPanel(t *testing.T) *transferPanel {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.OpenSQLite(ctx, filepath.Join(dataDir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Defaults()
	cfg.Data.Dir = dataDir
	srv, err := New(cfg, st, agentlink.New(st, log, "test"), log, "test")
	if err != nil {
		t.Fatal(err)
	}
	ln, err := st.EnsureLocalNode(ctx, "local", []byte("unused"))
	if err != nil {
		t.Fatal(err)
	}
	an, err := st.CreateNode(ctx, "far", []byte("hash"))
	if err != nil {
		t.Fatal(err)
	}
	local := newFakeNode(t)
	agent := &fakeAgent{fakeNode: newFakeNode(t), canReceive: true, registered: map[string]bool{}}
	srv.localNode = ln.ID
	srv.nodes = nodes.NewRegistry(ln.ID, fakeLocal{fakeNode: local}, func(id string) nodes.Runtime {
		if id == an.ID {
			return agent
		}
		return nil
	})
	srv.onlineHook = func(string) bool { return true }
	reg := srv.nodes
	bk := backup.New(st, func(id string) backup.Node {
		if rt := reg.For(id); rt != nil {
			return rt
		}
		return nil
	}, log)
	srv.SetBackups(bk, nil)

	v := &store.Server{NodeID: ln.ID, Name: "Survival", Runtime: "docker", Software: "paper", Kind: "server",
		MCVersion: "26.1", Build: "7", MemoryMB: 1024, Port: 30001, Hostname: "survival.example.com", InstallState: store.InstallInstalled, Category: "Main"}
	if err := st.CreateServer(ctx, v, ""); err != nil {
		t.Fatal(err)
	}
	local.write(t, v.ID, "server.properties", "#Minecraft server properties\nmotd=Survival\nserver-port=30001\nlevel-name=world\nenable-rcon=true\nrcon.password=secret\nmax-players=50\n")
	local.write(t, v.ID, "world/level.dat", "main level")
	local.write(t, v.ID, "world/region/r.0.0.mca", "main region")
	local.write(t, v.ID, "plugins/Essentials/config.yml", "main essentials")
	local.write(t, v.ID, "plugins/LuckPerms.jar", "lp jar")
	local.write(t, v.ID, "bukkit.yml", "main bukkit")
	local.write(t, v.ID, "paper-26.1-7.jar", "jar")
	local.write(t, v.ID, "eula.txt", "eula=true\n")

	code, _ := srv.SetupCode(ctx)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	admin := &testPanel{t: t, url: ts.URL, code: code, c: &http.Client{Jar: jar}}
	if c := admin.do("POST", "/api/v1/setup", map[string]string{
		"code": code, "instance_name": "Test", "public_url": ts.URL,
		"username": "alice", "display_name": "Alice", "password": "a very good password",
	}, nil); c != 200 {
		t.Fatalf("setup: %d", c)
	}
	return &transferPanel{admin: admin, st: st, srv: srv, local: local, agent: agent, lnode: ln.ID, anode: an.ID, mainID: v.ID}
}

type transferView struct {
	Transfer *store.ServerTransfer `json:"transfer"`
	Running  bool                  `json:"running"`
	Report   transferReport        `json:"report"`
	Server   struct {
		ID string `json:"id"`
	} `json:"server"`
}

// wait polls the server's job until it ended.
func (p *transferPanel) wait(t *testing.T, id string) transferView {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var v transferView
		if c := p.admin.do("GET", "/api/v1/servers/"+id+"/transfer", nil, &v); c != 200 {
			t.Fatalf("transfer status: %d", c)
		}
		if v.Transfer != nil && !v.Running {
			// the lock is released right after the record is saved
			time.Sleep(50 * time.Millisecond)
			return v
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the job did not end")
	return transferView{}
}

func (p *transferPanel) server(t *testing.T, id string) *store.Server {
	t.Helper()
	v, err := p.st.Server(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (p *transferPanel) clone(t *testing.T, body map[string]any) transferView {
	t.Helper()
	var res transferView
	var pr struct{ Detail string }
	if c := p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/clone", body, &res); c != 202 {
		p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/clone", body, &pr)
		t.Fatalf("clone: %d %s", c, pr.Detail)
	}
	return p.wait(t, res.Server.ID)
}

// ---- clone ----

func TestCloneSameNodeWithoutWorld(t *testing.T) {
	p := newTransferPanel(t)
	// a dry run answers the plan and creates nothing
	var plan transferPlan
	if c := p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/clone", map[string]any{"name": "Test", "dry_run": true}, &plan); c != 200 || plan.Port == 0 || plan.NodeName != "local" {
		t.Fatalf("dry run: %d %+v", c, plan)
	}
	if list, _ := p.st.Servers(t.Context()); len(list) != 1 {
		t.Fatal("a dry run created a server")
	}
	// the main server keeps running: the copy is taken live
	p.local.setState(p.mainID, serverrt.StateRunning)
	v := p.clone(t, map[string]any{"name": "Survival test", "worlds": false, "plugins": true})
	if v.Transfer.Status != store.TransferDone {
		t.Fatalf("clone: %+v %+v", v.Transfer, v.Report)
	}
	c := p.server(t, v.Transfer.ServerID)
	if c.CopyOf != p.mainID || c.Hostname != "" || c.Autostart || c.Port == 30001 || c.InstallState != store.InstallInstalled || c.Category != "Main" || c.NodeID != p.lnode {
		t.Fatalf("copy record: %+v", c)
	}
	if p.local.exists(c.ID, "world") {
		t.Fatal("the world was copied")
	}
	if p.local.read(c.ID, "plugins/Essentials/config.yml") != "main essentials" || p.local.read(c.ID, "paper-26.1-7.jar") != "jar" {
		t.Fatal("files missing in the copy")
	}
	props := p.local.read(c.ID, "server.properties")
	if !strings.Contains(props, "enable-rcon=false") || !strings.Contains(props, "server-port="+strconv.Itoa(c.Port)) {
		t.Fatalf("copy properties: %q", props)
	}
	// nothing of the job is left in either backups folder, the main server's
	// files and state are untouched
	if a := p.local.archives(p.mainID); len(a) != 0 {
		t.Fatalf("archives left on the main server: %v", a)
	}
	if a := p.local.archives(c.ID); len(a) != 0 {
		t.Fatalf("archives left on the copy: %v", a)
	}
	if st, _ := p.local.Status(p.mainID); st != serverrt.StateRunning || p.local.read(p.mainID, "world/level.dat") != "main level" {
		t.Fatal("the main server was changed")
	}
	if p.srv.bk.Current(p.mainID) != nil {
		t.Fatal("the main server is still locked")
	}
	var sv struct {
		CopyOfName string `json:"copy_of_name"`
	}
	p.admin.do("GET", "/api/v1/servers/"+c.ID, nil, &sv)
	if sv.CopyOfName != "Survival" {
		t.Fatalf("copy_of_name: %q", sv.CopyOfName)
	}
}

func TestCloneToAgent(t *testing.T) {
	p := newTransferPanel(t)
	v := p.clone(t, map[string]any{"name": "Far test", "node_id": p.anode, "worlds": true})
	if v.Transfer.Status != store.TransferDone {
		t.Fatalf("clone: %+v %+v", v.Transfer, v.Report)
	}
	c := p.server(t, v.Transfer.ServerID)
	if c.NodeID != p.anode || !p.agent.registered[c.ID] {
		t.Fatalf("copy: %+v registered=%v", c, p.agent.registered)
	}
	if p.agent.read(c.ID, "world/region/r.0.0.mca") != "main region" {
		t.Fatal("world not on the agent")
	}
	if a := p.agent.archives(c.ID); len(a) != 0 {
		t.Fatalf("archives left on the agent: %v", a)
	}
}

func TestCloneFailsInTheMiddle(t *testing.T) {
	p := newTransferPanel(t)
	p.agent.failReplace = errors.New("the agent disconnected")
	v := p.clone(t, map[string]any{"name": "Broken", "node_id": p.anode})
	if v.Transfer.Status != store.TransferFailed || !strings.Contains(v.Transfer.Error, "the agent disconnected") {
		t.Fatalf("clone: %+v", v.Transfer)
	}
	c := p.server(t, v.Transfer.ServerID)
	if c.InstallState != store.InstallFailed {
		t.Fatalf("copy state: %+v", c)
	}
	if p.agent.exists(c.ID, ".") || len(p.agent.archives(c.ID)) != 0 || len(p.local.archives(p.mainID)) != 0 {
		t.Fatal("files left after the failed copy")
	}
	if p.srv.bk.Current(p.mainID) != nil || p.srv.bk.Current(c.ID) != nil {
		t.Fatal("locks left")
	}
	// steps say where it stopped
	failed := ""
	for _, s := range v.Report.Steps {
		if s.Status == "failed" {
			failed = s.ID
		}
	}
	if failed != "unpack" {
		t.Fatalf("steps: %+v", v.Report.Steps)
	}
}

func TestCloneRefusals(t *testing.T) {
	p := newTransferPanel(t)
	var pr struct{ Detail string }
	// an old agent and no S3: refused before anything is created
	p.agent.canReceive = false
	if c := p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/clone", map[string]any{"name": "X", "node_id": p.anode}, &pr); c != 409 || !strings.Contains(pr.Detail, "too old") {
		t.Fatalf("old agent: %d %q", c, pr.Detail)
	}
	if c := p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/clone", map[string]any{"name": ""}, nil); c != 422 {
		t.Fatalf("no name: %d", c)
	}
	// busy source
	unlock, _ := p.srv.bk.TryLock(p.mainID, backup.Operation{Kind: "backup"})
	if c := p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/clone", map[string]any{"name": "X"}, &pr); c != 409 {
		t.Fatalf("busy: %d", c)
	}
	unlock()
	if list, _ := p.st.Servers(t.Context()); len(list) != 1 {
		t.Fatal("a refused clone created a server")
	}
}

// ---- refresh ----

// testCopy clones the main server and gives the copy a world of its own.
func (p *transferPanel) testCopy(t *testing.T) string {
	t.Helper()
	v := p.clone(t, map[string]any{"name": "Survival test"})
	id := v.Transfer.ServerID
	p.local.write(t, id, "world/level.dat", "test level")
	p.local.write(t, id, "plugins/Experimental.jar", "only on the test copy")
	p.local.write(t, id, "testonly.yml", "kept")
	props := p.local.read(id, "server.properties")
	p.local.write(t, id, "server.properties", strings.Replace(props, "motd=Survival", "motd=TEST", 1))
	return id
}

func TestRefreshConfigsKeepsWorld(t *testing.T) {
	p := newTransferPanel(t)
	id := p.testCopy(t)
	cur := p.server(t, id)
	// the main server changes while the copy is tested
	p.local.write(t, p.mainID, "plugins/Essentials/config.yml", "main essentials v2")
	p.local.write(t, p.mainID, "bukkit.yml", "main bukkit v2")
	p.local.write(t, p.mainID, "server.properties", "motd=Survival\nserver-port=30001\nlevel-name=world\nmax-players=80\nenable-rcon=true\n")
	p.local.setState(p.mainID, serverrt.StateRunning)

	var res transferView
	if c := p.admin.do("POST", "/api/v1/servers/"+id+"/refresh", map[string]any{"scope": "configs"}, &res); c != 202 {
		t.Fatalf("refresh: %d", c)
	}
	v := p.wait(t, id)
	if v.Transfer.Status != store.TransferDone {
		t.Fatalf("refresh: %+v %+v", v.Transfer, v.Report)
	}
	if p.local.read(id, "world/level.dat") != "test level" {
		t.Fatal("the test copy's world was replaced")
	}
	if p.local.read(id, "plugins/Essentials/config.yml") != "main essentials v2" || p.local.read(id, "bukkit.yml") != "main bukkit v2" {
		t.Fatal("configs not refreshed")
	}
	if p.local.exists(id, "plugins/Experimental.jar") {
		t.Fatal("the plugins folder does not follow the main server")
	}
	if p.local.read(id, "testonly.yml") != "kept" {
		t.Fatal("a file of the test copy was removed")
	}
	props := p.local.read(id, "server.properties")
	if !strings.Contains(props, "max-players=80") || !strings.Contains(props, "motd=TEST") || !strings.Contains(props, "server-port="+strconv.Itoa(cur.Port)) || !strings.Contains(props, "enable-rcon=false") {
		t.Fatalf("merged properties: %q", props)
	}
	// nothing staged is left behind
	top, _ := os.ReadDir(filepath.Join(p.local.dir, id))
	for _, e := range top {
		if strings.HasPrefix(e.Name(), ".refresh") {
			t.Fatalf("left over: %s", e.Name())
		}
	}
	if p.local.read(p.mainID, "world/level.dat") != "main level" {
		t.Fatal("the main server was changed")
	}
}

func TestRefreshAllAnonymised(t *testing.T) {
	p := newTransferPanel(t)
	id := p.testCopy(t)
	const alice = "11111111-2222-4333-8444-555555555555"
	const bob = "66666666-7777-4888-9999-aaaaaaaaaaaa"
	p.local.write(t, p.mainID, "usercache.json", `[{"name":"Alice","uuid":"`+alice+`","expiresOn":"2027-01-01 00:00:00 +0000"},{"name":"Bob","uuid":"`+bob+`","expiresOn":"2027-01-01 00:00:00 +0000"}]`)
	p.local.write(t, p.mainID, "ops.json", `[{"uuid":"`+alice+`","name":"Alice","level":4,"bypassesPlayerLimit":false}]`)
	p.local.write(t, p.mainID, "banned-players.json", `[{"uuid":"`+bob+`","name":"Bob","created":"x","source":"Alice","expires":"forever","reason":"grief"}]`)
	p.local.write(t, p.mainID, "banned-ips.json", `[{"ip":"203.0.113.9","created":"x","source":"Alice","expires":"forever","reason":"x"}]`)
	p.local.write(t, p.mainID, "world/playerdata/"+alice+".dat", "alice data")
	p.local.write(t, p.mainID, "world/stats/"+alice+".json", "alice stats")
	p.local.write(t, p.mainID, "plugins/Essentials/userdata/"+bob+".yml", "bob essentials")
	p.local.write(t, p.mainID, "logs/latest.log", "Alice joined from 203.0.113.9")

	if c := p.admin.do("POST", "/api/v1/servers/"+id+"/refresh", map[string]any{"scope": "all", "anonymise": true}, nil); c != 202 {
		t.Fatalf("refresh: %d", c)
	}
	v := p.wait(t, id)
	if v.Transfer.Status != store.TransferDone {
		t.Fatalf("refresh: %+v %+v", v.Transfer, v.Report)
	}
	if p.local.read(id, "world/level.dat") != "main level" {
		t.Fatal("everything: the world was not replaced")
	}
	var cache []map[string]string
	json.Unmarshal([]byte(p.local.read(id, "usercache.json")), &cache)
	if len(cache) != 2 || cache[0]["name"] != "Player1" || cache[1]["name"] != "Player2" || cache[0]["uuid"] == alice || cache[0]["expiresOn"] == "" {
		t.Fatalf("usercache: %v", cache)
	}
	fakeAlice, fakeBob := cache[0]["uuid"], cache[1]["uuid"]
	ops := p.local.read(id, "ops.json")
	if !strings.Contains(ops, fakeAlice) || !strings.Contains(ops, "Player1") || strings.Contains(ops, "Alice") {
		t.Fatalf("ops: %s", ops)
	}
	bans := p.local.read(id, "banned-players.json")
	if !strings.Contains(bans, fakeBob) || !strings.Contains(bans, `"source": "Player1"`) || strings.Contains(bans, bob) {
		t.Fatalf("bans: %s", bans)
	}
	if strings.TrimSpace(p.local.read(id, "banned-ips.json")) != "[]" {
		t.Fatal("banned IPs kept")
	}
	if p.local.read(id, "world/playerdata/"+fakeAlice+".dat") != "alice data" || p.local.read(id, "world/stats/"+fakeAlice+".json") != "alice stats" || p.local.exists(id, "world/playerdata/"+alice+".dat") {
		t.Fatal("player data not renamed consistently")
	}
	if p.local.read(id, "plugins/Essentials/userdata/"+fakeBob+".yml") != "bob essentials" {
		t.Fatal("plugin player file not renamed")
	}
	if p.local.exists(id, "logs") {
		t.Fatal("logs kept")
	}
	// the main server keeps its real data
	if !p.local.exists(p.mainID, "world/playerdata/"+alice+".dat") || !strings.Contains(p.local.read(p.mainID, "ops.json"), "Alice") {
		t.Fatal("the main server was anonymised")
	}
}

func TestRefreshOnlyIntoTestCopies(t *testing.T) {
	p := newTransferPanel(t)
	id := p.testCopy(t)
	var pr struct{ Detail string }
	// the main server is never a refresh target: nothing flows back
	if c := p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/refresh", map[string]any{"scope": "all"}, &pr); c != 409 || !strings.Contains(pr.Detail, "not a test copy") {
		t.Fatalf("main as target: %d %q", c, pr.Detail)
	}
	// a running test copy is refused
	p.local.setState(id, serverrt.StateRunning)
	if c := p.admin.do("POST", "/api/v1/servers/"+id+"/refresh", map[string]any{"scope": "all"}, &pr); c != 409 || !strings.Contains(pr.Detail, "Stop") {
		t.Fatalf("running copy: %d %q", c, pr.Detail)
	}
	p.local.setState(id, serverrt.StateStopped)
	// unlinked, it is a server of its own
	if c := p.admin.do("DELETE", "/api/v1/servers/"+id+"/copy-of", nil, nil); c != 204 {
		t.Fatalf("unlink: %d", c)
	}
	if c := p.admin.do("POST", "/api/v1/servers/"+id+"/refresh", map[string]any{"scope": "configs"}, nil); c != 409 {
		t.Fatalf("unlinked copy: %d", c)
	}
}

// ---- move ----

func TestMoveToAgentWithBackups(t *testing.T) {
	p := newTransferPanel(t)
	ctx := t.Context()
	b, err := p.srv.bk.Run(ctx, backup.Request{Server: p.server(t, p.mainID), Kind: store.BackupManual, Note: "before"})
	if err != nil {
		t.Fatal(err)
	}
	p.local.setState(p.mainID, serverrt.StateRunning)

	var plan transferPlan
	if c := p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/move", map[string]any{"node_id": p.anode, "dry_run": true}, &plan); c != 200 || plan.Port != 30001 || plan.PortNote != "" {
		t.Fatalf("dry run: %d %+v", c, plan)
	}
	if c := p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/move", map[string]any{"node_id": p.anode}, nil); c != 202 {
		t.Fatalf("move: %d", c)
	}
	v := p.wait(t, p.mainID)
	if v.Transfer.Status != store.TransferDone {
		t.Fatalf("move: %+v %+v", v.Transfer, v.Report)
	}
	moved := p.server(t, p.mainID)
	if moved.NodeID != p.anode || moved.Port != 30001 {
		t.Fatalf("record: %+v", moved)
	}
	if p.agent.read(p.mainID, "world/level.dat") != "main level" || p.local.exists(p.mainID, ".") {
		t.Fatal("files not moved, or left on the old node")
	}
	if got := p.agent.archives(p.mainID); len(got) != 1 || got[0] != b.File {
		t.Fatalf("backups on the new node: %v", got)
	}
	if got := p.local.archives(p.mainID); len(got) != 0 {
		t.Fatalf("backups left on the old node: %v", got)
	}
	// it was running: it runs on the new node
	if st, _ := p.agent.Status(p.mainID); st != serverrt.StateRunning {
		t.Fatalf("state on the new node: %s", st)
	}
	// the moved backup restores from the new node
	if _, _, err := p.agent.BackupOpen(ctx, p.mainID, b.File); err != nil {
		t.Fatal(err)
	}
}

func TestMoveFailsAndStays(t *testing.T) {
	p := newTransferPanel(t)
	p.agent.failReceive = errors.New("connection lost")
	p.local.setState(p.mainID, serverrt.StateRunning)
	if c := p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/move", map[string]any{"node_id": p.anode}, nil); c != 202 {
		t.Fatalf("move: %d", c)
	}
	v := p.wait(t, p.mainID)
	if v.Transfer.Status != store.TransferFailed || !strings.Contains(v.Transfer.Error, "stayed on local") || !strings.Contains(v.Transfer.Error, "started again") {
		t.Fatalf("move: %+v", v.Transfer)
	}
	cur := p.server(t, p.mainID)
	if cur.NodeID != p.lnode || p.local.read(p.mainID, "world/level.dat") != "main level" {
		t.Fatal("the server did not stay where it was")
	}
	if st, _ := p.local.Status(p.mainID); st != serverrt.StateRunning || p.local.Held(p.mainID) != "" {
		t.Fatal("not started again, or still held")
	}
	if p.agent.exists(p.mainID, ".") || len(p.local.archives(p.mainID)) != 0 {
		t.Fatal("files left after the failed move")
	}
}

func TestMoveRefusals(t *testing.T) {
	p := newTransferPanel(t)
	var pr struct{ Detail string }
	if c := p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/move", map[string]any{"node_id": p.lnode}, &pr); c != 422 {
		t.Fatalf("same node: %d", c)
	}
	// an extra port that is taken on the target
	other := &store.Server{NodeID: p.anode, Name: "Other", Runtime: "docker", Software: "paper", Kind: "server", MCVersion: "26.1", Build: "1", MemoryMB: 1024, Port: 30500, InstallState: store.InstallInstalled}
	p.st.CreateServer(t.Context(), other, "")
	p.st.SetExtraPorts(t.Context(), p.mainID, []serverrt.Port{{Port: 30500, Protocol: "udp"}})
	if c := p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/move", map[string]any{"node_id": p.anode}, &pr); c != 409 || !strings.Contains(pr.Detail, "30500") {
		t.Fatalf("taken extra port: %d %q", c, pr.Detail)
	}
	p.st.SetExtraPorts(t.Context(), p.mainID, nil)
	// the game port is taken there: a new one, said before
	p.st.MoveServer(t.Context(), other.ID, p.anode, 30001)
	var plan transferPlan
	if c := p.admin.do("POST", "/api/v1/servers/"+p.mainID+"/move", map[string]any{"node_id": p.anode, "dry_run": true}, &plan); c != 200 || plan.Port == 30001 || !strings.Contains(plan.PortNote, "hostname") {
		t.Fatalf("port change: %d %+v", c, plan)
	}
}
