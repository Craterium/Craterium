package notifier

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
)

type env struct {
	t   *testing.T
	st  *store.Store
	svc *Service
	bus *notify.Bus
	srv *store.Server
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	node, err := st.EnsureLocalNode(ctx, "local", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	v := &store.Server{NodeID: node.ID, Name: "Survival", Runtime: "native", Software: "paper", Kind: "server",
		MCVersion: "1.21.10", MemoryMB: 1024, Port: 30001, InstallState: store.InstallInstalled}
	if err := st.CreateServer(ctx, v, ""); err != nil {
		t.Fatal(err)
	}
	bus := notify.NewBus(64)
	svc := New(st, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
	svc.retryBase = 10 * time.Millisecond
	svc.window = time.Hour // tests that coalesce set their own
	svc.PublicURL = func(context.Context) string { return "https://panel.example" }
	svc.Instance = func(context.Context) string { return "Test panel" }
	return &env{t: t, st: st, svc: svc, bus: bus, srv: v}
}

func (e *env) channel(typ string, in ChannelInput) *store.NotifyChannel {
	e.t.Helper()
	name := typ
	in.Type, in.Name = typ, &name
	c := &store.NotifyChannel{}
	if err := Apply(c, in); err != nil {
		e.t.Fatalf("channel: %v", err)
	}
	if err := e.st.CreateNotifyChannel(context.Background(), c); err != nil {
		e.t.Fatal(err)
	}
	return c
}

func yes() *bool { b := true; return &b }

// receiver records what an HTTP endpoint got.
type receiver struct {
	mu     sync.Mutex
	bodies [][]byte
	heads  []http.Header
	status []int // answers in order; then 204
	srv    *httptest.Server
}

func newReceiver(t *testing.T, status ...int) *receiver {
	r := &receiver{status: status}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.bodies = append(r.bodies, b)
		r.heads = append(r.heads, req.Header.Clone())
		code := http.StatusNoContent
		if len(r.status) > 0 {
			code, r.status = r.status[0], r.status[1:]
		}
		r.mu.Unlock()
		w.WriteHeader(code)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) wait(t *testing.T, n int) [][]byte {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		if len(r.bodies) >= n {
			out := append([][]byte(nil), r.bodies...)
			r.mu.Unlock()
			return out
		}
		r.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t.Fatalf("got %d requests, want %d", len(r.bodies), n)
	return nil
}

func (r *receiver) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.bodies)
}

func (e *env) waitStatus(id string, done func(c *store.NotifyChannel) bool) *store.NotifyChannel {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c, err := e.st.NotifyChannel(context.Background(), id)
		if err == nil && done(c) {
			return c
		}
		time.Sleep(10 * time.Millisecond)
	}
	c, _ := e.st.NotifyChannel(context.Background(), id)
	e.t.Fatalf("channel status not reached: %+v", c)
	return nil
}

func TestWebhookSignatureAndPayload(t *testing.T) {
	e := newEnv(t)
	r := newReceiver(t)
	c := e.channel(store.ChannelWebhook, ChannelInput{AllowPrivate: yes(),
		Secrets: map[string]string{"url": r.srv.URL + "/hook?token=abc", "hmac": "0123456789abcdef-secret"}})
	e.svc.handle(context.Background(), notify.Event{Type: notify.BackupFailed, ServerID: e.srv.ID, Message: "disk full"})
	body := r.wait(t, 1)[0]
	h := r.heads[0]
	ts, _ := strconv.ParseInt(h.Get("X-Craterium-Timestamp"), 10, 64)
	if want := Sign("0123456789abcdef-secret", ts, body); h.Get("X-Craterium-Signature") != want || !strings.HasPrefix(want, "sha256=") {
		t.Fatalf("signature %q, want %q", h.Get("X-Craterium-Signature"), want)
	}
	if h.Get("X-Craterium-Event") != notify.BackupFailed || h.Get("X-Craterium-Delivery") == "" {
		t.Fatalf("headers: %v", h)
	}
	var p WebhookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatal(err)
	}
	if p.Version != 1 || p.Type != notify.BackupFailed || p.ServerName != "Survival" || p.Title != "Backup of Survival failed" ||
		p.Body != "disk full" || p.Severity != notify.Error || p.NodeName != "local" || p.Link != "https://panel.example/servers/"+e.srv.ID || p.Instance != "Test panel" {
		t.Fatalf("payload: %+v", p)
	}
	e.waitStatus(c.ID, func(c *store.NotifyChannel) bool { return c.Sent == 1 && c.LastSuccessAt != nil })

	// a channel without a signing secret sends no signature; a filtered server is skipped
	r2 := newReceiver(t)
	e.channel(store.ChannelWebhook, ChannelInput{AllowPrivate: yes(), Servers: []string{"other"}, Secrets: map[string]string{"url": r2.srv.URL}})
	e.svc.handle(context.Background(), notify.Event{Type: notify.ServerCrashed, ServerID: e.srv.ID})
	r.wait(t, 2)
	time.Sleep(50 * time.Millisecond)
	if r2.count() != 0 {
		t.Fatal("server filter ignored")
	}
	if r.heads[1].Get("X-Craterium-Signature") == "" {
		t.Fatal("signature missing")
	}
	// node events ignore the server filter
	e.svc.handle(context.Background(), notify.Event{Type: notify.NodeOffline, NodeID: e.srv.NodeID})
	if b := r2.wait(t, 1)[0]; !strings.Contains(string(b), `"Node local is offline"`) {
		t.Fatalf("node event: %s", b)
	}
	if r2.heads[0].Get("X-Craterium-Signature") != "" {
		t.Fatal("signature without a secret")
	}
}

