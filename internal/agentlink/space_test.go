package agentlink

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Free space of a remote node comes from its metrics; the folder size from
// disk.usage, or ErrSizeUnknown from an agent without it.
func TestRemoteSpace(t *testing.T) {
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
	ts := httptest.NewServer(mux)
	defer ts.Close()
	token, hash := auth.NewToken("crtn_")
	node, _ := st.CreateNode(ctx, "node-a", hash)
	v := &store.Server{NodeID: node.ID, Name: "S", Runtime: "native", Software: "paper", Kind: "server", MCVersion: "1.21.11", Build: "1", MemoryMB: 1024, Port: 30001, InstallState: store.InstallInstalled}
	st.CreateServer(ctx, v, "")
	dir := filepath.Join(data, "srv")
	os.MkdirAll(filepath.Join(dir, "world"), 0o755)
	os.WriteFile(filepath.Join(dir, "world", "r.mca"), make([]byte, 5000), 0o644)

	var newAgent atomic.Bool
	agent := &fakeAgent{t: t, url: ts.URL, token: token, starts: make(chan string, 4), extra: func(p *protocol.Peer) {
		p.Handle(nodeapi.CallFiles, func(ctx context.Context, data json.RawMessage) (any, error) {
			var in nodeapi.FilesOp
			json.Unmarshal(data, &in)
			if !newAgent.Load() {
				return nil, &protocol.RemoteError{Code: fileops.CodeNotFound, Message: `No such file operation "disk.usage" (update the agent).`}
			}
			root, _ := os.OpenRoot(dir)
			defer root.Close()
			return fileops.DoContext(ctx, root, in.Op, in.Params)
		})
	}}
	r := hub.Remote(node.ID)
	if _, err := r.FreeSpace(ctx); err == nil {
		t.Fatal("free space while offline")
	}
	agent.connect(ctx)
	waitFor(t, func() bool { s, _ := r.Status(v.ID); return s != serverrt.StateUnknown })

	if _, err := r.FreeSpace(ctx); err == nil {
		t.Fatal("free space before any sample")
	}
	if _, err := r.BackupList(ctx); !errors.Is(err, ErrAgentTooOld) {
		t.Fatalf("backup.list on an older agent: %v", err)
	}
	hub.storeMetrics(node.ID, nodeapi.Metrics{At: time.Now().Unix(), DiskUsed: 600, DiskTotal: 1000})
	if free, err := r.FreeSpace(ctx); err != nil || free != 400 {
		t.Fatalf("free: %d %v", free, err)
	}
	if _, err := r.ServerSize(ctx, v.ID); !errors.Is(err, backupfs.ErrSizeUnknown) {
		t.Fatalf("older agent: %v", err)
	}
	newAgent.Store(true)
	if size, err := r.ServerSize(ctx, v.ID); err != nil || size != 5000 {
		t.Fatalf("size: %d %v", size, err)
	}
	// disk.usage also brings a fresh free-space reading
	if free, _ := r.FreeSpace(ctx); free == 400 {
		t.Fatal("free space not updated from disk.usage")
	}
}
