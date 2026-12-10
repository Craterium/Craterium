package notifier

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
)

// Settings keys (the settings table) and their defaults.
const (
	SettingCoalesceMinutes = "notify_coalesce_minutes"
	SettingDiskPercent     = "notify_disk_percent"
	SettingLoginThreshold  = "notify_login_threshold"
	settingSeeded          = "notify_seeded"
)

// Settings are the panel-wide notification options.
type Settings struct {
	// CoalesceMinutes: identical events (same type and server or node) within
	// this window are sent once, then summed up when it ends.
	CoalesceMinutes int `json:"coalesce_minutes"`
	// DiskPercent: "disk almost full" at this use of a node's disk (0 = off).
	DiskPercent int `json:"disk_percent"`
	// LoginThreshold: "many failed sign-ins" after this many in 15 minutes (0 = off).
	LoginThreshold int `json:"login_threshold"`
}

// DefaultSettings apply until an admin changes them.
var DefaultSettings = Settings{CoalesceMinutes: 10, DiskPercent: 90, LoginThreshold: 10}

const (
	loginWindow   = 15 * time.Minute
	inboxMaxAge   = 90 * 24 * time.Hour
	inboxPerUser  = 200
	queueSize     = 64
	perMinute     = 20 // deliveries per channel and minute
	attemptTime   = 30 * time.Second
	maxRetryDelay = 5 * time.Minute
)

// Service delivers notifications. Create it with New, then call Run.
type Service struct {
	st  *store.Store
	log *slog.Logger
	bus *notify.Bus

	// PublicURL and Instance give the panel's address (for links) and name.
	PublicURL func(context.Context) string
	Instance  func(context.Context) string
	// Visible decides whether a user sees an event in the panel inbox. The
	// default shows admin-only events to admins and everything else to
	// everyone, since every role can view every server today. Per-server
	// permissions hook in here (m.ServerID names the server).
	Visible func(u *store.User, info EventInfo, m Message) bool

	now         func() time.Time
	retryBase   time.Duration
	maxAttempts int
	window      time.Duration // tests: overrides CoalesceMinutes
	private     func(netip.Addr) bool
	roots       *x509.CertPool

	clientMu sync.Mutex
	clients  map[bool]*http.Client

	mu       sync.Mutex
	settings Settings
	bursts   map[string]*burst
	workers  map[string]*worker
	logins   []failedLogin
	quiet    time.Time // no new failed-logins alert before
	diskLow  map[string]bool
	stopped  bool
	wg       sync.WaitGroup
}

type burst struct {
	until      time.Time
	suppressed int
	last       notify.Event
	timer      *time.Timer
}

type failedLogin struct {
	at       time.Time
	user, ip string
}

// New makes the service; it reads events from bus once Run is called.
func New(st *store.Store, bus *notify.Bus, log *slog.Logger) *Service {
	return &Service{
		st: st, bus: bus, log: log.With("component", "notifier"),
		now: time.Now, retryBase: 5 * time.Second, maxAttempts: 5,
		clients: map[bool]*http.Client{}, settings: DefaultSettings,
		bursts: map[string]*burst{}, workers: map[string]*worker{}, diskLow: map[string]bool{},
	}
}

// Run delivers events until ctx ends. It also purges the inbox and watches
// node disks.
func (s *Service) Run(ctx context.Context) {
	s.loadSettings(ctx)
	s.seed(ctx)
	s.purge(ctx)
	purge := time.NewTicker(time.Hour)
	defer purge.Stop()
	disk := time.NewTimer(30 * time.Second)
	defer disk.Stop()
	for {
		select {
		case <-ctx.Done():
			s.mu.Lock()
			s.stopped = true
			for _, b := range s.bursts {
				if b.timer != nil {
					b.timer.Stop()
				}
			}
			s.mu.Unlock()
			return
		case ev := <-s.bus.Events():
			s.handle(ctx, ev)
		case <-purge.C:
			s.purge(ctx)
		case <-disk.C:
			s.checkDisks(ctx)
			disk.Reset(2 * time.Minute)
		}
	}
}

// seed creates the in-panel channel once, so a new panel has a working bell.
func (s *Service) seed(ctx context.Context) {
	kv, err := s.st.Settings(ctx)
	if err != nil || kv[settingSeeded] != "" {
		return
	}
	list, err := s.st.NotifyChannels(ctx)
	if err != nil {
		return
	}
	if !slices.ContainsFunc(list, func(c *store.NotifyChannel) bool { return c.Type == store.ChannelPanel }) {
		c := &store.NotifyChannel{Name: "In-panel", Type: store.ChannelPanel, Enabled: true, Events: DefaultEvents(),
			Servers: []string{}, Config: map[string]string{"audience": "all"}, Secrets: map[string]string{}}
		if err := s.st.CreateNotifyChannel(ctx, c); err != nil {
			s.log.Warn("create the in-panel channel", "err", err)
			return
		}
	}
	_ = s.st.SetSettings(ctx, map[string]string{settingSeeded: "1"})
}

