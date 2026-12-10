package agentlink

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// browseAgent answers the browse calls and streams with the same code the
// agent runs (nodeapi.HandleBackupBrowse, BrowseHost.Stream).
func browseAgent(url, token string, disk backupfs.Disk, running *bool, mu *sync.Mutex) func(p *protocol.Peer) {
	return func(p *protocol.Peer) {
		host := nodeapi.BrowseHost{
			Disk: disk,
			HoldStopped: func(string) (func(), error) {
				mu.Lock()
				defer mu.Unlock()
				if *running {
					return nil, &protocol.RemoteError{Code: nodeapi.CodeRunning, Message: "the server is running"}
				}
				return func() {}, nil
			},
			Notify: func(typ string, data any) bool { return p.Notify(context.Background(), typ, data) == nil },
			OpenStream: func(ctx context.Context, tok string) (net.Conn, error) {
				sws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http")+nodeapi.StreamPath+"?token="+tok, &websocket.DialOptions{
					HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}, Subprotocols: []string{protocol.SubProtocol},
				})
				if err != nil {
					return nil, err
				}
				return websocket.NetConn(context.Background(), sws, websocket.MessageBinary), nil
			},
		}
		nodeapi.HandleBackupBrowse(p, host)
		p.Handle(nodeapi.CallBackupArchive, func(ctx context.Context, data json.RawMessage) (any, error) {
			var in nodeapi.BackupArchive
			json.Unmarshal(data, &in)
			return disk.BackupArchive(ctx, in.Server, in.ArchiveRequest)
		})
		p.Handle(nodeapi.CallStream, func(ctx context.Context, data json.RawMessage) (any, error) {
			var in nodeapi.StreamOpen
			json.Unmarshal(data, &in)
			return nil, host.Stream(ctx, in)
		})
	}
}

func TestRemoteBrowse(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	data := t.TempDir()
	st, err := store.OpenSQLite(ctx, filepath.Join(data, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	hub := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)), "test")
	mux := http.NewServeMux()
	mux.Handle(protocol.ConnectPath, hub)
	mux.HandleFunc(nodeapi.StreamPath, hub.ServeStream)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	token, hash := auth.NewToken("crtn_")
	node, _ := st.CreateNode(ctx, "node-a", hash)
	v := &store.Server{NodeID: node.ID, Name: "S", Runtime: "native", Software: "paper", Kind: "server", MCVersion: "1.21.11", Build: "1", MemoryMB: 1024, Port: 30001, InstallState: store.InstallInstalled}
	if err := st.CreateServer(ctx, v, ""); err != nil {
		t.Fatal(err)
	}
	servers := filepath.Join(data, "node", "servers")
	disk := backupfs.Disk{Root: filepath.Join(data, "node", "backups"), ServerDir: func(id string) string { return filepath.Join(servers, id) }}
	dir := filepath.Join(servers, v.ID)
	put := func(rel, content string) {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o750)
		os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o644)
	}
	put("world/level.dat", "level one")
	put("plugins/LuckPerms/config.yml", "storage: h2\n")
	put("server.properties", "motd=one\n")

	r := hub.Remote(node.ID)
	if _, err := r.BackupBrowse(ctx, v.ID, backupfs.BrowseRequest{Name: "a.tar.zst"}); !errors.Is(err, errOffline) {
		t.Fatalf("browse while offline: %v", err)
	}
	var mu sync.Mutex
	running := true
	agent := &fakeAgent{t: t, url: ts.URL, token: token, starts: make(chan string, 4), extra: browseAgent(ts.URL, token, disk, &running, &mu),
		features: []string{nodeapi.FeatureSFTP, nodeapi.FeatureBackupBrowse}}
	agent.connect(ctx)
	waitFor(t, func() bool { s, _ := r.Status(v.ID); return s != serverrt.StateUnknown })
	if !r.CanBrowseBackups() {
		t.Fatal("the agent announced backup.browse")
	}
	if _, err := r.BackupArchive(ctx, v.ID, backupfs.ArchiveRequest{File: "a.tar.zst"}); err != nil {
		t.Fatal(err)
	}
	src := backupfs.Source{File: "a.tar.zst"}
	// as for an older backup: no index yet, built on request with progress
	os.Remove(filepath.Join(disk.Root, v.ID, "a.tar.zst.idx"))
	if _, err := r.BackupBrowse(ctx, v.ID, backupfs.BrowseRequest{Name: "a.tar.zst"}); !errors.Is(err, backupfs.ErrNoIndex) {
		t.Fatalf("browse without an index: %v", err)
	}
	var reports []progress.Progress
	pctx := progress.With(ctx, func(p progress.Progress) {
		mu.Lock()
		reports = append(reports, p)
		mu.Unlock()
	})
	info, err := r.BackupIndex(pctx, v.ID, src)
	if err != nil || !info.Built || info.Files != 3 {
		t.Fatalf("index: %+v %v", info, err)
	}
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(reports) > 0 })

	top, err := r.BackupBrowse(ctx, v.ID, backupfs.BrowseRequest{Name: "a.tar.zst"})
	if err != nil || len(top.Entries) != 3 || top.Entries[0].Name != "plugins" {
		t.Fatalf("top: %+v %v", top, err)
	}
	if _, err := r.BackupBrowse(ctx, v.ID, backupfs.BrowseRequest{Name: "a.tar.zst", Dir: "nope"}); !errors.Is(err, backupfs.ErrNotInBackup) || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("missing folder: %v", err)
	}

	// preview through a stream
	var buf bytes.Buffer
	if err := r.BackupReadTo(ctx, v.ID, src, "plugins/LuckPerms/config.yml", 1<<20, &buf); err != nil || buf.String() != "storage: h2\n" {
		t.Fatalf("read: %q %v", buf.String(), err)
	}
	buf.Reset()
	if err := r.BackupReadTo(ctx, v.ID, src, "server.properties", 3, &buf); !errors.Is(err, backupfs.ErrTooLarge) || buf.Len() != 0 {
		t.Fatalf("too large: %v (%d bytes sent)", err, buf.Len())
	}
	if err := r.BackupReadTo(ctx, v.ID, src, "gone.txt", 0, &buf); !errors.Is(err, backupfs.ErrNotInBackup) {
		t.Fatalf("missing file: %v", err)
	}

	// zip through a stream
	buf.Reset()
	if err := r.BackupZipTo(ctx, v.ID, src, []string{"plugins", "server.properties"}, &buf); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil || len(zr.File) != 4 {
		t.Fatalf("zip: %v", err)
	}

	// restore: a world in place is refused by the node while the server runs
	put("world/level.dat", "level two")
	put("server.properties", "motd=two\n")
	if _, err := r.BackupRestorePaths(ctx, v.ID, backupfs.RestorePathsRequest{Source: src, Paths: []string{"world"}, Stopped: true}); err == nil || !strings.Contains(err.Error(), "running") {
		t.Fatalf("world while running: %v", err)
	}
	res, err := r.BackupRestorePaths(ctx, v.ID, backupfs.RestorePathsRequest{Source: src, Paths: []string{"server.properties"}})
	if err != nil || res.Files != 1 || res.Replaced != 1 {
		t.Fatalf("restore: %+v %v", res, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "server.properties")); string(b) != "motd=one\n" {
		t.Fatalf("after restore: %q", b)
	}
	mu.Lock()
	running = false
	mu.Unlock()
	if _, err := r.BackupRestorePaths(ctx, v.ID, backupfs.RestorePathsRequest{Source: src, Paths: []string{"world"}, Stopped: true, Into: "restored/x"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "restored/x/world/level.dat")); string(b) != "level one" {
		t.Fatalf("side folder: %q", b)
	}
}

