package httpapi

import (
	"net/http"

	"github.com/Craterium/Craterium/internal/tickwatch"
)

// SetTicks sets the live tick stats service (nil: the endpoint reports none).
func (s *Server) SetTicks(t *tickwatch.Watch) { s.ticks = t }

// GET /servers/{id}/tick (everyone who sees the server): TPS and milliseconds
// per tick of a running server, and its recent "Can't keep up!" warnings.
// The panel asks the server with a console command (kept out of the console)
// at most every few seconds, however many pages poll.
func (s *Server) getTick(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if s.ticks == nil {
		writeJSON(w, http.StatusOK, tickwatch.Result{Lag: []tickwatch.Lag{}})
		return
	}
	writeJSON(w, http.StatusOK, s.ticks.Get(r.Context(), v))
}
