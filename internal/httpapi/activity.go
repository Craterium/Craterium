package httpapi

import (
	"net/http"
	"slices"
	"time"

	"github.com/Craterium/Craterium/internal/store"
)

// The activity log of one server: every audit entry whose target is the
// server, filtered by what the user may see there (docs/decisions.md,
// "Activity log per server").

// activityGroup is one filter of the activity log: action prefixes and the
// rights that show them (any of them; none = admins only).
type activityGroup struct {
	ID       string
	Prefixes []string
	Rights   []string
}

var activityGroups = []activityGroup{
	{"power", []string{"server.start", "server.stop", "server.restart", "server.kill", "server.wake", "server.sleep",
		"server.crash_restart", "server.crash_gave_up", "server.restart_canceled", "schedule.run"}, []string{store.RightView}},
	{"lifecycle", []string{"server.created", "server.imported", "server.reinstall", "server.migrate"}, []string{store.RightView}},
	{"chat", []string{"server.chat"}, []string{store.RightView}},
	{"console", []string{"server.command", "server.log_share"}, []string{store.RightConsole}},
	{"files", []string{"file.", "world.", "server.limbo_structure", "server.resource_pack"}, []string{store.RightFilesRead}},
	{"config", []string{"config.", "coc."}, []string{store.RightConfig, store.RightFilesRead}},
	{"players", []string{"server.players."}, []string{store.RightPlayers}},
	{"plugins", []string{"addon."}, []string{store.RightPlugins}},
	{"backups", []string{"backup."}, []string{store.RightBackups}},
	{"schedules", []string{"schedule.created", "schedule.updated", "schedule.deleted"}, []string{store.RightSchedules}},
	{"settings", []string{"server.updated", "server.disk_quota", "server.crash_settings", "server.plugin_ports", "server.bedrock",
		"database."}, []string{store.RightSettings}},
	// who may do what, sharing, SFTP sign-ins (with addresses), copies: admins
	{"access", []string{"server.access", "share.", "shared.", "sftp.", "server.clone", "server.refresh", "server.move",
		"server.copy_unlinked", "privacy."}, nil},
}

type activityView struct {
	At       time.Time `json:"at"`
	Action   string    `json:"action"`
	Group    string    `json:"group"`
	UserName string    `json:"user_name"` // "" = the panel itself
	Detail   string    `json:"detail"`
	Cursor   string    `json:"cursor"`
}

func activityGroupOf(action string) string {
	for _, g := range activityGroups {
		for _, p := range g.Prefixes {
			if len(action) >= len(p) && action[:len(p)] == p {
				return g.ID
			}
		}
	}
	return "other"
}

// GET /servers/{id}/activity?group=&before=&limit=: newest first.
func (s *Server) serverActivity(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	qv := r.URL.Query()
	limit := min(max(atoiOr(qv.Get("limit"), 50), 1), 100)
	admin := userFrom(r).Role == store.RoleAdmin && !s.limited(r)
	want := qv.Get("group")
	known := want == ""
	var groups []string
	var prefixes []string
	for _, g := range activityGroups {
		known = known || g.ID == want
		ok := admin || slices.ContainsFunc(g.Rights, func(right string) bool { return s.can(r, v, right) })
		if !ok {
			continue
		}
		groups = append(groups, g.ID)
		if want == "" || want == g.ID {
			prefixes = append(prefixes, g.Prefixes...)
		}
	}
	if !known {
		problem(w, http.StatusUnprocessableEntity, "Unknown group.")
		return
	}
	// admins also see entries no group knows yet
	if admin && want == "" {
		prefixes = []string{""}
	}
	before := qv.Get("before")
	if before != "" && !store.ValidAuditCursor(before) {
		problem(w, http.StatusUnprocessableEntity, "Bad cursor.")
		return
	}
	out := struct {
		Entries []activityView `json:"entries"`
		Next    string         `json:"next"`
		Groups  []string       `json:"groups"` // the filters this user has
	}{Entries: []activityView{}, Groups: groups}
	if len(prefixes) > 0 {
		list, err := s.store.QueryAudit(r.Context(), store.AuditQuery{ActionPrefixes: prefixes, Target: v.ID, Before: before, Limit: limit + 1})
		if err != nil {
			s.internal(w, r, err)
			return
		}
		if len(list) > limit {
			list = list[:limit]
			out.Next = list[limit-1].Cursor
		}
		for _, e := range list {
			out.Entries = append(out.Entries, activityView{At: e.At, Action: e.Action, Group: activityGroupOf(e.Action),
				UserName: e.UserName, Detail: e.Detail, Cursor: e.Cursor})
		}
	}
	writeJSON(w, http.StatusOK, out)
}
