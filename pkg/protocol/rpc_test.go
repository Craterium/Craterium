package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// pair connects two peers over a real WebSocket.
func pair(t *testing.T) (client, server *Peer) {
	t.Helper()
	got := make(chan *websocket.Conn, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		got <- ws
		<-r.Context().Done()
	}))
	t.Cleanup(ts.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cws.CloseNow() })
	sws := <-got
	return NewPeer(cws), NewPeer(sws)
}

func TestPeerCallsAndNotifications(t *testing.T) {
	a, b := pair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	b.Handle("add", func(_ context.Context, data json.RawMessage) (any, error) {
		var in [2]int
		if err := json.Unmarshal(data, &in); err != nil {
			return nil, err
		}
		return in[0] + in[1], nil
	})
	b.Handle("fail", func(context.Context, json.RawMessage) (any, error) {
		return nil, &RemoteError{Code: "busy", Message: "try later"}
	})
	notes := make(chan string, 10)
	b.OnNotify(func(e Envelope) { notes <- e.Type })
	go a.Run(ctx)
	go b.Run(ctx)

	var sum int
	if err := a.Call(ctx, "add", [2]int{2, 3}, &sum); err != nil || sum != 5 {
		t.Fatalf("add: %d %v", sum, err)
	}
	var re *RemoteError
	if err := a.Call(ctx, "fail", nil, nil); !errors.As(err, &re) || re.Code != "busy" || re.Message != "try later" {
		t.Fatalf("fail: %v", err)
	}
	if err := a.Call(ctx, "nope", nil, nil); !errors.As(err, &re) || re.Code != "unknown_call" {
		t.Fatalf("unknown call: %v", err)
	}
	// notifications arrive in order
	for _, n := range []string{"n1", "n2", "n3"} {
		if err := a.Notify(ctx, n, map[string]int{"x": 1}); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"n1", "n2", "n3"} {
		if got := <-notes; got != want {
			t.Fatalf("notification %q, want %q", got, want)
		}
	}
}

// Pending calls fail when the connection ends instead of hanging.
func TestPeerCallFailsOnClose(t *testing.T) {
	a, b := pair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	block := make(chan struct{})
	b.Handle("slow", func(context.Context, json.RawMessage) (any, error) { <-block; return nil, nil })
	defer close(block)
	go b.Run(ctx)
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	errc := make(chan error, 1)
	go func() { errc <- a.Call(ctx, "slow", nil, nil) }()
	time.Sleep(100 * time.Millisecond)
	b.ws.Close(websocket.StatusGoingAway, "bye")
	select {
	case err := <-errc:
		if !errors.Is(err, ErrClosed) {
			t.Fatalf("got %v, want ErrClosed", err)
		}
	case <-ctx.Done():
		t.Fatal("call hung after the connection closed")
	}
	if err := a.Call(ctx, "slow", nil, nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("call after close: %v", err)
	}
}
