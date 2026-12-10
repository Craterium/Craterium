package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/countdown"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Warnings before Restart and Stop (internal/countdown): the power buttons
// and bulk actions take warn_seconds; the countdown shows on the server
// (serverView.Countdown) and DELETE /servers/{id}/countdown cancels it. Both
// need the power right, also through a share.

// SetCountdown wires the countdown service (shared with the scheduler).
func (s *Server) SetCountdown(cd *countdown.Service) { s.cd = cd }

// OnlineCount is the countdown's player count: the built-in proxy's list
// (cheap) or the console's "list" answer; unknown when neither says.
func (s *Server) OnlineCount(ctx context.Context, v *store.Server) (n int, cheap, known bool) {
	o, err := s.playerSvc.Online(ctx, v)
	if err != nil || o.Source == "none" {
		return 0, false, false
	}
	return max(o.Count, len(o.Players)), o.Source == "proxy", true
}

// actorName is how a countdown names who started, canceled or hurried it.
func actorName(u *store.User) string {
	if u == nil {
		return ""
	}
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Username
}

// checkWarn validates warn_seconds of a power request ("" = fine).
func checkWarn(action string, warn int) string {
	if warn == 0 {
		return ""
	}
	if action != countdown.Restart && action != countdown.Stop {
		return "Only Restart and Stop can warn players first."
	}
	if warn < 0 || warn > countdown.MaxSeconds {
		return fmt.Sprintf("The warning must be 0 to %d seconds.", countdown.MaxSeconds)
	}
	return ""
}

// countdownOutcome is what a power request with a warning led to.
type countdownOutcome struct {
	started bool   // a countdown runs now
	hurried bool   // a running countdown was told to act now
	notice  string // for the user, when the request did something else than asked
	status  int    // an error status (0 = none)
	problem string
}

// powerWarn handles Restart and Stop while a countdown runs or when one is
// asked for. When it returns started or hurried, or an error, the request is
// done; otherwise the action runs at once as usual (notice says why when a
// warning was asked for).
func (s *Server) powerWarn(ctx context.Context, u *store.User, rt nodes.Runtime, v *store.Server, action string, warn int, detail string) countdownOutcome {
	if s.cd == nil || (action != countdown.Restart && action != countdown.Stop) {
		return countdownOutcome{}
	}
	if cur := s.cd.Status(v.ID); cur != nil {
		if warn > 0 {
			return countdownOutcome{status: http.StatusConflict, problem: fmt.Sprintf("A %s is already counting down (%s left). Cancel it first, or choose Now to %s at once.",
				cur.Action, countdown.Duration(cur.Left), action)}
		}
		if s.cd.Now(v.ID, action, actorName(u)) {
			return countdownOutcome{hurried: true}
		}
	}
	if warn == 0 {
		return countdownOutcome{}
	}
	if st, _ := rt.Status(v.ID); st != serverrt.StateRunning {
		return countdownOutcome{} // nobody to warn: act now
	}
	req := countdown.Request{Server: v, Runtime: rt, Action: action, Seconds: warn, Source: countdown.SourcePanel, By: actorName(u),
		Done: func(res countdown.Result) { s.countdownDone(ctx, u, v, warn, detail, res) }}
	_, err := s.cd.Start(req)
	switch {
	case err == nil:
		s.store.Audit(ctx, u.ID, "server.countdown", v.ID, joinDetail(fmt.Sprintf("%s in %s", action, countdown.Duration(warn)), detail))
		return countdownOutcome{started: true}
	case errors.Is(err, countdown.ErrNobodyOnline):
		return countdownOutcome{notice: fmt.Sprintf("Nobody is online, so the server %s now.", map[string]string{"restart": "restarts", "stop": "stops"}[action])}
	case errors.Is(err, countdown.ErrActive):
		return countdownOutcome{status: http.StatusConflict, problem: "A countdown is already running for this server. Cancel it first, or choose Now."}
	case errors.Is(err, backup.ErrBusy):
		what := "another task"
		if op := s.bk.Current(v.ID); op != nil {
			what = "a " + op.Kind
		}
		return countdownOutcome{status: http.StatusConflict, problem: fmt.Sprintf("The server is busy with %s. Try again when it is done, or choose Now.", what)}
	case errors.Is(err, countdown.ErrProxy), errors.Is(err, countdown.ErrNoCommands):
		return countdownOutcome{status: http.StatusConflict, problem: capitalize(err.Error()) + "."}
	case errors.Is(err, countdown.ErrNotRunning):
		return countdownOutcome{}
	}
	return countdownOutcome{status: http.StatusUnprocessableEntity, problem: capitalize(err.Error()) + "."}
}

