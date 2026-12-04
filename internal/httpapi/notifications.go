package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/notifier"
	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
)

// Notifications: every user reads their own inbox (the bell); admins manage
// the channels. Channel secrets (webhook URLs, tokens, passwords, the HMAC
// key) are write-only: answers only say whether one is set.

// SetNotifier enables notifications: n delivers, bus takes the events the
// HTTP layer raises (sign-ins). Either may be nil.
func (s *Server) SetNotifier(n *notifier.Service, bus *notify.Bus) {
	s.notifier, s.notifyBus = n, bus
}

func (s *Server) notifyRoutes(r chi.Router) {
	r.Get("/notifications", s.listNotifications)
	r.Get("/notifications/unread", s.unreadNotifications)
	r.Post("/notifications/read", s.readNotifications)
	r.Group(func(r chi.Router) {
		r.Use(requireRole(store.RoleAdmin))
		r.Get("/notifications/channels", s.listChannels)
		r.Post("/notifications/channels", s.createChannel)
		r.Patch("/notifications/channels/{id}", s.updateChannel)
		r.Delete("/notifications/channels/{id}", s.deleteChannel)
		r.Post("/notifications/channels/{id}/test", s.testChannel)
		r.Get("/notifications/settings", s.getNotifySettings)
		r.Put("/notifications/settings", s.putNotifySettings)
	})
}

// ---- inbox ----

func (s *Server) listNotifications(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	items, err := s.store.Notifications(r.Context(), u.ID, r.URL.Query().Get("before"), limit)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	n, err := s.store.UnreadNotifications(r.Context(), u.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "unread": n, "more": len(items) == limit})
}

func (s *Server) unreadNotifications(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.UnreadNotifications(r.Context(), userFrom(r).ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"unread": n})
}