func (s *Service) purge(ctx context.Context) {
	if n, err := s.st.PurgeNotifications(ctx, s.now().Add(-inboxMaxAge), inboxPerUser); err != nil && ctx.Err() == nil {
		s.log.Warn("purge notifications", "err", err)
	} else if n > 0 {
		s.log.Debug("purged notifications", "count", n)
	}
}

// ---- settings ----

func (s *Service) loadSettings(ctx context.Context) {
	kv, err := s.st.Settings(ctx)
	if err != nil {
		return
	}
	v := DefaultSettings
	num := func(k string, dst *int) {
		if n, err := strconv.Atoi(kv[k]); err == nil {
			*dst = n
		}
	}
	num(SettingCoalesceMinutes, &v.CoalesceMinutes)
	num(SettingDiskPercent, &v.DiskPercent)
	num(SettingLoginThreshold, &v.LoginThreshold)
	s.mu.Lock()
	s.settings = v
	s.mu.Unlock()
}

// Settings returns the current settings.
func (s *Service) Settings(ctx context.Context) Settings {
	s.loadSettings(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.settings
}

// SaveSettings validates and stores v.
func (s *Service) SaveSettings(ctx context.Context, v Settings) error {
	switch {
	case v.CoalesceMinutes < 0 || v.CoalesceMinutes > 24*60:
		return errors.New("the coalescing window must be 0 to 1440 minutes")
	case v.DiskPercent != 0 && (v.DiskPercent < 50 || v.DiskPercent > 99):
		return errors.New("the disk threshold must be 50 to 99 percent, or 0 for off")
	case v.LoginThreshold < 0 || v.LoginThreshold > 10000:
		return errors.New("the failed sign-in threshold must be 0 to 10000")
	}
	if err := s.st.SetSettings(ctx, map[string]string{
		SettingCoalesceMinutes: strconv.Itoa(v.CoalesceMinutes),
		SettingDiskPercent:     strconv.Itoa(v.DiskPercent),
		SettingLoginThreshold:  strconv.Itoa(v.LoginThreshold),
	}); err != nil {
		return err
	}
	s.mu.Lock()
	s.settings = v
	s.mu.Unlock()
	return nil
}

func (s *Service) coalesceWindow() time.Duration {
	if s.window > 0 {
		return s.window
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Duration(s.settings.CoalesceMinutes) * time.Minute
}

// ---- handling ----

func (s *Service) handle(ctx context.Context, ev notify.Event) {
	if ev.At.IsZero() {
		ev.At = s.now()
	}
	if ev.Type == notify.LoginFailed {
		s.countLogin(ctx, ev)
		return
	}
	if _, ok := Info(ev.Type); !ok || ev.Type == notify.Test {
		return
	}
	if ev.Once {
		fresh, err := s.st.NotifyOnce(ctx, ev.Type+":"+ev.Key)
		if err != nil || !fresh {
			return
		}
	}
	if s.coalesce(ev) {
		s.deliver(ctx, ev, 1)
	}
}

func burstKey(ev notify.Event) string {
	return ev.Type + "\x00" + ev.ServerID + "\x00" + ev.NodeID + "\x00" + ev.Key
}

// coalesce reports whether ev goes out now. Within the window after an
// event went out, identical events are counted; when the window ends, one
// summary goes out (and starts a new window), so a crash loop sends at most
// one message per window.
func (s *Service) coalesce(ev notify.Event) bool {
	w := s.coalesceWindow()
	if w <= 0 {
		return true
	}
	k := burstKey(ev)
	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.bursts[k]; b != nil {
		b.suppressed++
		b.last = ev
		return false
	}
	b := &burst{until: s.now().Add(w)}
	s.bursts[k] = b
	b.timer = time.AfterFunc(w, func() { s.flush(k) })
	return true
}

func (s *Service) flush(k string) {
	s.mu.Lock()
	b := s.bursts[k]
	if b == nil || s.stopped {
		s.mu.Unlock()
		return
	}
	if b.suppressed == 0 {
		delete(s.bursts, k)
		s.mu.Unlock()
		return
	}
	n, ev := b.suppressed, b.last
	b.suppressed = 0
	w := s.coalesceWindow0()
	b.until = s.now().Add(w)
	b.timer = time.AfterFunc(w, func() { s.flush(k) })
	s.mu.Unlock()
	s.deliver(context.Background(), ev, n)
}

// coalesceWindow0 is coalesceWindow with s.mu held.
func (s *Service) coalesceWindow0() time.Duration {
	if s.window > 0 {
		return s.window
	}
	return max(time.Duration(s.settings.CoalesceMinutes)*time.Minute, time.Minute)
}

// message builds what is sent for ev, standing for count events.
func (s *Service) message(ctx context.Context, ev notify.Event, count int) (Message, EventInfo) {
	info, _ := Info(ev.Type)
	m := Message{ID: newID(), Type: ev.Type, Severity: ev.Severity, Body: ev.Message, ServerID: ev.ServerID,
		NodeID: ev.NodeID, Subject: ev.Subject, Count: count, At: ev.At.UTC().Truncate(time.Second)}
	if m.Severity == "" {
		m.Severity = info.Severity
	}
	if ev.ServerID != "" {
		if v, err := s.st.Server(ctx, ev.ServerID); err == nil {
			m.ServerName = v.Name
			if m.NodeID == "" {
				m.NodeID = v.NodeID
			}
		} else {
			m.ServerName = ev.ServerID
		}
	}
	if m.NodeID != "" {
		if n, err := s.st.Node(ctx, m.NodeID); err == nil {
			m.NodeName = n.Name
		}
	}
	m.Title = info.render(m.ServerName, m.NodeName, m.Subject)
	if count > 1 {
		m.Title += " (" + strconv.Itoa(count) + "×)"
		window := s.coalesceWindow()
		note := fmt.Sprintf("Happened %d more times within %s.", count, fmtDuration(window))
		if m.Body != "" {
			m.Body += "\n" + note
		} else {
			m.Body = note
		}
	}
	switch {
	case ev.ServerID != "":
		m.Link = "/servers/" + ev.ServerID
	case m.NodeID != "":
		m.Link = "/nodes/" + m.NodeID
	case ev.Type == notify.UpdateAvailable || ev.Type == notify.GeyserFailed:
		m.Link = "/settings"
	case ev.Type == notify.ProxyUnderAttack || ev.Type == notify.ProxyAttackOver:
		m.Link = "/network"
	}
	m.Instance = "Craterium"
	if s.Instance != nil {
		if v := s.Instance(ctx); v != "" {
			m.Instance = v
		}
	}
	return m, info
}

func fmtDuration(d time.Duration) string {
	if d%time.Minute == 0 && d >= time.Minute {
		if d == time.Minute {
			return "1 minute"
		}
		return strconv.Itoa(int(d/time.Minute)) + " minutes"
	}
	return d.String()
}

// absolute turns a panel path into a URL for external channels ("" when
// the panel URL is not known).
func (s *Service) absolute(ctx context.Context, path string) string {
	if path == "" || s.PublicURL == nil {
		return ""
	}
	base := strings.TrimRight(s.PublicURL(ctx), "/")
	if base == "" {
		return ""
	}
	return base + path
}

// deliver routes ev to every matching channel.
func (s *Service) deliver(ctx context.Context, ev notify.Event, count int) {
	m, info := s.message(ctx, ev, count)
	list, err := s.st.NotifyChannels(ctx)
	if err != nil {
		s.log.Warn("load notification channels", "err", err)
		return
	}
	for _, c := range list {
		if !c.Enabled || !slices.Contains(c.Events, ev.Type) {
			continue
		}
		if info.Server && len(c.Servers) > 0 && !slices.Contains(c.Servers, ev.ServerID) {
			continue
		}
		s.enqueue(c.ID, m)
	}
}

// ---- workers: one queue per channel ----

type worker struct {
	q      chan Message
	queued atomic.Int32
	sent   []time.Time // for the per-minute limit
}

func (s *Service) enqueue(channelID string, m Message) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	w := s.workers[channelID]
	if w == nil {
		w = &worker{q: make(chan Message, queueSize)}
		s.workers[channelID] = w
		s.wg.Add(1)
		go s.work(channelID, w)
	}
	s.mu.Unlock()
	select {
	case w.q <- m:
		w.queued.Add(1)
	default:
		_ = s.st.NotifyDelivered(context.Background(), channelID, s.now(), "Too many notifications at once; one was dropped.")
		s.log.Warn("notification queue full, dropped one", "channel", channelID, "type", m.Type)
	}
}

// Queued returns how many deliveries wait for a channel.
func (s *Service) Queued(channelID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := s.workers[channelID]; w != nil {
		return int(w.queued.Load())
	}
	return 0
}

func (s *Service) work(id string, w *worker) {
	defer s.wg.Done()
	for m := range w.q {
		s.limit(w)
		s.deliverWithRetry(id, m)
		w.queued.Add(-1)
	}
}

// limit waits until the channel may send again (perMinute per minute).
func (s *Service) limit(w *worker) {
	now := s.now()
	cut := 0
	for cut < len(w.sent) && now.Sub(w.sent[cut]) >= time.Minute {
		cut++
	}
	w.sent = w.sent[cut:]
	if len(w.sent) >= perMinute {
		time.Sleep(time.Minute - now.Sub(w.sent[0]))
		w.sent = w.sent[1:]
	}
	w.sent = append(w.sent, s.now())
}

func (s *Service) deliverWithRetry(id string, m Message) {
	delay := s.retryBase
	for attempt := 1; ; attempt++ {
		c, err := s.st.NotifyChannel(context.Background(), id)
		if err != nil || !c.Enabled {
			return // deleted or switched off meanwhile
		}
		err = s.sendOnce(c, m)
		if err == nil {
			_ = s.st.NotifyDelivered(context.Background(), id, s.now(), "")
			return
		}
		var se *sendError
		final := attempt >= s.maxAttempts || (errors.As(err, &se) && se.permanent)
		s.log.Warn("notification delivery failed", "channel", c.Name, "type", c.Type, "event", m.Type, "attempt", attempt, "final", final, "err", err)
		if final {
			text := err.Error()
			if attempt > 1 {
				text += fmt.Sprintf(" (after %d attempts)", attempt)
			}
			_ = s.st.NotifyDelivered(context.Background(), id, s.now(), text)
			return
		}
		wait := delay
		if se != nil && se.retryAfter > wait {
			wait = min(se.retryAfter, maxRetryDelay)
		}
		time.Sleep(wait)
		delay = min(delay*2, maxRetryDelay)
	}
}

// sendOnce makes one delivery attempt.
func (s *Service) sendOnce(c *store.NotifyChannel, m Message) error {
	ctx, cancel := context.WithTimeout(context.Background(), attemptTime)
	defer cancel()
	if c.Type != store.ChannelPanel {
		m.Link = s.absolute(ctx, m.Link)
	}
	switch c.Type {
	case store.ChannelPanel:
		return s.sendPanel(ctx, c, m)
	case store.ChannelDiscord:
		return s.sendDiscord(ctx, c, m)
	case store.ChannelNtfy:
		return s.sendNtfy(ctx, c, m)
	case store.ChannelWebhook:
		return s.sendWebhook(ctx, c, m)
	case store.ChannelEmail:
		return s.sendEmail(ctx, c, m)
	case store.ChannelPushover:
		return s.sendPushover(ctx, c, m)
	}
	return permanent(fmt.Errorf("unknown channel type %q", c.Type))
}

// Test sends a test message to a channel now (one attempt) and records the outcome.
func (s *Service) Test(ctx context.Context, id string, by string) error {
	c, err := s.st.NotifyChannel(ctx, id)
	if err != nil {
		return err
	}
	m, _ := s.message(ctx, notify.Event{Type: notify.Test, At: s.now(),
		Message: "This is a test from " + by + ". If you can read this, the channel works."}, 1)
	m.Link = "/settings"
	err = s.sendOnce(c, m)
	text := ""
	if err != nil {
		text = err.Error()
	}
	_ = s.st.NotifyDelivered(context.Background(), id, s.now(), text)
	return err
}

func (s *Service) guardFor(allowPrivate bool) guard {
	return guard{allowPrivate: allowPrivate, private: s.private, roots: s.roots}
}

func (s *Service) client(allowPrivate bool) *http.Client {
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	c := s.clients[allowPrivate]
	if c == nil {
		c = s.guardFor(allowPrivate).client(attemptTime)
		s.clients[allowPrivate] = c
	}
	return c
}

// ---- in-panel inbox ----

func (s *Service) visible(ctx context.Context, u *store.User, info EventInfo, m Message) bool {
	if s.Visible != nil {
		return s.Visible(u, info, m)
	}
	if info.AdminOnly && u.Role != store.RoleAdmin {
		return false
	}
	if !u.Restricted || u.Role == store.RoleAdmin {
		return true
	}
	// a restricted user hears only about the servers assigned to them, and
	// about a node only when one of those runs on it
	assigned := func(serverID string) bool {
		g, err := s.st.GrantFor(ctx, serverID, u.ID)
		return err == nil && len(g) > 0
	}
	switch {
	case m.ServerID != "":
		return assigned(m.ServerID)
	case m.NodeID != "":
		list, err := s.st.ServersOnNode(ctx, m.NodeID)
		if err != nil {
			return false
		}
		for _, v := range list {
			if assigned(v.ID) {
				return true
			}
		}
		return false
	}
	return true
}

func (s *Service) sendPanel(ctx context.Context, c *store.NotifyChannel, m Message) error {
	users, err := s.st.ListUsers(ctx)
	if err != nil {
		return err
	}
	info, _ := Info(m.Type)
	var ids []string
	for _, u := range users {
		if c.Config["audience"] == "admins" && u.Role != store.RoleAdmin {
			continue
		}
		if s.visible(ctx, u, info, m) {
			ids = append(ids, u.ID)
		}
	}
	return s.st.AddNotifications(ctx, ids, store.Notification{Type: m.Type, Severity: string(m.Severity), Title: m.Title,
		Body: m.Body, ServerID: m.ServerID, NodeID: m.NodeID, Link: m.Link, Count: m.Count, CreatedAt: m.At})
}

// ---- security: failed sign-ins ----

// countLogin counts a failed sign-in (Subject: the user name typed, Key:
// the truncated address) and raises SecurityFailedLogins at the threshold.
func (s *Service) countLogin(ctx context.Context, ev notify.Event) {
	s.mu.Lock()
	thr := s.settings.LoginThreshold
	now := s.now()
	if thr <= 0 {
		s.mu.Unlock()
		return
	}
	cut := 0
	for cut < len(s.logins) && now.Sub(s.logins[cut].at) > loginWindow {
		cut++
	}
	s.logins = append(s.logins[cut:], failedLogin{at: now, user: safeName(ev.Subject), ip: safeName(ev.Key)})
	if len(s.logins) < thr || now.Before(s.quiet) {
		s.mu.Unlock()
		return
	}
	n := len(s.logins)
	users, ips := distinct(s.logins, func(f failedLogin) string { return f.user }), distinct(s.logins, func(f failedLogin) string { return f.ip })
	s.logins = nil
	s.quiet = now.Add(loginWindow)
	s.mu.Unlock()
	msg := fmt.Sprintf("%d failed sign-ins in the last %s.\nAccounts: %s\nAddresses: %s", n, fmtDuration(loginWindow), users, ips)
	s.handle(ctx, notify.Event{Type: notify.SecurityFailedLogins, Message: msg, At: now})
}

func safeName(v string) string {
	v = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, v)
	if v == "" {
		return "?"
	}
	return clip(v, 40)
}