func TestDiscord(t *testing.T) {
	e := newEnv(t)
	r := newReceiver(t)
	e.channel(store.ChannelDiscord, ChannelInput{AllowPrivate: yes(), Secrets: map[string]string{"url": r.srv.URL + "/api/webhooks/1/tok"}})
	e.svc.handle(context.Background(), notify.Event{Type: notify.ServerCrashed, ServerID: e.srv.ID, Message: "exit code 1 @everyone"})
	var p struct {
		Username string `json:"username"`
		Embeds   []struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			Color       int    `json:"color"`
			URL         string `json:"url"`
			Fields      []struct{ Name, Value string }
		} `json:"embeds"`
		AllowedMentions struct {
			Parse []string `json:"parse"`
		} `json:"allowed_mentions"`
	}
	if err := json.Unmarshal(r.wait(t, 1)[0], &p); err != nil {
		t.Fatal(err)
	}
	if p.Username != "Craterium" || len(p.Embeds) != 1 || p.Embeds[0].Title != "Survival crashed" || p.Embeds[0].Color != 0xF0674F ||
		p.Embeds[0].URL != "https://panel.example/servers/"+e.srv.ID || len(p.Embeds[0].Fields) != 2 || p.AllowedMentions.Parse == nil {
		t.Fatalf("discord payload: %+v", p)
	}
}

func TestNtfy(t *testing.T) {
	e := newEnv(t)
	r := newReceiver(t)
	e.channel(store.ChannelNtfy, ChannelInput{AllowPrivate: yes(), Config: map[string]string{"server": r.srv.URL},
		Secrets: map[string]string{"topic": "craterium-alerts", "token": "tk_123"}})
	e.svc.handle(context.Background(), notify.Event{Type: notify.NodeDiskLow, NodeID: e.srv.NodeID, Message: "95% full"})
	var p struct {
		Topic    string   `json:"topic"`
		Title    string   `json:"title"`
		Message  string   `json:"message"`
		Priority int      `json:"priority"`
		Tags     []string `json:"tags"`
		Click    string   `json:"click"`
	}
	if err := json.Unmarshal(r.wait(t, 1)[0], &p); err != nil {
		t.Fatal(err)
	}
	if p.Topic != "craterium-alerts" || p.Title != "Disk almost full on local" || p.Priority != 4 || p.Tags[0] != "warning" || p.Message != "95% full" {
		t.Fatalf("ntfy payload: %+v", p)
	}
	if r.heads[0].Get("Authorization") != "Bearer tk_123" {
		t.Fatalf("auth: %q", r.heads[0].Get("Authorization"))
	}
}

