package agentlink

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// backupHandlers answer the backup calls like the agent does, with a real
// backupfs.Disk, so the test covers the plumbing end to end.
func backupHandlers(t *testing.T, url, token string, disk backupfs.Disk) func(p *protocol.Peer) {
	return func(p *protocol.Peer) {
		p.Handle(nodeapi.CallBackupArchive, func(ctx context.Context, data json.RawMessage) (any, error) {
			var in nodeapi.BackupArchive
			json.Unmarshal(data, &in)
			// progress goes to the panel like the agent sends it
			notify := func(typ string, data any) bool { return p.Notify(context.Background(), typ, data) == nil }
			ctx = progress.With(ctx, nodeapi.ProgressReporter(notify, in.Server, nodeapi.CallBackupArchive, ""))
			return disk.BackupArchive(ctx, in.Server, in.ArchiveRequest)
		})
		p.Handle(nodeapi.CallBackupRemove, func(ctx context.Context, data json.RawMessage) (any, error) {
			var in nodeapi.BackupRemove
			json.Unmarshal(data, &in)
			return nil, disk.BackupRemove(ctx, in.Server, in.File)
		})
		p.Handle(nodeapi.CallBackupReplace, func(ctx context.Context, data json.RawMessage) (any, error) {
			var in nodeapi.BackupReplace
			json.Unmarshal(data, &in)
			w, err := disk.BackupReplace(ctx, in.Server, in.Source)
			if errors.Is(err, backupfs.ErrMissing) {
				return nil, &protocol.RemoteError{Code: nodeapi.CodeBackupMissing, Message: err.Error()}
			}
			return nodeapi.BackupReplaced{Warnings: w}, err
		})
		p.Handle(nodeapi.CallStream, func(ctx context.Context, data json.RawMessage) (any, error) {
			var in nodeapi.StreamOpen
			json.Unmarshal(data, &in)
			dial := func() (net.Conn, error) {
				sws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(url, "http")+nodeapi.StreamPath+"?token="+in.Token, &websocket.DialOptions{
					HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}, Subprotocols: []string{protocol.SubProtocol},
				})
				if err != nil {
					return nil, err
				}
				return websocket.NetConn(context.Background(), sws, websocket.MessageBinary), nil
			}
			if in.Kind == nodeapi.StreamBackupStore {
				c, err := dial()
				if err != nil {
					return nil, err
				}
				defer c.Close()
				return nil, disk.BackupReceive(ctx, in.Server, in.Path, c, in.Size, in.SHA256)
			}
			if in.Kind != nodeapi.StreamBackupDownload {
				return nil, errors.New("unexpected stream " + in.Kind)
			}
			f, _, err := disk.BackupOpen(ctx, in.Server, in.Path)
			if errors.Is(err, backupfs.ErrMissing) {
				return nil, &protocol.RemoteError{Code: nodeapi.CodeBackupMissing, Message: err.Error()}
			}
			if err != nil {
				return nil, err
			}
			defer f.Close()
			c, err := dial()
			if err != nil {
				return nil, err
			}
			_, err = io.Copy(c, f)
			c.Close()
			return nil, err
		})
	}
}

