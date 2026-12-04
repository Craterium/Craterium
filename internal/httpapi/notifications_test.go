package httpapi

import (
	"context"

	"github.com/Craterium/Craterium/internal/store"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/notifier"
	"github.com/Craterium/Craterium/internal/notify"
)

func notifyPanel(t *testing.T) (*filesPanel, *notify.Bus) {
	fp := newFilesPanel(t)
	bus := notify.NewBus(64)
	n := notifier.New(fp.st, bus, slog.New(slog.NewTextHandler(io.Discard, nil)))
	fp.srv.SetNotifier(n, bus)
	return fp, bus
}

type channelList struct {
	Channels []notifier.ChannelView `json:"channels"`
	Events   []notifier.EventInfo   `json:"events"`
}

func TestNotificationChannelsAPI(t *testing.T) {
	fp, _ := notifyPanel(t)
	var hits atomic.Int32
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(204) }))
	defer hook.Close()

	// a public receiver needs https; plain http to loopback only with private targets allowed
	var prob struct{ Detail string }
	if c := fp.admin.do("POST", "/api/v1/notifications/channels", map[string]any{
		"type": "webhook", "name": "Hook", "secrets": map[string]string{"url": hook.URL + "/in/SECRET-TOKEN"},
	}, &prob); c != 400 || !strings.Contains(prob.Detail, "https") {
		t.Fatalf("http without private targets: %d %q", c, prob.Detail)
	}
	if c := fp.admin.do("POST", "/api/v1/notifications/channels", map[string]any{
		"type": "webhook", "name": "Hook", "allow_private": false, "secrets": map[string]string{"url": "https://127.0.0.1/in"},
	}, &prob); c != 400 {
		t.Fatalf("private literal: %d %q", c, prob.Detail)
	}
	var ch notifier.ChannelView
	if c := fp.admin.do("POST", "/api/v1/notifications/channels", map[string]any{
		"type": "webhook", "name": "Hook", "allow_private": true,
		"secrets": map[string]string{"url": hook.URL + "/in/SECRET-TOKEN", "hmac": "a-long-signing-secret"},
	}, &ch); c != 201 || ch.ID == "" || !ch.Secrets["url"].Set || !ch.Secrets["hmac"].Set {
		t.Fatalf("create: %d %+v", c, ch)
	}
	// secrets never come back, in any answer
	for _, path := range []string{"/api/v1/notifications/channels"} {
		res := fp.admin.raw("GET", path, "", nil)
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if strings.Contains(string(b), "SECRET-TOKEN") || strings.Contains(string(b), "a-long-signing-secret") {
			t.Fatalf("secret in %s: %s", path, b)
		}
	}
	// an edit without secrets keeps them; the test goes out
	var upd notifier.ChannelView
	if c := fp.admin.do("PATCH", "/api/v1/notifications/channels/"+ch.ID, map[string]any{"name": "Renamed", "events": []string{"server.crashed"}}, &upd); c != 200 || upd.Name != "Renamed" || !upd.Secrets["url"].Set {
		t.Fatalf("update: %d %+v", c, upd)
	}
	var test struct {
		OK      bool                 `json:"ok"`
		Error   string               `json:"error"`
		Channel notifier.ChannelView `json:"channel"`
	}
	res := fp.admin.raw("POST", "/api/v1/notifications/channels/"+ch.ID+"/test", "application/json", strings.NewReader("{}"))
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if strings.Contains(string(b), "SECRET-TOKEN") {
		t.Fatalf("secret in test answer: %s", b)
	}
	if c := fp.admin.do("POST", "/api/v1/notifications/channels/"+ch.ID+"/test", map[string]any{}, &test); c != 200 || !test.OK || test.Channel.Sent != 2 || hits.Load() != 2 {
		t.Fatalf("test: %d %+v hits %d", c, test, hits.Load())
	}
	// a failing test shows its error, without the URL's token
	hook.Close()
	fp.admin.do("POST", "/api/v1/notifications/channels/"+ch.ID+"/test", map[string]any{}, &test)
	if test.OK || test.Error == "" || strings.Contains(test.Error, "SECRET-TOKEN") || test.Channel.LastError == "" {
		t.Fatalf("failing test: %+v", test)
	}

	var list channelList
	fp.admin.do("GET", "/api/v1/notifications/channels", nil, &list)
	if len(list.Channels) != 1 || len(list.Events) < 10 {
		t.Fatalf("list: %+v", list)
	}
	for _, a := range []string{"notify.channel.create", "notify.channel.update", "notify.channel.test"} {
		if e, _ := fp.st.RecentAudit(context.Background(), []string{a}, 5); len(e) == 0 || e[0].Target != ch.ID || strings.Contains(e[0].Detail, "SECRET") {
			t.Errorf("not audited: %s", a)
		}
	}
	// only one in-panel channel
	if c := fp.admin.do("POST", "/api/v1/notifications/channels", map[string]any{"type": "panel", "name": "Bell"}, nil); c != 201 {
		t.Fatalf("panel channel: %d", c)
	}
	if c := fp.admin.do("POST", "/api/v1/notifications/channels", map[string]any{"type": "panel", "name": "Bell 2"}, nil); c != 409 {
		t.Fatalf("second panel channel: %d", c)
	}
	if c := fp.admin.do("DELETE", "/api/v1/notifications/channels/"+ch.ID, nil, nil); c != 204 {
		t.Fatalf("delete: %d", c)
	}

	// settings
	var set notifier.Settings
	if c := fp.admin.do("PUT", "/api/v1/notifications/settings", notifier.Settings{CoalesceMinutes: 5, DiskPercent: 85, LoginThreshold: 3}, &set); c != 200 {
		t.Fatalf("settings: %d", c)
	}
	fp.admin.do("GET", "/api/v1/notifications/settings", nil, &set)
	if set.DiskPercent != 85 || set.LoginThreshold != 3 {
		t.Fatalf("settings: %+v", set)
	}
	if c := fp.admin.do("PUT", "/api/v1/notifications/settings", notifier.Settings{DiskPercent: 20}, nil); c != 400 {
		t.Fatalf("bad settings: %d", c)
	}
}