func TestRetriesAndPermanentErrors(t *testing.T) {
	e := newEnv(t)
	// 500, 429 (with Retry-After), then success
	r := newReceiver(t, 500, 429, 204)
	c := e.channel(store.ChannelWebhook, ChannelInput{AllowPrivate: yes(), Secrets: map[string]string{"url": r.srv.URL}})
	e.svc.handle(context.Background(), notify.Event{Type: notify.ServerCrashed, ServerID: e.srv.ID})
	r.wait(t, 3)
	got := e.waitStatus(c.ID, func(c *store.NotifyChannel) bool { return c.Sent == 1 })
	if got.Failed != 0 || got.LastError != "" {
		t.Fatalf("status after retries: %+v", got)
	}

	// a 400 is not retried; the error shows on the channel, without the URL's token
	bad := newReceiver(t, 400, 400, 400)
	c2 := e.channel(store.ChannelWebhook, ChannelInput{AllowPrivate: yes(), Secrets: map[string]string{"url": bad.srv.URL + "/secret-token-xyz"}})
	e.svc.handle(context.Background(), notify.Event{Type: notify.ServerStartFailed, ServerID: e.srv.ID})
	got = e.waitStatus(c2.ID, func(c *store.NotifyChannel) bool { return c.Failed == 1 })
	time.Sleep(50 * time.Millisecond)
	if bad.count() != 1 || !strings.Contains(got.LastError, "400") || strings.Contains(got.LastError, "secret-token-xyz") {
		t.Fatalf("permanent error: %d requests, %q", bad.count(), got.LastError)
	}

	// an unreachable receiver is retried maxAttempts times
	e.svc.maxAttempts = 3
	dead := httptest.NewServer(http.NotFoundHandler())
	url := dead.URL
	dead.Close()
	c3 := e.channel(store.ChannelWebhook, ChannelInput{AllowPrivate: yes(), Secrets: map[string]string{"url": url + "/tok"}})
	e.svc.handle(context.Background(), notify.Event{Type: notify.ScheduleFailed, ServerID: e.srv.ID})
	got = e.waitStatus(c3.ID, func(c *store.NotifyChannel) bool { return c.Failed == 1 })
	if !strings.Contains(got.LastError, "after 3 attempts") || strings.Contains(got.LastError, "/tok") {
		t.Fatalf("unreachable: %q", got.LastError)
	}
}

func TestCoalesceBursts(t *testing.T) {
	e := newEnv(t)
	e.svc.window = 300 * time.Millisecond
	r := newReceiver(t)
	e.channel(store.ChannelWebhook, ChannelInput{AllowPrivate: yes(), Events: []string{notify.ServerCrashed, notify.PlayerJoined},
		Secrets: map[string]string{"url": r.srv.URL}})
	ctx := context.Background()
	// a crash loop: 20 crashes in a burst
	for range 20 {
		e.svc.handle(ctx, notify.Event{Type: notify.ServerCrashed, ServerID: e.srv.ID})
	}
	// another type and another player are separate
	e.svc.handle(ctx, notify.Event{Type: notify.PlayerJoined, ServerID: e.srv.ID, Subject: "Alex", Key: "alex"})
	e.svc.handle(ctx, notify.Event{Type: notify.PlayerJoined, ServerID: e.srv.ID, Subject: "Steve", Key: "steve"})
	r.wait(t, 3)
	time.Sleep(100 * time.Millisecond)
	if n := r.count(); n != 3 {
		t.Fatalf("burst sent %d messages, want 3", n)
	}
	// the window ends: one summary for the 19 suppressed crashes
	bodies := r.wait(t, 4)
	var p WebhookPayload
	json.Unmarshal(bodies[3], &p)
	if p.Count != 19 || !strings.Contains(p.Title, "(19×)") || !strings.Contains(p.Body, "19 more times") {
		t.Fatalf("summary: %+v", p)
	}
	// quiet for a whole window: no more messages, and the next crash goes out at once
	time.Sleep(700 * time.Millisecond)
	if n := r.count(); n != 4 {
		t.Fatalf("after quiet window: %d", n)
	}
	e.svc.handle(ctx, notify.Event{Type: notify.ServerCrashed, ServerID: e.srv.ID})
	r.wait(t, 5)
}

func TestOnceEvents(t *testing.T) {
	e := newEnv(t)
	e.svc.window = 0
	r := newReceiver(t)
	e.channel(store.ChannelWebhook, ChannelInput{AllowPrivate: yes(), Secrets: map[string]string{"url": r.srv.URL}})
	for range 3 {
		e.svc.handle(context.Background(), notify.Event{Type: notify.UpdateAvailable, Subject: "Craterium 1.2.0", Key: "panel:1.2.0", Once: true})
	}
	e.svc.handle(context.Background(), notify.Event{Type: notify.UpdateAvailable, Subject: "Craterium 1.3.0", Key: "panel:1.3.0", Once: true})
	r.wait(t, 2)
	time.Sleep(50 * time.Millisecond)
	if r.count() != 2 {
		t.Fatalf("once events sent %d times", r.count())
	}
}

