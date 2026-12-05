package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// The console without a WebSocket, for API tokens and MCP: the recent lines
// (what the console shows on connect) and one command at a time. The rights
// are the console's: reading needs view, a command needs console.

const (
	maxCommandLen  = 1024 // as the console WebSocket
	defaultLogTail = 100
	maxLogTail     = 2000 // serverrt keeps 2000 lines
	maxCommandWait = 5 * time.Second
)

// runCommand sends a console command and audits it (the console WebSocket
// and POST /servers/{id}/command).
func (s *Server) runCommand(ctx context.Context, u *store.User, rt nodes.Runtime, v *store.Server, line string) error {
	if err := rt.Command(v.ID, line); err != nil {
		return err
	}
	s.store.Audit(context.WithoutCancel(ctx), u.ID, "server.command", v.ID, auditCommand(line))
	return nil
}

// GET /servers/{id}/logs?lines=N: the last N console lines (default 100).
func (s *Server) recentLogs(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if !s.can(r, v, store.RightView) {
		s.deny(w, r, v, store.RightView)
		return
	}
	rt := s.runtimeFor(w, v)
	if rt == nil {
		return
	}
	n := defaultLogTail
	if q := r.URL.Query().Get("lines"); q != "" {
		var err error
		if n, err = strconv.Atoi(q); err != nil || n < 1 {
			problem(w, http.StatusUnprocessableEntity, "lines must be a positive number.")
			return
		}
		n = min(n, maxLogTail)
	}
	snap, _, cancel := rt.Subscribe(v.ID)
	cancel()
	lines := snap.History
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	if lines == nil {
		lines = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"state": snap.State, "lines": lines})
}

// POST /servers/{id}/command {"command", "wait_ms"}: sends a console command
// (console right). With wait_ms (up to 5000) the answer has the console lines
// printed in that time, usually the server's reply.
func (s *Server) postCommand(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	rt := s.runtimeFor(w, v)
	if rt == nil {
		return
	}
	var in struct {
		Command string `json:"command"`
		WaitMS  int    `json:"wait_ms"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Command = strings.TrimSpace(in.Command)
	if in.Command == "" || len(in.Command) > maxCommandLen || strings.ContainsAny(in.Command, "\r\n") {
		problem(w, http.StatusUnprocessableEntity, "Send one command of up to 1024 characters.")
		return
	}
	wait := min(max(time.Duration(in.WaitMS)*time.Millisecond, 0), maxCommandWait)
	_, events, cancel := rt.Subscribe(v.ID)
	defer cancel()
	if err := s.runCommand(r.Context(), userFrom(r), rt, v, in.Command); err != nil {
		if errors.Is(err, serverrt.ErrNotRunning) {
			problem(w, http.StatusConflict, "The server is not running.")
			return
		}
		problem(w, http.StatusConflict, capitalize(err.Error())+".")
		return
	}
	output := []string{}
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
	collect:
		for {
			select {
			case <-r.Context().Done():
				break collect
			case <-timer.C:
				break collect
			case ev, ok := <-events:
				if !ok {
					break collect
				}
				if ev.Type == "line" {
					output = append(output, ev.Line)
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sent": true, "output": output})
}
