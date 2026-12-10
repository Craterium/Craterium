package httpapi

import (
	"context"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Progress of long jobs, for the browser. Jobs that answer when they are done
// (a plugin install) report into a board here; the page polls
// GET /servers/{id}/progress while it waits. The same answer carries the
// server's runtime job (an image pull before a start) and the install step
// that runs, so the server header shows them on every tab. Backups, restores
// and uploaded backups report on their task instead (backup.Operation, in the
// backups list); Geyser on its status.

// jobBoard holds the running jobs per server.
type jobBoard struct {
	mu   sync.Mutex
	jobs map[string]map[string]*jobView // server id → key → job
}

type jobView struct {
	Key      string            `json:"key"`
	Progress progress.Progress `json:"progress"`
	at       time.Time
}

// track returns ctx with a reporter that shows on the server's board under
// key until done is called. Keys name what the page waits for
// ("addon:<version id>").
func (b *jobBoard) track(ctx context.Context, serverID, key string) (context.Context, func()) {
	b.mu.Lock()
	if b.jobs == nil {
		b.jobs = map[string]map[string]*jobView{}
	}
	if b.jobs[serverID] == nil {
		b.jobs[serverID] = map[string]*jobView{}
	}
	j := &jobView{Key: key, at: time.Now()}
	b.jobs[serverID][key] = j
	b.mu.Unlock()
	ctx = progress.With(ctx, func(p progress.Progress) {
		b.mu.Lock()
		j.Progress, j.at = p, time.Now()
		b.mu.Unlock()
	})
	return ctx, func() {
		b.mu.Lock()
		if b.jobs[serverID][key] == j {
			delete(b.jobs[serverID], key)
			if len(b.jobs[serverID]) == 0 {
				delete(b.jobs, serverID)
			}
		}
		b.mu.Unlock()
	}
}

// list returns the server's jobs, oldest key first.
func (b *jobBoard) list(serverID string) []jobView {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]jobView, 0, len(b.jobs[serverID]))
	for _, j := range b.jobs[serverID] {
		out = append(out, *j)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Key < out[k].Key })
	return out
}

type progressView struct {
	Jobs []jobView `json:"jobs"`
	// Task is the runtime's job outside the install (an image pull before a
	// start); null when none runs or the node's agent does not report it.
	Task *progress.Progress `json:"task"`
	// Step is the install step that runs, while the server installs.
	Step *serverrt.InstallStep `json:"step"`
}

// getProgress answers GET /servers/{id}/progress (everyone who sees the server).
func (s *Server) getProgress(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	out := progressView{Jobs: s.jobs.list(v.ID)}
	if rt := s.nodes.For(v.NodeID); rt != nil {
		snap, _, cancel := rt.Subscribe(v.ID)
		cancel()
		out.Task = snap.Progress
		if snap.State == serverrt.StateInstalling {
			for k := range snap.Install {
				if snap.Install[k].Status == "active" {
					st := snap.Install[k]
					out.Step = &st
					break
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}
