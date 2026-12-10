package httpapi

import (
	"net/http"

	"github.com/Craterium/Craterium/internal/crashwatch"
)

// SetCrashWatch sets the restart-after-a-crash service (nil: crashed servers
// stay down and GET /servers/{id}/crash finds nothing).
func (s *Server) SetCrashWatch(w *crashwatch.Watch) { s.crash = w }

// crashView is GET /servers/{id}/crash.
type crashView struct {
	// Analysis of the latest crash, or nil.
	Analysis *crashwatch.Analysis `json:"analysis"`
	// Restart is the pending or abandoned automatic restart, or nil.
	Restart *crashwatch.Status `json:"restart"`
}

// GET /servers/{id}/crash (everyone who sees the server): why the server
// crashed last. The analysis holds only what the console shows anyway
// (Minecraft prints its crash report to the log): the cause, the culprit,
// the exception line and the line that matched; opening the report itself
// needs files.read. Without an analysis since the panel started, a crashed
// server's newest crash report is read now (at most every 30 s).
func (s *Server) getCrash(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	writeJSON(w, http.StatusOK, crashView{Analysis: s.crash.Latest(r.Context(), v), Restart: s.crash.Status(v.ID)})
}
