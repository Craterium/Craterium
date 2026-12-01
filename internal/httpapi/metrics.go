package httpapi

import (
	"net/http"
	"time"

	"github.com/Craterium/Craterium/internal/store"
)

// LiveMetrics gives the newest sample of a running server (see
// internal/servermetrics).
type LiveMetrics interface {
	Latest(serverID string) (store.ServerSample, bool)
}

// SetServerMetrics wires the collector of per-server metrics.
func (s *Server) SetServerMetrics(m LiveMetrics) { s.liveMetrics.Store(&m) }

// PlayerCount is the number of players the built-in proxy routes to a server
// right now, -1 when the proxy is off.
func (s *Server) PlayerCount(serverID string) int {
	if s.players == nil {
		return -1
	}
	return s.players(serverID)
}

// serverMetricRanges picks the resolution for each range: raw 10 s samples
// as long as they are kept (24 h), then the 1 min and 1 h rollups, merged
// into steps that give the charts a few hundred points.
var serverMetricRanges = map[string]struct {
	d    time.Duration
	res  string
	step int64
}{
	"1h":  {time.Hour, store.ResRaw, 10},
	"24h": {24 * time.Hour, store.ResRaw, 120},
	"7d":  {7 * 24 * time.Hour, store.Res1m, 900},
	"30d": {30 * 24 * time.Hour, store.Res1h, 3600},
	"1y":  {365 * 24 * time.Hour, store.Res1h, 12 * 3600},
}

// serverMetrics: GET /servers/{id}/metrics?range=1h|24h|7d|30d|1y|now.
// "now" returns only the latest sample (the console's live strip).
func (s *Server) serverMetrics(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	var latest *store.ServerSample
	if lm := s.liveMetrics.Load(); lm != nil {
		if l, ok := (*lm).Latest(v.ID); ok {
			latest = &l
		}
	}
	name := r.URL.Query().Get("range")
	if name == "now" {
		writeJSON(w, http.StatusOK, map[string]any{"range": name, "latest": latest})
		return
	}
	rg, ok := serverMetricRanges[name]
	if !ok {
		name, rg = "1h", serverMetricRanges["1h"]
	}
	points, err := s.store.ServerMetrics(r.Context(), v.ID, rg.res, time.Now().Add(-rg.d), rg.step)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"range": name, "resolution": rg.res, "step": rg.step, "points": points, "latest": latest,
	})
}