func distinct(list []failedLogin, f func(failedLogin) string) string {
	var out []string
	for _, l := range list {
		if v := f(l); !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if len(out) > 5 {
		return strings.Join(out[:5], ", ") + fmt.Sprintf(" and %d more", len(out)-5)
	}
	return strings.Join(out, ", ")
}

// ---- disks ----

func (s *Service) checkDisks(ctx context.Context) {
	s.mu.Lock()
	thr := s.settings.DiskPercent
	s.mu.Unlock()
	if thr <= 0 {
		return
	}
	nodes, err := s.st.Nodes(ctx)
	if err != nil {
		return
	}
	for _, n := range nodes {
		ms, err := s.st.NodeMetrics(ctx, n.ID, s.now().Add(-5*time.Minute), 1)
		if err != nil || len(ms) == 0 {
			continue
		}
		m := ms[len(ms)-1]
		if m.DiskTotal == 0 {
			continue
		}
		pct := float64(m.DiskUsed) / float64(m.DiskTotal) * 100
		s.mu.Lock()
		was := s.diskLow[n.ID]
		now := pct >= float64(thr)
		switch {
		case now && !was:
			s.diskLow[n.ID] = true
		case !now && was && pct < float64(thr)-3: // a little hysteresis
			delete(s.diskLow, n.ID)
		}
		s.mu.Unlock()
		if now && !was {
			s.handle(ctx, notify.Event{Type: notify.NodeDiskLow, NodeID: n.ID, Severity: severityFor(pct),
				Message: fmt.Sprintf("The disk is %.0f%% full: %s free of %s.", pct, humanBytes(m.DiskTotal-m.DiskUsed), humanBytes(m.DiskTotal))})
		}
	}
}

func severityFor(pct float64) notify.Severity {
	if pct >= 97 {
		return notify.Error
	}
	return notify.Warning
}

func humanBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return strconv.FormatUint(n, 10) + " B"
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
