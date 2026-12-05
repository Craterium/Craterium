package httpapi

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/Craterium/Craterium/internal/updater"
)

// SetUpdater enables the update endpoints.
func (s *Server) SetUpdater(u *updater.Updater) { s.upd = u }

type updateView struct {
	Panel  updater.Status        `json:"panel"`
	Agents []updater.AgentStatus `json:"agents"`
}

func (s *Server) updateView(ctx context.Context, check, install bool) (updateView, error) {
	agents, err := s.upd.AgentStatus(ctx, check, install)
	if agents == nil {
		agents = []updater.AgentStatus{}
	}
	return updateView{Panel: s.upd.Status(ctx), Agents: agents}, err
}

func (s *Server) getUpdate(w http.ResponseWriter, r *http.Request) {
	if s.upd == nil {
		problem(w, http.StatusNotFound, "Updates are not available.")
		return
	}
	v, err := s.updateView(r.Context(), false, false)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// checkUpdate asks GitHub (panel) and every online agent now.
func (s *Server) checkUpdate(w http.ResponseWriter, r *http.Request) {
	if s.upd == nil {
		problem(w, http.StatusNotFound, "Updates are not available.")
		return
	}
	_ = s.upd.Check(r.Context()) // the error is in the status
	v, err := s.updateView(r.Context(), true, false)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// applyUpdate updates the agents that are behind, then the panel. The panel
// restarts after answering; the page reconnects.
func (s *Server) applyUpdate(w http.ResponseWriter, r *http.Request) {
	if s.upd == nil {
		problem(w, http.StatusNotFound, "Updates are not available.")
		return
	}
	var in struct {
		Agents bool `json:"agents"`
		Panel  bool `json:"panel"`
	}
	if !decode(w, r, &in) {
		return
	}
	u := userFrom(r)
	ctx := context.WithoutCancel(r.Context())
	// never null: the page reads agents.length (a null here crashed it with a 500 page)
	agents := []updater.AgentStatus{}
	if in.Agents {
		var err error
		if agents, err = s.upd.AgentStatus(ctx, false, true); err != nil {
			s.internal(w, r, err)
			return
		}
		s.store.Audit(ctx, u.ID, "update.agents", "", "")
	}
	if in.Panel {
		st := s.upd.Status(ctx)
		if st.Latest != nil {
			s.store.Audit(ctx, u.ID, "update.panel", "", st.Current+" -> "+st.Latest.Version)
			// installing can take a minute; the answer must not wait for the restart
			go func() {
				actx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
				defer cancel()
				_ = s.upd.Apply(actx)
			}()
		} else if !in.Agents {
			problem(w, http.StatusConflict, "The panel is up to date.")
			return
		}
	}
	if in.Panel && !in.Agents {
		// the agents' versions did not change: keep showing them
		if v, err := s.updateView(ctx, false, false); err == nil {
			agents = v.Agents
		}
	}
	writeJSON(w, http.StatusAccepted, updateView{Panel: s.upd.Status(ctx), Agents: agents})
}

func (s *Server) putUpdateSettings(w http.ResponseWriter, r *http.Request) {
	if s.upd == nil {
		problem(w, http.StatusNotFound, "Updates are not available.")
		return
	}
	var in struct {
		Prerelease bool `json:"prerelease"`
	}
	if !decode(w, r, &in) {
		return
	}
	if err := s.store.SetSettings(r.Context(), map[string]string{updater.SettingPrerelease: strconv.FormatBool(in.Prerelease)}); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "update.settings", "", "prerelease="+strconv.FormatBool(in.Prerelease))
	s.checkUpdate(w, r)
}