// An agent that does not announce backup.browse is refused before anything
// is sent, with a message that says to update it.
func TestRemoteBrowseOldAgent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	data := t.TempDir()
	st, err := store.OpenSQLite(ctx, filepath.Join(data, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	hub := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)), "test")
	mux := http.NewServeMux()
	mux.Handle(protocol.ConnectPath, hub)
	mux.HandleFunc(nodeapi.StreamPath, hub.ServeStream)
	ts := httptest.NewServer(mux)
	defer ts.Close()
	token, hash := auth.NewToken("crtn_")
	node, _ := st.CreateNode(ctx, "node-a", hash)
	v := &store.Server{NodeID: node.ID, Name: "S", Runtime: "native", Software: "paper", Kind: "server", MCVersion: "1.21.11", Build: "1", MemoryMB: 1024, Port: 30001, InstallState: store.InstallInstalled}
	st.CreateServer(ctx, v, "")
	r := hub.Remote(node.ID)
	agent := &fakeAgent{t: t, url: ts.URL, token: token, starts: make(chan string, 4), features: []string{nodeapi.FeatureSFTP}}
	agent.connect(ctx)
	waitFor(t, func() bool { s, _ := r.Status(v.ID); return s != serverrt.StateUnknown })
	if r.CanBrowseBackups() {
		t.Fatal("an old agent can browse")
	}
	src := backupfs.Source{File: "a.tar.zst"}
	for name, err := range map[string]error{
		"index": func() error { _, err := r.BackupIndex(ctx, v.ID, src); return err }(),
		"browse": func() error {
			_, err := r.BackupBrowse(ctx, v.ID, backupfs.BrowseRequest{Name: "a.tar.zst"})
			return err
		}(),
		"restore": func() error {
			_, err := r.BackupRestorePaths(ctx, v.ID, backupfs.RestorePathsRequest{Source: src, Paths: []string{"x"}})
			return err
		}(),
		"read": r.BackupReadTo(ctx, v.ID, src, "x", 0, io.Discard),
		"zip":  r.BackupZipTo(ctx, v.ID, src, []string{"x"}, io.Discard),
	} {
		if !errors.Is(err, ErrAgentTooOld) || !strings.Contains(err.Error(), "update") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