func (s *Server) readNotifications(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs []string `json:"ids"`
		All bool     `json:"all"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !in.All && len(in.IDs) == 0 {
		problem(w, http.StatusBadRequest, "Name the notifications to mark read, or all.")
		return
	}
	if len(in.IDs) > 200 {
		problem(w, http.StatusBadRequest, "Too many at once.")
		return
	}
	ids := in.IDs
	if in.All {
		ids = nil
	}
	u := userFrom(r)
	if err := s.store.MarkNotificationsRead(r.Context(), u.ID, ids); err != nil {
		s.internal(w, r, err)
		return
	}
	s.unreadNotifications(w, r)
}

// ---- channels (admins) ----

func (s *Server) channelView(c *store.NotifyChannel) notifier.ChannelView {
	v := notifier.View(c)
	if s.notifier != nil {
		v.Queued = s.notifier.Queued(c.ID)
	}
	return v
}

func (s *Server) listChannels(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.NotifyChannels(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]notifier.ChannelView, 0, len(list))
	for _, c := range list {
		out = append(out, s.channelView(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"channels": out, "events": notifier.Catalog})
}

func (s *Server) createChannel(w http.ResponseWriter, r *http.Request) {
	var in notifier.ChannelInput
	if !decode(w, r, &in) {
		return
	}
	c := &store.NotifyChannel{}
	if err := notifier.Apply(c, in); err != nil {
		problem(w, http.StatusBadRequest, capitalize(err.Error())+".")
		return
	}
	if c.Type == store.ChannelPanel {
		list, err := s.store.NotifyChannels(r.Context())
		if err != nil {
			s.internal(w, r, err)
			return
		}
		for _, o := range list {
			if o.Type == store.ChannelPanel {
				problem(w, http.StatusConflict, "There is already an in-panel channel. Edit that one.")
				return
			}
		}
	}
	if err := s.store.CreateNotifyChannel(r.Context(), c); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "notify.channel.create", c.ID, c.Type+": "+c.Name)
	writeJSON(w, http.StatusCreated, s.channelView(c))
}

func (s *Server) channelFrom(w http.ResponseWriter, r *http.Request) *store.NotifyChannel {
	c, err := s.store.NotifyChannel(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusNotFound, "No such channel.")
		return nil
	}
	if err != nil {
		s.internal(w, r, err)
		return nil
	}
	return c
}

func (s *Server) updateChannel(w http.ResponseWriter, r *http.Request) {
	c := s.channelFrom(w, r)
	if c == nil {
		return
	}
	var in notifier.ChannelInput
	if !decode(w, r, &in) {
		return
	}
	if err := notifier.Apply(c, in); err != nil {
		problem(w, http.StatusBadRequest, capitalize(err.Error())+".")
		return
	}
	if err := s.store.UpdateNotifyChannel(r.Context(), c); err != nil {
		s.internal(w, r, err)
		return
	}
	detail := c.Type + ": " + c.Name
	if len(in.Secrets) > 0 || len(in.ClearSecrets) > 0 {
		detail += " (secrets changed)"
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "notify.channel.update", c.ID, detail)
	writeJSON(w, http.StatusOK, s.channelView(c))
}

func (s *Server) deleteChannel(w http.ResponseWriter, r *http.Request) {
	c := s.channelFrom(w, r)
	if c == nil {
		return
	}
	if err := s.store.DeleteNotifyChannel(r.Context(), c.ID); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "notify.channel.delete", c.ID, c.Type+": "+c.Name)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) testChannel(w http.ResponseWriter, r *http.Request) {
	c := s.channelFrom(w, r)
	if c == nil {
		return
	}
	if s.notifier == nil {
		problem(w, http.StatusServiceUnavailable, "Notifications are not running.")
		return
	}
	u := userFrom(r)
	by := u.DisplayName
	if by == "" {
		by = u.Username
	}
	err := s.notifier.Test(r.Context(), c.ID, by)
	s.store.Audit(r.Context(), u.ID, "notify.channel.test", c.ID, c.Type+": "+c.Name)
	out := map[string]any{"ok": err == nil}
	if err != nil {
		out["error"] = err.Error()
	}
	if c, err := s.store.NotifyChannel(r.Context(), c.ID); err == nil {
		out["channel"] = s.channelView(c)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getNotifySettings(w http.ResponseWriter, r *http.Request) {
	if s.notifier == nil {
		writeJSON(w, http.StatusOK, notifier.DefaultSettings)
		return
	}
	writeJSON(w, http.StatusOK, s.notifier.Settings(r.Context()))
}

func (s *Server) putNotifySettings(w http.ResponseWriter, r *http.Request) {
	if s.notifier == nil {
		problem(w, http.StatusServiceUnavailable, "Notifications are not running.")
		return
	}
	var in notifier.Settings
	if !decode(w, r, &in) {
		return
	}
	if err := s.notifier.SaveSettings(r.Context(), in); err != nil {
		problem(w, http.StatusBadRequest, err.Error())
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "notify.settings", "", "")
	writeJSON(w, http.StatusOK, in)
}

// PublicURL is the panel's configured URL ("" before onboarding saved one),
// for links in notifications.
func (s *Server) PublicURL(ctx context.Context) string {
	e, err := s.settings(ctx)
	if err != nil {
		return ""
	}
	return e.PublicURL
}

// InstanceName is the panel's name, for notifications.
func (s *Server) InstanceName(ctx context.Context) string {
	e, err := s.settings(ctx)
	if err != nil {
		return ""
	}
	return e.InstanceName
}

// ---- sign-in events ----

// noteLoginFailed counts a failed sign-in for the "many failed sign-ins" alert.
func (s *Server) noteLoginFailed(name, ip string) {
	s.notifyBus.Publish(notify.Event{Type: notify.LoginFailed, Subject: name, Key: ip})
}

// noteLogin raises "sign-in from a new address" when a user who signed in
// before does so from an address prefix (/24, /48) never seen for them. Call
// it before the sign-in is written to the audit log.
func (s *Server) noteLogin(ctx context.Context, u *store.User, ip string) {
	if s.notifyBus == nil || ip == "" {
		return
	}
	before, from, err := s.store.LoginSeen(ctx, u.ID, ip)
	if err != nil || !before || from {
		return
	}
	s.notifyBus.Publish(notify.Event{Type: notify.SecurityNewLocation, Subject: u.Username, Key: u.ID,
		Message: u.Username + " (" + u.Role + ") signed in from " + ip + ", an address range not seen for this account before. If that was not them, change the password and sign out their sessions."})
}
