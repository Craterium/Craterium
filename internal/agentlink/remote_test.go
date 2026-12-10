package agentlink

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// fakeAgent speaks the agent side of the protocol with canned answers.
type fakeAgent struct {
	t      *testing.T
	url    string
	token  string
	peer   *protocol.Peer
	ws     *websocket.Conn
	starts chan string
	extra  func(p *protocol.Peer) // more handlers, set before connect
	// features announced in the hello
	features []string
}

func (f *fakeAgent) connect(ctx context.Context) {
	f.t.Helper()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.url, "http")+protocol.ConnectPath, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + f.token}}, Subprotocols: []string{protocol.SubProtocol},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.ws = ws
	env, _ := protocol.New(protocol.TypeHello, "", protocol.AgentHello{Protocol: protocol.Version, AgentVersion: "test", Hostname: "node-a", Features: f.features})
	if err := wsjson.Write(ctx, ws, env); err != nil {
		f.t.Fatal(err)
	}
	var welcome protocol.Envelope
	if err := wsjson.Read(ctx, ws, &welcome); err != nil || welcome.Type != protocol.TypeWelcome {
		f.t.Fatalf("welcome: %v %v", welcome.Type, err)
	}
	p := protocol.NewPeer(ws)
	p.Handle(nodeapi.CallRestore, func(_ context.Context, data json.RawMessage) (any, error) {
		var in nodeapi.Restore
		json.Unmarshal(data, &in)
		out := map[string]nodeapi.Restored{}
		for _, s := range in.Servers {
			out[s.ID] = nodeapi.Restored{Snapshot: serverrt.Snapshot{History: []string{"old line"}, State: serverrt.StateRunning}, StartedAt: 1700000000, CanCommand: true}
		}
		return out, nil
	})
	p.Handle(nodeapi.CallStart, func(ctx context.Context, data json.RawMessage) (any, error) {
		var in nodeapi.ServerParams
		json.Unmarshal(data, &in)
		f.starts <- in.Server.ID
		if in.Server.ID == "busy" {
			return nil, &protocol.RemoteError{Code: nodeapi.CodeBusy, Message: "busy"}
		}
		go p.Notify(context.Background(), nodeapi.NotifyEvent, nodeapi.Event{ID: in.Server.ID, Event: serverrt.Event{Type: "state", State: serverrt.StateStarting}})
		return nil, nil
	})
	p.Handle(nodeapi.CallStream, func(ctx context.Context, data json.RawMessage) (any, error) {
		var in nodeapi.StreamOpen
		json.Unmarshal(data, &in)
		sws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.url, "http")+nodeapi.StreamPath+"?token="+in.Token, &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer " + f.token}}, Subprotocols: []string{protocol.SubProtocol},
		})
		if err != nil {
			return nil, err
		}
		c := websocket.NetConn(context.Background(), sws, websocket.MessageBinary)
		go func() { io.Copy(c, c); c.Close() }() // echo "server"
		return nil, nil
	})
	if f.extra != nil {
		f.extra(p)
	}
	f.peer = p
	go p.Run(context.Background())
}

func TestRemoteNode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	hub := New(st, log, "test")
	mux := http.NewServeMux()
	mux.Handle(protocol.ConnectPath, hub)
	mux.HandleFunc(nodeapi.StreamPath, hub.ServeStream)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	token, hash := auth.NewToken("crtn_")
	node, err := st.CreateNode(ctx, "node-a", hash)
	if err != nil {
		t.Fatal(err)
	}
	v := &store.Server{NodeID: node.ID, Name: "S", Runtime: "native", Software: "paper", Kind: "server", MCVersion: "1.21.11", Build: "1", MemoryMB: 1024, Port: 30001, InstallState: store.InstallInstalled}
	if err := st.CreateServer(ctx, v, ""); err != nil {
		t.Fatal(err)
	}
	r := hub.Remote(node.ID)
	if s, _ := r.Status(v.ID); s != serverrt.StateUnknown {
		t.Fatalf("before connect: %s", s)
	}
	if err := r.Start(v.Spec()); err == nil {
		t.Fatal("start on an offline node worked")
	}

	agent := &fakeAgent{t: t, url: ts.URL, token: token, starts: make(chan string, 4)}
	agent.connect(ctx)
	waitFor(t, func() bool { s, _ := r.Status(v.ID); return s == serverrt.StateRunning })
	snap, events, unsub := r.Subscribe(v.ID)
	defer unsub()
	if len(snap.History) != 1 || snap.History[0] != "old line" || !r.CanCommand(v.ID) {
		t.Fatalf("restored snapshot: %+v", snap)
	}
	if _, at := r.Status(v.ID); at.Unix() != 1700000000 {
		t.Errorf("started at %v", at)
	}

	// a call goes to the agent; the agent's event comes back to subscribers
	if err := r.Start(v.Spec()); err != nil {
		t.Fatal(err)
	}
	if id := <-agent.starts; id != v.ID {
		t.Fatalf("agent got start for %s", id)
	}
	select {
	case ev := <-events:
		if ev.Type != "state" || ev.State != serverrt.StateStarting {
			t.Fatalf("event %+v", ev)
		}
	case <-ctx.Done():
		t.Fatal("no event")
	}
	// error codes map back to the runtime's errors
	busy := &serverrt.Server{ID: "busy"}
	if err := r.Start(busy); err != serverrt.ErrBusy {
		t.Fatalf("busy: %v", err)
	}
	<-agent.starts

	// install results are written for servers of this node only
	other, _ := st.CreateNode(ctx, "node-b", []byte("x"))
	w := &store.Server{NodeID: other.ID, Name: "W", Runtime: "native", Software: "paper", Kind: "server", MCVersion: "1.21.11", Build: "1", MemoryMB: 1024, Port: 30002, InstallState: store.InstallInstalled}
	st.CreateServer(ctx, w, "")
	agent.peer.Notify(ctx, nodeapi.NotifyInstallResult, nodeapi.InstallResult{ID: v.ID, State: "failed", Error: "boom"})
	agent.peer.Notify(ctx, nodeapi.NotifyInstallResult, nodeapi.InstallResult{ID: w.ID, State: "failed", Error: "not yours"})
	waitFor(t, func() bool {
		x, _ := st.Server(ctx, v.ID)
		return x.InstallState == "failed" && x.InstallError == "boom"
	})
	if x, _ := st.Server(ctx, w.ID); x.InstallState != store.InstallInstalled {
		t.Errorf("an agent changed another node's server: %+v", x)
	}

	// a game stream: bytes go through the agent's stream and back
	c, err := r.DialGame(ctx, v.Spec())
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte("hello"))
	buf := make([]byte, 5)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("stream echo: %q %v", buf, err)
	}
	c.Close()

	// a stream token is single-use and bound to the node
	res, _ := http.Get(ts.URL + nodeapi.StreamPath + "?token=nope")
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("stream without agent token: %d", res.StatusCode)
	}

	// the agent goes away: state is unknown again, calls fail
	agent.ws.Close(websocket.StatusGoingAway, "bye")
	waitFor(t, func() bool { s, _ := r.Status(v.ID); return s == serverrt.StateUnknown })
	if err := r.Command(v.ID, "say hi"); err == nil {
		t.Fatal("command on an offline node worked")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for range 200 {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}