func TestNotificationRoles(t *testing.T) {
	fp, _ := notifyPanel(t)
	if c := fp.admin.do("POST", "/api/v1/users", map[string]string{
		"username": "olga", "display_name": "Olga", "role": "operator", "password": "a third good password",
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create operator: %d", c)
	}
	op := newClientLike(fp.admin)
	if c := op.do("POST", "/api/v1/auth/login", map[string]string{"username": "olga", "password": "a third good password"}, nil); c != 200 {
		t.Fatal("operator login")
	}
	for _, who := range []*testPanel{fp.viewer, op} {
		for _, c := range []struct{ method, path string }{
			{"GET", "/api/v1/notifications/channels"},
			{"POST", "/api/v1/notifications/channels"},
			{"PATCH", "/api/v1/notifications/channels/x"},
			{"DELETE", "/api/v1/notifications/channels/x"},
			{"POST", "/api/v1/notifications/channels/x/test"},
			{"GET", "/api/v1/notifications/settings"},
			{"PUT", "/api/v1/notifications/settings"},
		} {
			if got := who.do(c.method, c.path, map[string]any{}, nil); got != 403 {
				t.Errorf("%s %s: %d, want 403", c.method, c.path, got)
			}
		}
		if got := who.do("GET", "/api/v1/notifications", nil, nil); got != 200 {
			t.Errorf("inbox: %d", got)
		}
		if got := who.do("POST", "/api/v1/notifications/read", map[string]any{"all": true}, nil); got != 200 {
			t.Errorf("read all: %d", got)
		}
	}
}

func TestNotificationInboxAPI(t *testing.T) {
	fp, _ := notifyPanel(t)
	ctx := context.Background()
	users, _ := fp.st.ListUsers(ctx)
	var ids []string
	for _, u := range users {
		ids = append(ids, u.ID)
	}
	for _, title := range []string{"one", "two", "three"} {
		if err := fp.st.AddNotifications(ctx, ids, storeNotification(title)); err != nil {
			t.Fatal(err)
		}
	}
	var page struct {
		Items []struct {
			ID     string     `json:"id"`
			Title  string     `json:"title"`
			ReadAt *time.Time `json:"read_at"`
		} `json:"items"`
		Unread int  `json:"unread"`
		More   bool `json:"more"`
	}
	fp.viewer.do("GET", "/api/v1/notifications?limit=2", nil, &page)
	if len(page.Items) != 2 || page.Unread != 3 || !page.More {
		t.Fatalf("page: %+v", page)
	}
	var unread struct{ Unread int }
	fp.viewer.do("POST", "/api/v1/notifications/read", map[string]any{"ids": []string{page.Items[0].ID}}, &unread)
	if unread.Unread != 2 {
		t.Fatalf("after one: %+v", unread)
	}
	// someone else's id does nothing
	var adminPage struct {
		Items []struct{ ID string } `json:"items"`
	}
	fp.admin.do("GET", "/api/v1/notifications", nil, &adminPage)
	fp.viewer.do("POST", "/api/v1/notifications/read", map[string]any{"ids": []string{adminPage.Items[0].ID}}, &unread)
	fp.admin.do("GET", "/api/v1/notifications/unread", nil, &unread)
	if unread.Unread != 3 {
		t.Fatalf("admin unread changed by viewer: %+v", unread)
	}
	fp.viewer.do("POST", "/api/v1/notifications/read", map[string]any{"all": true}, &unread)
	if unread.Unread != 0 {
		t.Fatalf("after all: %+v", unread)
	}
	if c := fp.viewer.do("POST", "/api/v1/notifications/read", map[string]any{}, nil); c != 400 {
		t.Fatalf("empty read: %d", c)
	}
}

func TestSignInEvents(t *testing.T) {
	fp, bus := notifyPanel(t)
	drain := func() []notify.Event {
		var out []notify.Event
		for {
			select {
			case ev := <-bus.Events():
				out = append(out, ev)
			default:
				return out
			}
		}
	}
	drain()
	c := newClientLike(fp.admin)
	c.do("POST", "/api/v1/auth/login", map[string]string{"username": "victor", "password": "wrong password"}, nil)
	c.do("POST", "/api/v1/auth/login", map[string]string{"username": "nobody", "password": "wrong password"}, nil)
	got := drain()
	if len(got) != 2 || got[0].Type != notify.LoginFailed || got[0].Subject != "victor" || got[1].Subject != "nobody" || got[0].Key == "" {
		t.Fatalf("failed logins: %+v", got)
	}
	// same address as the earlier sign-in: nothing new
	if code := c.do("POST", "/api/v1/auth/login", map[string]string{"username": "victor", "password": "another good password"}, nil); code != 200 {
		t.Fatal(code)
	}
	if got := drain(); len(got) != 0 {
		t.Fatalf("known address: %+v", got)
	}
	// a user who signed in before, but only from elsewhere
	fp.admin.do("POST", "/api/v1/users", map[string]string{"username": "olga", "display_name": "Olga", "role": "operator", "password": "a third good password"}, nil)
	olga, err := fp.st.UserByUsername(context.Background(), "olga")
	if err != nil {
		t.Fatal(err)
	}
	fp.st.Audit(context.Background(), olga.ID, "login", "password", "198.51.100.0/24")
	drain()
	c.do("POST", "/api/v1/auth/login", map[string]string{"username": "olga", "password": "a third good password"}, nil)
	got = drain()
	if len(got) != 1 || got[0].Type != notify.SecurityNewLocation || got[0].Subject != "olga" || !strings.Contains(got[0].Message, "127.0.0.0/24") {
		t.Fatalf("new address: %+v", got)
	}
}

func storeNotification(title string) store.Notification {
	return store.Notification{Type: notify.ServerCrashed, Severity: "error", Title: title, CreatedAt: time.Now()}
}