func TestPanelInboxVisibility(t *testing.T) {
	e := newEnv(t)
	e.svc.window = 0
	ctx := context.Background()
	admin := store.NewUser("alice", "Alice", store.RoleAdmin, "x")
	viewer := store.NewUser("victor", "Victor", store.RoleViewer, "x")
	// restricted to assigned servers: hears nothing until one is assigned
	outsider := store.NewUser("olga", "Olga", store.RoleOperator, "x")
	outsider.Restricted = true
	member := store.NewUser("mia", "Mia", store.RoleViewer, "x")
	member.Restricted = true
	for _, u := range []*store.User{admin, viewer, outsider, member} {
		if err := e.st.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.st.SetGrant(ctx, e.srv.ID, member.ID, []string{store.RightView}); err != nil {
		t.Fatal(err)
	}
	e.svc.seed(ctx)
	e.svc.seed(ctx) // once only
	list, _ := e.st.NotifyChannels(ctx)
	if len(list) != 1 || list[0].Type != store.ChannelPanel {
		t.Fatalf("seeded: %+v", list)
	}
	e.svc.handle(ctx, notify.Event{Type: notify.ServerCrashed, ServerID: e.srv.ID})
	e.svc.handle(ctx, notify.Event{Type: notify.SecurityNewLocation, Subject: "alice", Key: admin.ID})
	e.svc.handle(ctx, notify.Event{Type: notify.ServerStarted, ServerID: e.srv.ID}) // off by default
	waitInbox := func(u string, n int) []store.Notification {
		deadline := time.Now().Add(5 * time.Second)
		for {
			items, _ := e.st.Notifications(ctx, u, "", 50)
			if len(items) >= n || time.Now().After(deadline) {
				return items
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	a := waitInbox(admin.ID, 2)
	time.Sleep(50 * time.Millisecond)
	v := waitInbox(viewer.ID, 1)
	if len(a) != 2 || len(v) != 1 || v[0].Title != "Survival crashed" || v[0].Link != "/servers/"+e.srv.ID {
		t.Fatalf("admin %+v\nviewer %+v", a, v)
	}
	if m := waitInbox(member.ID, 1); len(m) != 1 {
		t.Fatalf("assigned restricted user: %+v", m)
	}
	if o, _ := e.st.Notifications(ctx, outsider.ID, "", 50); len(o) != 0 {
		t.Fatalf("unassigned restricted user got %+v", o)
	}
	if n, _ := e.st.UnreadNotifications(ctx, admin.ID); n != 2 {
		t.Fatalf("unread %d", n)
	}
	e.st.MarkNotificationsRead(ctx, admin.ID, []string{a[0].ID})
	if n, _ := e.st.UnreadNotifications(ctx, admin.ID); n != 1 {
		t.Fatalf("unread after one read %d", n)
	}
	e.st.MarkNotificationsRead(ctx, viewer.ID, nil)
	if n, _ := e.st.UnreadNotifications(ctx, admin.ID); n != 1 {
		t.Fatal("reading all of one user touched another")
	}
	// paging
	if p, _ := e.st.Notifications(ctx, admin.ID, a[0].ID, 50); len(p) != 1 || p[0].ID != a[1].ID {
		t.Fatalf("page after %s: %+v", a[0].ID, p)
	}
	// bounded per user
	for range 5 {
		e.st.AddNotifications(ctx, []string{viewer.ID}, store.Notification{Type: "x", Severity: "info", Title: "t", CreatedAt: time.Now()})
	}
	e.st.PurgeNotifications(ctx, time.Now().Add(-time.Hour), 3)
	if items, _ := e.st.Notifications(ctx, viewer.ID, "", 50); len(items) != 3 {
		t.Fatalf("purge kept %d", len(items))
	}
	e.st.PurgeNotifications(ctx, time.Now().Add(time.Hour), 3)
	if items, _ := e.st.Notifications(ctx, viewer.ID, "", 50); len(items) != 0 {
		t.Fatalf("age purge kept %d", len(items))
	}
}

func TestFailedLoginThreshold(t *testing.T) {
	e := newEnv(t)
	e.svc.window = 0
	e.svc.settings.LoginThreshold = 4
	r := newReceiver(t)
	e.channel(store.ChannelWebhook, ChannelInput{AllowPrivate: yes(), Secrets: map[string]string{"url": r.srv.URL}})
	for i := range 11 {
		e.svc.handle(context.Background(), notify.Event{Type: notify.LoginFailed, Subject: "user" + strconv.Itoa(i%2), Key: "203.0.113.0/24"})
	}
	var p WebhookPayload
	json.Unmarshal(r.wait(t, 1)[0], &p)
	time.Sleep(50 * time.Millisecond)
	if r.count() != 1 || p.Type != notify.SecurityFailedLogins || !strings.Contains(p.Body, "4 failed sign-ins") || !strings.Contains(p.Body, "user0, user1") {
		t.Fatalf("%d messages, %+v", r.count(), p)
	}
}

// ---- SSRF ----

func TestSSRFGuard(t *testing.T) {
	// literal private targets are refused when saving
	for _, u := range []string{"https://127.0.0.1/x", "https://10.0.0.5/", "https://[::1]/", "https://169.254.169.254/latest", "https://localhost/", "http://example.com/", "ftp://example.com/", "https://user:pw@example.com/"} {
		if err := CheckURL(u, false); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
	if err := CheckURL("http://192.168.1.10:8080/hook", true); err != nil {
		t.Errorf("private allowed: %v", err)
	}
	if err := CheckURL("https://discord.com/api/webhooks/1/x", false); err != nil {
		t.Errorf("public: %v", err)
	}
	for _, ip := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.0.1", "169.254.169.254", "100.64.0.1", "::1", "fe80::1", "fd00::1", "::ffff:127.0.0.1", "0.0.0.0", "64:ff9b::a00:1"} {
		if !privateAddr(netip.MustParseAddr(ip)) {
			t.Errorf("%s not private", ip)
		}
	}
	for _, ip := range []string{"1.1.1.1", "2606:4700::1111", "8.8.8.8"} {
		if privateAddr(netip.MustParseAddr(ip)) {
			t.Errorf("%s private", ip)
		}
	}

	// at send time: a host name that resolves to loopback is refused after DNS
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer ts.Close()
	roots := ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	port := ts.URL[strings.LastIndex(ts.URL, ":")+1:]
	g := guard{roots: roots}
	err := postJSON(context.Background(), g.client(5*time.Second), "https://localhost:"+port+"/hook", []byte("{}"), nil)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("localhost reached: %v", err)
	}
	var se *sendError
	if !errors.As(err, &se) || !se.permanent {
		t.Fatalf("blocked target should not be retried: %#v", err)
	}
	// with private targets allowed it goes through
	if err := postJSON(context.Background(), guard{allowPrivate: true, roots: roots}.client(5*time.Second), ts.URL, []byte("{}"), nil); err != nil {
		t.Fatalf("allowed private: %v", err)
	}
}

func TestSSRFRedirectToPrivate(t *testing.T) {
	// "inside" listens on 127.0.0.2 and plays the private target; 127.0.0.1
	// plays a public receiver that redirects there
	ln, err := net.Listen("tcp", "127.0.0.2:0")
	if err != nil {
		t.Skip("cannot listen on 127.0.0.2:", err)
	}
	var hit atomic.Bool
	inside := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit.Store(true) }))
	inside.Listener.Close()
	inside.Listener = ln
	inside.StartTLS()
	defer inside.Close()
	outside := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, inside.URL+"/metadata", http.StatusTemporaryRedirect)
	}))
	defer outside.Close()
	g := guard{
		roots:   outside.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs,
		private: func(ip netip.Addr) bool { return ip == netip.MustParseAddr("127.0.0.2") },
	}
	err = postJSON(context.Background(), g.client(5*time.Second), outside.URL, []byte("{}"), nil)
	if !errors.Is(err, ErrBlocked) || hit.Load() {
		t.Fatalf("redirect to a private address: err %v, reached %v", err, hit.Load())
	}
	// a redirect from https to plain http is refused as well
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit.Store(true) }))
	defer plain.Close()
	down := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL, http.StatusFound)
	}))
	defer down.Close()
	g.private = func(netip.Addr) bool { return false }
	if err := postJSON(context.Background(), g.client(5*time.Second), down.URL, []byte("{}"), nil); err == nil || hit.Load() {
		t.Fatalf("https → http redirect followed: %v", err)
	}
}

