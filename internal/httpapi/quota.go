package httpapi

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/quota"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
)

// Disk quotas (internal/quota): the panel refuses its own writes beyond a
// server's quota and starts of a server over it. Usage is measured in the
// background; see the package comment for what is soft and what is not.

// maxDiskQuotaMB bounds a quota (64 TB): larger numbers are typos.
const maxDiskQuotaMB = 64 << 20

// maxDiskStopMinutes bounds the grace before a server over its quota is
// stopped (one week).
const maxDiskStopMinutes = 7 * 24 * 60

// SetQuota wires the quota service (nil: quotas are not enforced).
func (s *Server) SetQuota(q *quota.Service) { s.quota = q }

// Quota is the quota service, or nil.
func (s *Server) Quota() *quota.Service { return s.quota }

// quotaProblem answers a *quota.Error (507) and reports whether err was one.
func quotaProblem(w http.ResponseWriter, err error) bool {
	var qe *quota.Error
	if errors.As(err, &qe) {
		problem(w, http.StatusInsufficientStorage, qe.Error()+".")
		return true
	}
	return false
}

// existingSize is the size of the regular file at p, 0 when there is none
// (a write replaces it, so only the difference counts against the quota).
func existingSize(ctx context.Context, rt nodes.Runtime, id, p string) int64 {
	var st fileops.StatResult
	if err := rt.FileOp(ctx, id, fileops.OpStat, fileops.StatParams{Paths: []string{p}}, &st); err != nil || st.Zip {
		return 0
	}
	return st.Size
}

// reserveWrite takes the growth of writing size bytes to p from v's quota.
func (s *Server) reserveWrite(w http.ResponseWriter, r *http.Request, rt nodes.Runtime, v *store.Server, p string, size int64) (*quota.Reservation, bool) {
	if s.quota == nil || v.DiskQuotaBytes() == 0 {
		return nil, true
	}
	grow := size - existingSize(r.Context(), rt, v.ID, p)
	res, err := s.quota.Reserve(r.Context(), v, max(grow, 0))
	if err != nil {
		quotaProblem(w, err)
		return nil, false
	}
	return res, true
}

type diskView struct {
	quota.Status
	// StopMinutes: see store.Server.DiskStopMinutes.
	StopMinutes int `json:"stop_minutes"`
	// FS is the local node's file system (admins only), for the note on hard
	// limits; nil on remote nodes.
	FS *quota.FSInfo `json:"fs,omitempty"`
}

func (s *Server) diskView(r *http.Request, v *store.Server, st quota.Status) diskView {
	out := diskView{Status: st, StopMinutes: v.DiskStopMinutes}
	if u := userFrom(r); u != nil && u.Role == store.RoleAdmin && s.rt != nil && s.nodes.IsLocal(v.NodeID) {
		fs := quota.DetectFS(filepath.Dir(s.rt.Dir(v.ID)))
		out.FS = &fs
	}
	return out
}

// GET /servers/{id}/disk
func (s *Server) getDisk(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	writeJSON(w, http.StatusOK, s.diskView(r, v, s.quota.Status(v)))
}

// POST /servers/{id}/disk/refresh measures the folder now.
func (s *Server) refreshDisk(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if s.quota == nil {
		writeJSON(w, http.StatusOK, s.diskView(r, v, s.quota.Status(v)))
		return
	}
	writeJSON(w, http.StatusOK, s.diskView(r, v, s.quota.Refresh(r.Context(), v)))
}