// countdownDone audits how a countdown started from the panel ended.
func (s *Server) countdownDone(ctx context.Context, u *store.User, v *store.Server, warn int, detail string, res countdown.Result) {
	actx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	switch {
	case errors.Is(res.Err, countdown.ErrCanceled), errors.Is(res.Err, countdown.ErrStopped):
		return // the cancel is audited by its request; a stop on its own is no action
	case res.Err != nil:
		if rt := s.nodes.For(v.NodeID); rt != nil {
			rt.Note(v.ID, "\x1b[31mAfter the countdown:\x1b[0m %s.", capitalize(res.Err.Error()))
		}
		s.log.Warn("countdown action", "server", v.ID, "err", res.Err)
		return
	}
	if res.Action == countdown.Restart {
		s.crash.Reset(v.ID) // a start by a user: the crash count starts over
	}
	why := "after a warning of " + countdown.Duration(warn)
	switch res.Early {
	case "nobody is online":
		why = "early: nobody was online"
	case "now":
		why = "now, by " + res.By
	}
	s.store.Audit(actx, u.ID, "server."+res.Action, v.ID, joinDetail(why, detail))
}

func joinDetail(a, b string) string {
	if b == "" {
		return a
	}
	return a + ", " + b
}

// cancelCountdown ends a server's countdown without restarting or stopping.
func (s *Server) cancelCountdown(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	u := userFrom(r)
	if !s.cd.Cancel(v.ID, actorName(u)) {
		problem(w, http.StatusConflict, "No countdown is running for this server.")
		return
	}
	s.store.Audit(r.Context(), u.ID, "server.countdown_canceled", v.ID, "")
	// the countdown ends within a moment; answer with it gone
	for range 20 {
		if s.cd.Status(v.ID) == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	writeJSON(w, http.StatusOK, s.viewServerFor(r, v, s.nodeNames(r.Context())))
}

// ---- settings: the texts ----

func (s *Server) getWarnSettings(w http.ResponseWriter, r *http.Request) {
	kv, err := s.store.Settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"restart_text":         kv[countdown.SettingRestartText],
		"stop_text":            kv[countdown.SettingStopText],
		"default_restart_text": countdown.DefaultRestartText,
		"default_stop_text":    countdown.DefaultStopText,
		"max_length":           countdown.MaxText,
	})
}

func (s *Server) putWarnSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		RestartText *string `json:"restart_text"`
		StopText    *string `json:"stop_text"`
	}
	if !decode(w, r, &in) {
		return
	}
	kv := map[string]string{}
	for key, p := range map[string]*string{countdown.SettingRestartText: in.RestartText, countdown.SettingStopText: in.StopText} {
		if p == nil {
			continue
		}
		c, err := countdown.CleanTemplate(*p)
		if err != nil {
			problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		kv[key] = c
	}
	if len(kv) > 0 {
		if err := s.store.SetSettings(r.Context(), kv); err != nil {
			s.internal(w, r, err)
			return
		}
		s.store.Audit(r.Context(), userFrom(r).ID, "settings.updated", "", "warning texts")
	}
	s.getWarnSettings(w, r)
}