// ---- email ----

// fakeSMTP is a tiny SMTP server: EHLO, optional STARTTLS, AUTH PLAIN, MAIL,
// RCPT, DATA, QUIT.
type fakeSMTP struct {
	addr     string
	tls      *tls.Config
	implicit bool
	mu       sync.Mutex
	auth     string
	from     string
	rcpt     []string
	data     string
	tlsUsed  bool
}

func startSMTP(t *testing.T, cfg *tls.Config, implicit bool) *fakeSMTP {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	f := &fakeSMTP{addr: ln.Addr().String(), tls: cfg, implicit: implicit}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeSMTP) serve(c net.Conn) {
	defer c.Close()
	if f.implicit {
		tc := tls.Server(c, f.tls)
		if tc.Handshake() != nil {
			return
		}
		c = tc
		f.mu.Lock()
		f.tlsUsed = true
		f.mu.Unlock()
	}
	r := bufio.NewReader(c)
	say := func(s string) { io.WriteString(c, s+"\r\n") }
	say("220 fake ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		cmd := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		f.mu.Lock()
		switch cmd {
		case "EHLO", "HELO":
			if f.tls != nil && !f.implicit && !f.tlsUsed {
				say("250-fake\r\n250-AUTH PLAIN\r\n250 STARTTLS")
			} else {
				say("250-fake\r\n250 AUTH PLAIN")
			}
		case "STARTTLS":
			say("220 go ahead")
			tc := tls.Server(c, f.tls)
			if tc.Handshake() != nil {
				f.mu.Unlock()
				return
			}
			c, r, f.tlsUsed = tc, bufio.NewReader(tc), true
		case "AUTH":
			parts := strings.Fields(line)
			b, _ := base64.StdEncoding.DecodeString(parts[len(parts)-1])
			f.auth = string(b)
			say("235 ok")
		case "MAIL":
			f.from = line
			say("250 ok")
		case "RCPT":
			f.rcpt = append(f.rcpt, line)
			say("250 ok")
		case "DATA":
			say("354 go")
			var sb strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil || l == ".\r\n" {
					break
				}
				sb.WriteString(l)
			}
			f.data = sb.String()
			say("250 queued")
		case "QUIT":
			say("221 bye")
			f.mu.Unlock()
			return
		default:
			say("502 no")
		}
		f.mu.Unlock()
	}
}