func TestRemoteBackups(t *testing.T) {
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
	if err := st.CreateServer(ctx, v, ""); err != nil {
		t.Fatal(err)
	}
	servers := filepath.Join(data, "node", "servers")
	disk := backupfs.Disk{Root: filepath.Join(data, "node", "backups"), ServerDir: func(id string) string { return filepath.Join(servers, id) }}
	level := filepath.Join(servers, v.ID, "world", "level.dat")
	os.MkdirAll(filepath.Dir(level), 0o750)
	os.WriteFile(level, []byte("level one"), 0o644)

	r := hub.Remote(node.ID)
	if _, err := r.BackupArchive(ctx, v.ID, backupfs.ArchiveRequest{File: "a.tar.zst"}); !errors.Is(err, errOffline) {
		t.Fatalf("archive while offline: %v", err)
	}
	agent := &fakeAgent{t: t, url: ts.URL, token: token, starts: make(chan string, 4), extra: backupHandlers(t, ts.URL, token, disk),
		features: []string{nodeapi.FeatureSFTP, nodeapi.FeatureBackupStore}}
	agent.connect(ctx)
	waitFor(t, func() bool { s, _ := r.Status(v.ID); return s != serverrt.StateUnknown })

	// archive: written on the node, size and checksum come back, and the
	// agent's progress notifications reach the caller's reporter
	var mu sync.Mutex
	var reports []progress.Progress
	pctx := progress.With(ctx, func(p progress.Progress) {
		mu.Lock()
		reports = append(reports, p)
		mu.Unlock()
	})
	res, err := r.BackupArchive(pctx, v.ID, backupfs.ArchiveRequest{File: "a.tar.zst", Ignore: "!bad"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(reports) > 0 && reports[len(reports)-1].Done == int64(len("level one"))
	})
	mu.Lock()
	if last := reports[len(reports)-1]; last.Label != "Archiving" || last.Total != int64(len("level one")) || last.Unit != progress.Bytes {
		t.Fatalf("progress %+v", reports)
	}
	mu.Unlock()
	onNode, _ := os.ReadFile(filepath.Join(disk.Root, v.ID, "a.tar.zst"))
	sum := sha256.Sum256(onNode)
	if res.Size != int64(len(onNode)) || res.SHA256 != hex.EncodeToString(sum[:]) || len(res.Warnings) != 1 {
		t.Fatalf("archive result %+v (file %d bytes)", res, len(onNode))
	}

	// download: the stream carries the same bytes
	rc, size, err := r.BackupOpen(ctx, v.ID, "a.tar.zst")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || size != -1 || string(got) != string(onNode) {
		t.Fatalf("download: %d bytes, size %d, %v", len(got), size, err)
	}
	if _, _, err := r.BackupOpen(ctx, v.ID, "missing.tar.zst"); !errors.Is(err, backupfs.ErrMissing) {
		t.Fatalf("missing download: %v", err)
	}

	// replace: the node swaps the folder; a bad checksum changes nothing
	os.WriteFile(level, []byte("level two"), 0o644)
	if _, err := r.BackupReplace(ctx, v.ID, backupfs.Source{File: "a.tar.zst", SHA256: strings.Repeat("0", 64)}); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("damaged replace: %v", err)
	}
	if b, _ := os.ReadFile(level); string(b) != "level two" {
		t.Fatalf("a failed replace changed the files: %q", b)
	}
	if _, err := r.BackupReplace(ctx, v.ID, backupfs.Source{File: "a.tar.zst", SHA256: res.SHA256}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(level); string(b) != "level one" {
		t.Fatalf("after replace: %q", b)
	}
	if _, err := r.BackupReplace(ctx, v.ID, backupfs.Source{File: "gone.tar.zst"}); !errors.Is(err, backupfs.ErrMissing) {
		t.Fatalf("replace from a missing file: %v", err)
	}

	// hold: the panel refuses starts while a restore owns the folder
	release, err := r.Hold(v.ID, "a backup is being restored")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start(v.Spec()); !errors.Is(err, serverrt.ErrHeld) {
		t.Fatalf("start while held: %v", err)
	}
	if _, err := r.Hold(v.ID, "again"); err == nil {
		t.Fatal("held twice")
	}
	release()
	if r.Held(v.ID) != "" {
		t.Fatal("still held")
	}

	// remove one, then the whole folder of a deleted server
	if err := r.BackupRemove(ctx, v.ID, "a.tar.zst"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(disk.Root, v.ID, "a.tar.zst")); !os.IsNotExist(err) {
		t.Fatalf("file still there: %v", err)
	}
	if err := r.BackupRemove(ctx, v.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(disk.Root, v.ID)); !os.IsNotExist(err) {
		t.Fatalf("folder still there: %v", err)
	}
	if err := r.BackupRemove(ctx, "../etc", ""); err == nil {
		t.Fatal("removed outside the backups folder")
	}

	// receive: an uploaded backup is sent to the node and kept only when
	// size and checksum match
	if ok, online := r.CanReceiveBackups(); !ok || !online {
		t.Fatal("the agent announced backup.store")
	}
	archive := onNode
	asum := sha256.Sum256(archive)
	if err := r.BackupReceive(ctx, v.ID, "up.tar.zst", strings.NewReader(string(archive)), int64(len(archive)), hex.EncodeToString(asum[:])); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(disk.Root, v.ID, "up.tar.zst")); string(b) != string(archive) {
		t.Fatal("the received archive differs")
	}
	if err := r.BackupReceive(ctx, v.ID, "bad.tar.zst", strings.NewReader(string(archive)), int64(len(archive)), strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("damaged receive: %v", err)
	}
	if err := r.BackupReceive(ctx, v.ID, "short.tar.zst", strings.NewReader(string(archive[:3])), int64(len(archive)), hex.EncodeToString(asum[:])); err == nil {
		t.Fatal("a short stream was kept")
	}
	left, _ := filepath.Glob(filepath.Join(disk.Root, v.ID, "*"))
	if len(left) != 1 {
		t.Fatalf("files after failed receives: %v", left)
	}
}

// An agent that does not announce backup.store cannot receive backups; the
// panel then keeps the S3-only path.
func TestRemoteBackupReceiveOldAgent(t *testing.T) {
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
	r := hub.Remote(node.ID)
	if ok, online := r.CanReceiveBackups(); ok || online {
		t.Fatal("offline node can receive")
	}
	agent := &fakeAgent{t: t, url: ts.URL, token: token, starts: make(chan string, 4)}
	agent.connect(ctx)
	waitFor(t, func() bool { on, _ := hub.Online(node.ID); return on })
	waitFor(t, func() bool { _, err := r.peerOrErr(); return err == nil })
	if ok, online := r.CanReceiveBackups(); ok || !online {
		t.Fatal("an agent without the feature can receive")
	}
}
