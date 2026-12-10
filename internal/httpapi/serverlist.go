package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

const maxCategoryLen = 40

// cleanCategory trims a category name and checks it: up to 40 characters,
// no control or format characters. "" means no category.
func cleanCategory(c string) (string, string) {
	c = strings.Join(strings.Fields(c), " ")
	if utf8.RuneCountInString(c) > maxCategoryLen {
		return "", fmt.Sprintf("A category has at most %d characters.", maxCategoryLen)
	}
	for _, r := range c {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return "", "A category cannot contain control characters."
		}
	}
	return c, ""
}

// Bulk actions: one request for several servers. Each server is checked and
// run on its own, exactly as its own endpoint would (rights, quota, runtime),
// so a bulk request never does more than the user could do one by one.

const (
	maxBulkServers = 200
	bulkParallel   = 8
)

type bulkResult struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (s *Server) bulkServers(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs      []string `json:"ids"`
		Action   string   `json:"action"` // start, stop, restart, command, category
		Command  string   `json:"command"`
		Category string   `json:"category"`
		// WarnSeconds: restart and stop warn players first (countdown.go)
		WarnSeconds int `json:"warn_seconds"`
	}
	if !decode(w, r, &in) {
		return
	}
	if msg := checkWarn(in.Action, in.WarnSeconds); msg != "" {
		problem(w, http.StatusUnprocessableEntity, msg)
		return
	}
	if len(in.IDs) == 0 || len(in.IDs) > maxBulkServers {
		problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("Pick between 1 and %d servers.", maxBulkServers))
		return
	}
	var right string
	switch in.Action {
	case "start", "stop", "restart":
		right = store.RightPower
	case "command":
		right = store.RightConsole
		in.Command = strings.TrimSpace(in.Command)
		if in.Command == "" || len(in.Command) > maxCommandLen || strings.ContainsAny(in.Command, "\r\n") {
			problem(w, http.StatusUnprocessableEntity, "Send one command of up to 1024 characters.")
			return
		}
	case "category":
		right = store.RightSettings
		c, msg := cleanCategory(in.Category)
		if msg != "" {
			problem(w, http.StatusUnprocessableEntity, msg)
			return
		}
		in.Category = c
	default:
		problem(w, http.StatusUnprocessableEntity, "Action must be start, stop, restart, command or category.")
		return
	}

	u := userFrom(r)
	t := tokenFrom(r)
	results := make([]bulkResult, len(in.IDs))
	seen := map[string]bool{}
	var wg sync.WaitGroup
	sem := make(chan struct{}, bulkParallel)
	for i, id := range in.IDs {
		results[i] = bulkResult{ID: id}
		if seen[id] {
			results[i].Error = "Listed twice."
			continue
		}
		seen[id] = true
		if _, shared := s.remote(r.Context(), id); shared {
			results[i].Error = "Servers shared by another panel are left out of bulk actions. Open the server to do this."
			continue
		}
		v, err := s.store.Server(r.Context(), id)
		// a server the user cannot see reads as missing, like the single endpoints
		if errors.Is(err, store.ErrNotFound) || err == nil && (t != nil && !t.AllowsServer(v.ID) || !s.can(r, v, store.RightView)) {
			results[i].Error = "Server not found."
			continue
		}
		if err != nil {
			results[i].Error = "Could not load the server."
			continue
		}
		results[i].Name = v.Name
		if !s.can(r, v, right) {
			results[i].Error = "You do not have the right for this on this server."
			continue
		}
		wg.Add(1)
		go func(res *bulkResult, v *store.Server) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			// the request may end before every node answered; the work goes on
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
			defer cancel()
			if msg := s.bulkOne(ctx, u, v, in.Action, in.Command, in.Category, in.WarnSeconds); msg != "" {
				res.Error = msg
				return
			}
			res.OK = true
		}(&results[i], v)
	}
	wg.Wait()
	if in.Action == "category" {
		s.proxyChanged()
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// bulkOne runs one action on one server and returns "" or a message for the user.
func (s *Server) bulkOne(ctx context.Context, u *store.User, v *store.Server, action, command, category string, warn int) string {
	if action == "category" {
		if v.Category == category {
			return ""
		}
		if err := s.store.SetCategory(ctx, v.ID, category); err != nil {
			return "Could not save the category."
		}
		s.store.Audit(ctx, u.ID, "server.updated", v.ID, "category")
		return ""
	}
	rt := s.nodes.For(v.NodeID)
	if rt == nil {
		return "The server's node is not connected."
	}
	var err error
	switch action {
	case "start", "restart":
		if err := s.quota.CheckStart(ctx, v); err != nil {
			return capitalize(err.Error()) + "."
		}
		if action == "restart" {
			out := s.powerWarn(context.WithoutCancel(ctx), u, rt, v, action, warn, "bulk")
			if out.status != 0 {
				return out.problem
			}
			if out.started || out.hurried {
				return ""
			}
		}
		if action == "start" {
			if st, _ := rt.Status(v.ID); st == serverrt.StateRunning || st == serverrt.StateStarting {
				return "" // already up: nothing to do
			}
			err = rt.Start(v.Spec())
		} else {
			err = rt.Restart(v.Spec())
		}
	case "stop":
		out := s.powerWarn(context.WithoutCancel(ctx), u, rt, v, action, warn, "bulk")
		if out.status != 0 {
			return out.problem
		}
		if out.started || out.hurried {
			return ""
		}
		if st, _ := rt.Status(v.ID); st != serverrt.StateRunning && st != serverrt.StateStarting {
			return "" // already down
		}
		err = rt.Stop(v.ID)
	case "command":
		err = s.runCommand(ctx, u, rt, v, command)
		if errors.Is(err, serverrt.ErrNotRunning) {
			return "The server is not running."
		}
	}
	if err != nil {
		return capitalize(err.Error()) + "."
	}
	if action != "command" { // runCommand audits commands itself
		s.store.Audit(ctx, u.ID, "server."+action, v.ID, "bulk")
	}
	return ""
}