func testTLS(t *testing.T) (*tls.Config, *x509.CertPool) {
	ts := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(ts.Close)
	return &tls.Config{Certificates: ts.TLS.Certificates}, ts.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
}

func TestEmail(t *testing.T) {
	cfg, roots := testTLS(t)
	for _, mode := range []string{SMTPStartTLS, SMTPTLS, SMTPNone} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t)
			e.svc.roots = roots
			var srv *fakeSMTP
			switch mode {
			case SMTPStartTLS:
				srv = startSMTP(t, cfg, false)
			case SMTPTLS:
				srv = startSMTP(t, cfg, true)
			default:
				srv = startSMTP(t, nil, false)
			}
			host, port, _ := net.SplitHostPort(srv.addr)
			c := e.channel(store.ChannelEmail, ChannelInput{AllowPrivate: yes(),
				Config: map[string]string{"host": host, "port": port, "security": mode, "username": "mailer",
					"from": "Craterium <panel@example.com>", "to": "ops@example.com, Bob <bob@example.com>"},
				Secrets: map[string]string{"password": "hunter2"}})
			if err := e.svc.Test(context.Background(), c.ID, "Alice"); err != nil {
				t.Fatalf("send: %v", err)
			}
			srv.mu.Lock()
			defer srv.mu.Unlock()
			if srv.auth != "\x00mailer\x00hunter2" || !strings.Contains(srv.from, "<panel@example.com>") || len(srv.rcpt) != 2 {
				t.Fatalf("auth %q from %q rcpt %v", srv.auth, srv.from, srv.rcpt)
			}
			if mode != SMTPNone && !srv.tlsUsed {
				t.Fatal("TLS not used")
			}
			if !strings.Contains(srv.data, "Subject: [Test panel] Test notification") || !strings.Contains(srv.data, "This is a test from Alice") {
				t.Fatalf("mail:\n%s", srv.data)
			}
		})
	}

	// STARTTLS required but not offered: refused, the password is not sent
	e := newEnv(t)
	srv := startSMTP(t, nil, false)
	host, port, _ := net.SplitHostPort(srv.addr)
	c := e.channel(store.ChannelEmail, ChannelInput{AllowPrivate: yes(),
		Config:  map[string]string{"host": host, "port": port, "security": SMTPStartTLS, "username": "u", "from": "a@example.com", "to": "b@example.com"},
		Secrets: map[string]string{"password": "pw"}})
	if err := e.svc.Test(context.Background(), c.ID, "x"); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("no STARTTLS: %v", err)
	}
	if srv.auth != "" {
		t.Fatal("password sent without TLS")
	}
	// SMTP to a private address needs the channel's permission
	in := ChannelInput{Type: store.ChannelEmail, Name: new(string), Config: map[string]string{"host": "127.0.0.1", "from": "a@example.com", "to": "b@example.com"}}
	*in.Name = "mail"
	if err := Apply(&store.NotifyChannel{}, in); err == nil {
		t.Fatal("private SMTP host accepted")
	}
	in.Config["host"], in.Config["security"] = "smtp.example.com", SMTPNone
	if err := Apply(&store.NotifyChannel{}, in); err == nil {
		t.Fatal("unencrypted SMTP to a public host accepted")
	}
}

