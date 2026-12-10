package httpapi

import (
	"net/http"
	"slices"
	"time"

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
// needs files.read. Users without the secrets right get the text masked like
// config files, and nothing quoted from a report that matches a secret-file
// pattern (docs/decisions.md, "Secrets in server files"). Without an analysis since the panel started, a crashed
// server's newest crash report is read now (at most every 30 s).
func (s *Server) getCrash(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	a := s.crash.Latest(r.Context(), v)
	if a != nil && !s.canSecrets(r, v) {
		a = redactCrash(a, a.File != "" && isSecretFile(a.File, s.secretPatterns(r.Context())))
	}
	writeJSON(w, http.StatusOK, crashView{Analysis: a, Restart: s.crash.Status(v.ID)})
}

// redactCrash returns a copy of a for a user without the secrets right:
// secret values in the quoted text masked, and with secretFile (the report
// matches a secret-file pattern) no quoted text and no file name at all.
func redactCrash(a *crashwatch.Analysis, secretFile bool) *crashwatch.Analysis {
	c := *a
	c.Matches = slices.Clone(a.Matches)
	mask := func(t string) string {
		if secretFile {
			return ""
		}
		m, _ := maskSecrets(t)
		return m
	}
	c.Description, c.Exception = mask(c.Description), mask(c.Exception)
	for i := range c.Matches {
		c.Matches[i].Line = mask(c.Matches[i].Line)
	}
	if secretFile {
		c.File, c.FileTime = "", time.Time{}
	}
	return &c
}
