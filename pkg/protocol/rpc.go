package protocol

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// TypeReply answers a call: the Envelope ID is the call's ID, Data is a Reply.
const TypeReply = "reply"

// Reply is the answer to a call.
type Reply struct {
	Result json.RawMessage `json:"result,omitempty"`
	// Error is a message for people; Code is for programs ("not_found", "busy", ...).
	Error string `json:"error,omitempty"`
	Code  string `json:"code,omitempty"`
}

// RemoteError is a call that the other side answered with an error.
type RemoteError struct{ Code, Message string }

func (e *RemoteError) Error() string { return e.Message }

// ErrClosed is returned by calls on a peer whose connection ended.
var ErrClosed = errors.New("the node's agent is not connected")

// Handler answers a call. The returned value becomes Reply.Result; an error
// becomes Reply.Error (with Code from a *RemoteError, if it is one).
type Handler func(ctx context.Context, data json.RawMessage) (any, error)

// Peer is one side of an agent connection: it makes calls, answers calls and
// sends notifications over one WebSocket. Calls are answered concurrently;
// notifications are handled one after another in the order they arrive (console
// lines must stay in order), so their handler must not block.
type Peer struct {
	ws *websocket.Conn

	writeMu sync.Mutex

	mu       sync.Mutex
	pending  map[string]chan Reply
	handlers map[string]Handler
	notify   func(Envelope)
	closed   bool
}

// NewPeer wraps an established connection. Register handlers before Run.
func NewPeer(ws *websocket.Conn) *Peer {
	return &Peer{ws: ws, pending: map[string]chan Reply{}, handlers: map[string]Handler{}}
}

// Handle registers the handler for a call type.
func (p *Peer) Handle(typ string, h Handler) {
	p.mu.Lock()
	p.handlers[typ] = h
	p.mu.Unlock()
}

// OnNotify sets the function that gets every notification (an envelope without ID).
func (p *Peer) OnNotify(f func(Envelope)) {
	p.mu.Lock()
	p.notify = f
	p.mu.Unlock()
}

// Send writes one envelope.
func (p *Peer) Send(ctx context.Context, env Envelope) error {
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	return wsjson.Write(ctx, p.ws, env)
}

// Notify sends a notification: no ID, no reply.
func (p *Peer) Notify(ctx context.Context, typ string, data any) error {
	env, err := New(typ, "", data)
	if err != nil {
		return err
	}
	return p.Send(ctx, env)
}

// Call sends a call and waits for its reply, decoding the result into out
// (which may be nil).
func (p *Peer) Call(ctx context.Context, typ string, params, out any) error {
	var b [8]byte
	_, _ = rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	env, err := New(typ, id, params)
	if err != nil {
		return err
	}
	ch := make(chan Reply, 1)
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrClosed
	}
	p.pending[id] = ch
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.pending, id)
		p.mu.Unlock()
	}()
	if err := p.Send(ctx, env); err != nil {
		return fmt.Errorf("%s: %w", typ, err)
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return ErrClosed
		}
		if r.Error != "" {
			return &RemoteError{Code: r.Code, Message: r.Error}
		}
		if out != nil && len(r.Result) > 0 {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Run reads until the connection ends, then fails all pending calls. ctx is
// given to call handlers; cancel it to stop them.
func (p *Peer) Run(ctx context.Context) error {
	defer func() {
		p.mu.Lock()
		p.closed = true
		for id, ch := range p.pending {
			close(ch)
			delete(p.pending, id)
		}
		p.mu.Unlock()
	}()
	for {
		var env Envelope
		if err := wsjson.Read(ctx, p.ws, &env); err != nil {
			return err
		}
		switch {
		case env.Type == TypeReply:
			var r Reply
			if err := json.Unmarshal(env.Data, &r); err != nil {
				r = Reply{Error: "bad reply: " + err.Error()}
			}
			p.mu.Lock()
			ch := p.pending[env.ID]
			p.mu.Unlock()
			if ch != nil {
				ch <- r
			}
		case env.ID != "":
			p.mu.Lock()
			h := p.handlers[env.Type]
			p.mu.Unlock()
			go p.answer(ctx, env, h)
		default:
			p.mu.Lock()
			f := p.notify
			p.mu.Unlock()
			if f != nil {
				f(env)
			}
		}
	}
}

func (p *Peer) answer(ctx context.Context, env Envelope, h Handler) {
	var r Reply
	if h == nil {
		r = Reply{Error: "unknown call " + env.Type + " (update the agent or the panel)", Code: "unknown_call"}
	} else if res, err := h(ctx, env.Data); err != nil {
		r.Error = err.Error()
		var re *RemoteError
		if errors.As(err, &re) {
			r.Code = re.Code
		}
	} else if res != nil {
		b, err := json.Marshal(res)
		if err != nil {
			r.Error = "encode result: " + err.Error()
		} else {
			r.Result = b
		}
	}
	out, _ := New(TypeReply, env.ID, r)
	_ = p.Send(ctx, out)
}