func TestSecretsKeptAndMasked(t *testing.T) {
	c := &store.NotifyChannel{}
	name := "Discord"
	if err := Apply(c, ChannelInput{Type: store.ChannelDiscord, Name: &name, Secrets: map[string]string{"url": "https://discord.com/api/webhooks/1/TOKEN"}}); err != nil {
		t.Fatal(err)
	}
	c.ID = "x"
	// an edit without the secret keeps it
	if err := Apply(c, ChannelInput{Events: []string{notify.ServerCrashed}, Secrets: map[string]string{"url": ""}}); err != nil || c.Secrets["url"] == "" {
		t.Fatalf("secret lost: %v %+v", err, c.Secrets)
	}
	b, _ := json.Marshal(View(c))
	if strings.Contains(string(b), "TOKEN") || !strings.Contains(string(b), `"hint":"https://discord.com/…"`) {
		t.Fatalf("view: %s", b)
	}
	if err := Apply(c, ChannelInput{Type: store.ChannelWebhook}); err == nil {
		t.Fatal("type change accepted")
	}
	if err := Apply(c, ChannelInput{Events: []string{"nope"}}); err == nil {
		t.Fatal("unknown event accepted")
	}
	if err := Apply(c, ChannelInput{Secrets: map[string]string{"hmac": "x"}}); err == nil {
		t.Fatal("secret of another type accepted")
	}
}

func TestPushover(t *testing.T) {
	e := newEnv(t)
	r := newReceiver(t)
	old := pushoverAPI
	pushoverAPI = r.srv.URL + "/1/messages.json"
	t.Cleanup(func() { pushoverAPI = old })
	token, user := strings.Repeat("a", 30), strings.Repeat("u", 30)

	c := &store.NotifyChannel{}
	if err := Apply(c, ChannelInput{Type: store.ChannelPushover, Name: ptr("p"), Secrets: map[string]string{"token": "short", "user": user}}); err == nil {
		t.Fatal("a short token was accepted")
	}
	if err := Apply(&store.NotifyChannel{}, ChannelInput{Type: store.ChannelPushover, Name: ptr("p"), Config: map[string]string{"device": "phone,bad device"},
		Secrets: map[string]string{"token": token, "user": user}}); err == nil {
		t.Fatal("a bad device was accepted")
	}

	e.channel(store.ChannelPushover, ChannelInput{AllowPrivate: yes(), Config: map[string]string{"device": "phone"},
		Secrets: map[string]string{"token": token, "user": user}})
	e.svc.handle(context.Background(), notify.Event{Type: notify.NodeDiskLow, NodeID: e.srv.NodeID, Message: "95% full"})
	var p struct {
		Token, User, Title, Message, Device string
		Priority                            int
		Timestamp                           int64
	}
	if err := json.Unmarshal(r.wait(t, 1)[0], &p); err != nil {
		t.Fatal(err)
	}
	if p.Token != token || p.User != user || p.Device != "phone" || p.Title != "Disk almost full on local" || p.Message != "95% full" || p.Priority != 0 || p.Timestamp == 0 {
		t.Fatalf("pushover payload: %+v", p)
	}
}
func ptr[T any](v T) *T { return &v }
