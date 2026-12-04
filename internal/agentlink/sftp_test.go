package agentlink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pkg/sftp"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
	"github.com/Craterium/Craterium/pkg/sftpd"
)

// TestRemoteSFTP: an SFTP session of a remote server runs on the agent (what
// the agent's stream handler has to do is in the fake below).
func TestRemoteSFTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "t.db"))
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
	v := &store.Server{NodeID: node.ID, Name: "S", Runtime: "docker", Software: "paper", Kind: "server", MCVersion: "1.21.11", Build: "1", MemoryMB: 1024, Port: 30001, InstallState: store.InstallInstalled}
	st.CreateServer(ctx, v, "")

	dir := filepath.Join(t.TempDir(), v.ID)
	os.MkdirAll(dir, 0o750)
	os.WriteFile(filepath.Join(dir, "server.properties"), []byte("motd=remote\n"), 0o640)
	os.MkdirAll(filepath.Join(dir, "plugins", "floodgate"), 0o750)
	os.WriteFile(filepath.Join(dir, "plugins", "floodgate", "key.pem"), []byte("KEY"), 0o640)

	old := true // first: an agent without SFTP
	agent := &fakeAgent{t: t, url: ts.URL, token: token, starts: make(chan string, 4)}
	agent.extra = func(p *protocol.Peer) {
		p.Handle(nodeapi.CallStream, func(ctx context.Context, data json.RawMessage) (any, error) {
			var in nodeapi.StreamOpen
			json.Unmarshal(data, &in)
			if old || in.Kind != nodeapi.StreamSFTP {
				return nil, fmt.Errorf("unknown stream kind %q (update the agent)", in.Kind)
			}
			if in.Server != v.ID {
				return nil, errors.New("unknown server")
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				return nil, err
			}
			defer root.Close()
			sws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+nodeapi.StreamPath+"?token="+in.Token, &websocket.DialOptions{
				HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}, Subprotocols: []string{protocol.SubProtocol},
			})
			if err != nil {
				return nil, err
			}
			c := websocket.NetConn(context.Background(), sws, websocket.MessageBinary)
			defer c.Close()
			return nil, sftpd.Serve(c, root, sftpd.Options{NoRead: in.Paths})
		})
	}
	agent.connect(ctx)
	r := hub.Remote(node.ID)
	waitFor(t, func() bool { s, _ := r.Status(v.ID); return s == serverrt.StateRunning })

	open := func() (*sftp.Client, chan error) {
		cr, sw := io.Pipe()
		sr, cw := io.Pipe()
		done := make(chan error, 1)
		go func() {
			done <- r.ServeSFTP(ctx, v.ID, struct {
				io.Reader
				io.WriteCloser
			}{sr, sw}, sftpd.Options{NoRead: []string{"plugins/floodgate/key.pem"}})
			cw.Close()
			cr.Close()
		}()
		c, err := sftp.NewClientPipe(cr, cw)
		if err != nil {
			return nil, done
		}
		return c, done
	}

	c, done := open()
	if c != nil {
		t.Fatal("an old agent served SFTP")
	}
	if err := <-done; !errors.Is(err, ErrNoSFTP) {
		t.Fatalf("old agent: %v", err)
	}

	old = false
	c, done = open()
	if c == nil {
		t.Fatalf("no session: %v", <-done)
	}
	f, err := c.Open("/server.properties")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if string(b) != "motd=remote\n" {
		t.Fatalf("read %q", b)
	}
	w, err := c.Create("/up.txt")
	if err != nil {
		t.Fatal(err)
	}
	w.Write([]byte("from the panel"))
	w.Close()
	if b, _ := os.ReadFile(filepath.Join(dir, "up.txt")); string(b) != "from the panel" {
		t.Errorf("on the node: %q", b)
	}
	if _, err := c.Open("/plugins/floodgate/key.pem"); err == nil {
		t.Error("the agent served the Floodgate key")
	}
	c.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("session end: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("session did not end")
	}
}
