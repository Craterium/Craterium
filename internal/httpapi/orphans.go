package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/agentlink"
	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/nodes"
)

// Orphaned backup archives (admins, Settings, Backups): archives on a node
// that no backup record names. See backup.Orphans.

func (s *Server) orphanRoutes(r chi.Router) {
	r.Get("/settings/backups/orphans", s.listOrphans)
	r.Put("/settings/backups/orphans", s.putOrphanSettings)
	r.Post("/settings/backups/orphans/delete", s.deleteOrphans)
}

type orphanNode struct {
	NodeID   string          `json:"node_id"`
	NodeName string          `json:"node_name"`
	Files    []backup.Orphan `json:"files"`
	// Error: why this node was not checked (offline, an older agent).
	Error string `json:"error,omitempty"`
}

// GET /settings/backups/orphans
func (s *Server) listOrphans(w http.ResponseWriter, r *http.Request) {
	if s.bk == nil {
		problem(w, http.StatusConflict, "Backups are not available on this panel.")
		return
	}
	list, err := s.store.Nodes(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	out := []orphanNode{}
	for _, n := range list {
		on := orphanNode{NodeID: n.ID, NodeName: n.Name, Files: []backup.Orphan{}}
		files, err := s.bk.Orphans(ctx, n.ID)
		switch {
		case err == nil:
			on.Files = files
		case errors.Is(err, agentlink.ErrAgentTooOld):
			on.Error = "The agent on this node is too old to list its backups folder. Update it in Settings, Updates."
		case errors.Is(err, nodes.ErrOffline), errors.Is(err, backup.ErrNoNode):
			on.Error = "The node is offline, so its backups folder was not checked."
		default:
			on.Error = capitalize(err.Error()) + "."
		}
		out = append(out, on)
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": out, "grace_days": s.bk.OrphanDays(r.Context())})
}

// PUT /settings/backups/orphans {grace_days}: 0 = never delete automatically.
func (s *Server) putOrphanSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		GraceDays int `json:"grace_days"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.GraceDays < 0 || in.GraceDays > 3650 {
		problem(w, http.StatusUnprocessableEntity, "The grace period is 0 (never) to 3650 days.")
		return
	}
	if err := s.store.SetSettings(r.Context(), map[string]string{backup.SettingOrphanDays: strconv.Itoa(in.GraceDays)}); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "settings.backup_orphans", "", strconv.Itoa(in.GraceDays))
	writeJSON(w, http.StatusOK, map[string]any{"grace_days": in.GraceDays})
}

// POST /settings/backups/orphans/delete {files: [{node_id, server, file}]}
func (s *Server) deleteOrphans(w http.ResponseWriter, r *http.Request) {
	if s.bk == nil {
		problem(w, http.StatusConflict, "Backups are not available on this panel.")
		return
	}
	var in struct {
		Files []struct {
			NodeID string `json:"node_id"`
			Server string `json:"server"`
			File   string `json:"file"`
		} `json:"files"`
	}
	if !decode(w, r, &in) {
		return
	}
	if len(in.Files) == 0 || len(in.Files) > 1000 {
		problem(w, http.StatusUnprocessableEntity, "Pick 1 to 1000 archives.")
		return
	}
	deleted, failed := 0, []string{}
	for _, f := range in.Files {
		if err := s.bk.DeleteOrphan(r.Context(), f.NodeID, f.Server, f.File); err != nil {
			failed = append(failed, f.File+": "+err.Error())
			continue
		}
		deleted++
		s.store.Audit(r.Context(), userFrom(r).ID, "backup.orphan_deleted", f.Server, f.NodeID+": "+f.File)
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted, "failed": failed})
}
