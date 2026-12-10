package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
)

func TestSecretsIn(t *testing.T) {
	req := func(role string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		ctx := context.WithValue(r.Context(), ctxSession, &store.Session{})
		return r.WithContext(context.WithValue(ctx, ctxUser, &store.User{Role: role}))
	}
	cases := []struct {
		path string
		hide bool
	}{
		{"plugins/floodgate/key.pem", true},
		{"/plugins/floodgate/key.pem", true},
		{"Plugins/Floodgate/KEY.pem", true},
		{"plugins/floodgate/../floodgate/key.pem", true},
		{"config/floodgate/key.pem", true},
		{"plugins/floodgate", true},
		{"plugins", true},
		{"config", true},
		{"", true},
		{"/", true},
		{"plugins/floodgate/config.yml", false},
		{"plugins/other", false},
		{"world", false},
		{"server.properties", false},
		{"plugins/floodgatex/key.pem", false},
	}
	for _, role := range []string{store.RoleViewer, store.RoleOperator} {
		for _, c := range cases {
			if got := len(secretsIn(req(role), c.path)) > 0; got != c.hide {
				t.Errorf("%s %q: hidden=%v, want %v", role, c.path, got, c.hide)
			}
		}
	}
	for _, c := range cases {
		if len(secretsIn(req(store.RoleAdmin), c.path)) > 0 {
			t.Errorf("admin %q: hidden", c.path)
		}
	}
}

func TestFloodgateKeyAdminOnly(t *testing.T) {
	fp := newFilesPanel(t)
	// even with every file right the Floodgate key stays with admins
	fp.grantViewer(t, store.RightFilesRead, store.RightSecrets)
	base := "/api/v1/servers/" + fp.id
	status := func(c *testPanel, url string) int {
		res := c.raw("GET", base+url, "", nil)
		res.Body.Close()
		return res.StatusCode
	}
	// without a key the plugins folder downloads as before
	if got := status(fp.viewer, "/files/download?path=plugins"); got != 200 {
		t.Fatalf("viewer zip without key: %d", got)
	}
	key := filepath.Join(fp.dir, "plugins", "floodgate", "key.pem")
	os.MkdirAll(filepath.Dir(key), 0o755)
	os.WriteFile(key, []byte("0123456789abcdef"), 0o600)
	for _, u := range []string{
		"/files/content?path=plugins/floodgate/key.pem",
		"/files/download?path=plugins/floodgate/key.pem",
		"/files/download?path=plugins",
		"/files/download?path=plugins/floodgate",
		"/files/download?path=" + url.QueryEscape("/"),
		"/files/download?path=server.properties&path=plugins",
	} {
		if got := status(fp.viewer, u); got != 403 {
			t.Errorf("viewer %s: %d, want 403", u, got)
		}
		if got := status(fp.admin, u); got != 200 {
			t.Errorf("admin %s: %d, want 200", u, got)
		}
	}
	// other files in the same folder stay readable
	os.WriteFile(filepath.Join(fp.dir, "plugins", "floodgate", "config.yml"), []byte("username-prefix: .\n"), 0o644)
	if got := status(fp.viewer, "/files/content?path=plugins/floodgate/config.yml"); got != 200 {
		t.Errorf("viewer config.yml: %d", got)
	}
}
