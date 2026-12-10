package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Craterium/Craterium/internal/chat"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// The chat tab: in-game chat read out of the console on the panel
// (internal/chat), so it works for remote nodes too, and messages sent to the
// players with tellraw. Reading needs view, like the console; sending needs
// the chat right. Proxies have no game chat.

// socketCheck returns the check an open socket runs before every action and
// every 30 s: the session it was opened with is still valid (logout, a
// password change, a deleted user end it; security review M2) and the user
// still has right exactly when had says so (a changed role or grant closes
// the socket, and the page reconnects with the new rights). nil: there is no
// session (answered with 401).
func (s *Server) socketCheck(w http.ResponseWriter, r *http.Request, v *store.Server, right string, had bool) func() bool {
	u := userFrom(r)
	if shareFromCtx(r.Context()) != nil && u != nil {
		// another panel: the share is checked again each time (and revoking
		// it ends the request at once, share_owner.go)
		return func() bool { return s.userCan(context.WithoutCancel(r.Context()), u, v, right) == had }
	}
	ss, _ := r.Context().Value(ctxSession).(*store.Session)
	if ss == nil || u == nil {
		problem(w, http.StatusUnauthorized, "Sign in first.")
		return nil
	}
	return func() bool {
		ctx := context.WithoutCancel(r.Context())
		cur, err := s.store.SessionByHash(ctx, ss.TokenHash)
		if err != nil || cur.MFAPending || cur.UserID != u.ID {
			return false
		}
		now, err := s.store.UserByID(ctx, u.ID)
		if err != nil {
			return false
		}
		return s.userCan(ctx, now, v, right) == had
	}
}

// acceptSocket upgrades to a WebSocket for the panel's own origins; nil on
// failure (already answered).
func (s *Server) acceptSocket(w http.ResponseWriter, r *http.Request) *websocket.Conn {
	var patterns []string
	for _, o := range append(s.allowedOrigins(r), requestOrigin(r)) {
		if pu, err := url.Parse(o); err == nil {
			patterns = append(patterns, pu.Host)
		}
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: patterns})
	if err != nil {
		return nil
	}
	return ws
}

// chatSocket streams the server's chat: first {type: history, messages},
// parsed from the console history, then {type: message, message} for each new
// chat line and {type: state} when the server starts or stops. It reads
// nothing from the client; messages are sent with POST (sendChat).
func (s *Server) chatSocket(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if v.Kind == "proxy" {
		problem(w, http.StatusConflict, "A proxy has no game chat.")
		return
	}
	rt := s.runtimeFor(w, v)
	if rt == nil {
		return
	}
	canSend := s.can(r, v, store.RightChat)
	allowed := s.socketCheck(w, r, v, store.RightChat, canSend)
	if allowed == nil {
		return
	}
	ws := s.acceptSocket(w, r)
	if ws == nil {
		return
	}
	defer ws.CloseNow()
	// nothing is read: CloseRead answers pings and notices the client leaving
	ctx := ws.CloseRead(r.Context())

	snap, events, cancel := rt.Subscribe(v.ID)
	defer cancel()
	p := chat.NewParser()
	if err := wsjson.Write(ctx, ws, map[string]any{
		"type": "history", "messages": p.All(snap.History), "state": snap.State,
		"can_send": canSend, "can_command": rt.CanCommand(v.ID), "max_length": chat.MaxText,
	}); err != nil {
		return
	}

	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-events:
			var out any
			switch ev.Type {
			case "line":
				if m, ok := p.Parse(ev.Line); ok {
					out = map[string]any{"type": "message", "message": m}
				}
			case "state":
				out = map[string]any{"type": "state", "state": ev.State, "can_command": rt.CanCommand(v.ID)}
			}
			if out != nil {
				if err := wsjson.Write(ctx, ws, out); err != nil {
					return
				}
			}
		case <-ping.C:
			if !allowed() {
				ws.Close(websocket.StatusPolicyViolation, "signed out or rights changed")
				return
			}
			if err := ws.Ping(ctx); err != nil {
				return
			}
		}
	}
}

// sendChat sends a message from the panel to every player:
// "[Panel] <user> text" through tellraw (chat.Tellraw), at most one a second
// per user with a burst of five. Each message is audited (server.chat), like
// console commands.
func (s *Server) sendChat(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if v.Kind == "proxy" {
		problem(w, http.StatusConflict, "A proxy has no game chat.")
		return
	}
	var in struct {
		Text string `json:"text"`
	}
	if !decodeLimit(w, r, &in, 4096) {
		return
	}
	text, err := chat.CleanText(in.Text)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, upperFirst(err.Error())+".")
		return
	}
	u := userFrom(r)
	limitKey := u.ID
	if p := shareFromCtx(r.Context()); p != nil {
		limitKey = "share:" + p.id
	}
	if !s.chatLimit.Allow(limitKey) {
		problem(w, http.StatusTooManyRequests, "Slow down: at most one message a second.")
		return
	}
	rt := s.runtimeFor(w, v)
	if rt == nil {
		return
	}
	sender := chat.SenderName(u.DisplayName, u.Username)
	cmd, err := chat.Tellraw(sender, text)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, upperFirst(err.Error())+".")
		return
	}
	if err := rt.CommandEcho(v.ID, cmd, chat.EchoLine(sender, text, time.Now())); err != nil {
		if errors.Is(err, serverrt.ErrNotRunning) {
			problem(w, http.StatusConflict, "The server is not running.")
			return
		}
		problem(w, http.StatusConflict, upperFirst(err.Error())+".")
		return
	}
	s.store.Audit(context.WithoutCancel(r.Context()), u.ID, "server.chat", v.ID, text)
	w.WriteHeader(http.StatusNoContent)
}

func upperFirst(s string) string {
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		return s
	}
	return string(s[0]-'a'+'A') + s[1:]
}
