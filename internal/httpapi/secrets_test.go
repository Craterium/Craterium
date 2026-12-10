package httpapi

import (
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
)

func TestSecretKeyName(t *testing.T) {
	for k, want := range map[string]bool{
		"password": true, "db-password": true, "dbPassword": true, "mysql.pass": true, "rcon.password": true,
		"bot-token": true, "BotToken": true, "api_key": true, "apiKey": true, "API_KEY": true, "webhook-url": true,
		"private-key": true, "client_secret": true, "jdbcUrl": true,
		"bypass": false, "bypass-permission": false, "compass": false, "passenger-limit": false,
		"max-players": false, "key": false, "tokens-per-second": false, "motd": false, "username": false,
	} {
		if got := secretKeyName(k); got != want {
			t.Errorf("%q: %v, want %v", k, got, want)
		}
	}
}

func TestMaskSecrets(t *testing.T) {
	in := strings.Join([]string{
		"rcon.password=hunter2",
		"motd=Hello",
		"database:",
		"  password: 'hunter2'",
		"  username: steve",
		"  url: mysql://steve:hunter2@db:3306/mc",
		"  bypass: true",
		"  token: \"abc\",",
		"  password: \"\"",
		"  secret: |",
		"# password: hunter2",
		"enable-rcon=false\r",
	}, "\n")
	want := strings.Join([]string{
		"rcon.password=********",
		"motd=Hello",
		"database:",
		"  password: '********'",
		"  username: steve",
		"  url: mysql://steve:********@db:3306/mc",
		"  bypass: true",
		"  token: \"********\",",
		"  password: \"\"",
		"  secret: |",
		"# password: hunter2",
		"enable-rcon=false\r",
	}, "\n")
	got, masked := maskSecrets(in)
	if got != want || !masked {
		t.Errorf("masked=%v\n%s\nwant\n%s", masked, got, want)
	}
	if _, masked := maskSecrets("motd=Hello\n"); masked {
		t.Error("masked a file without secrets")
	}
}

func TestIsSecretFile(t *testing.T) {
	pats := append(append([]string{}, builtinSecretFiles...), parseSecretPatterns("# mine\nplugins/LuckPerms/*.yml\n\nbad[\n../x\n")...)
	for p, want := range map[string]bool{
		"forwarding.secret": true, "/config/Forwarding.SECRET": true, "plugins/x/key.pem": true, ".env": true,
		"plugins/DiscordSRV/config.yml": true, "plugins/luckperms/config.yml": true, "plugins/LuckPerms/sub/config.yml": false,
		"server.properties": false, "plugins/Essentials/config.yml": false, "/": false,
	} {
		if got := isSecretFile(p, pats); got != want {
			t.Errorf("%q: %v, want %v", p, got, want)
		}
	}
	if len(pats) != len(builtinSecretFiles)+1 {
		t.Errorf("invalid patterns kept: %v", pats[len(builtinSecretFiles):])
	}
}

// Without the secrets right, secret files are hidden and refused, values in
// config files are masked, folders and backups cannot be downloaded.
func TestSecretFiles(t *testing.T) {
	fp := newFilesPanel(t)
	fp.grantViewer(t, store.RightFilesRead)
	base := "/api/v1/servers/" + fp.id
	write := func(p, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(fp.dir, p)), 0o755)
		os.WriteFile(filepath.Join(fp.dir, p), []byte(s), 0o644)
	}
	write("forwarding.secret", "s3cr3t")
	write("plugins/AuthMe/config.yml", "DataSource:\n  mySQLPassword: 'hunter2'\n  mySQLUsername: steve\n")

	listed := func(c *testPanel) map[string]bool {
		var l struct{ Entries []struct{ Name string } }
		if code := c.do("GET", base+"/files?path=/", nil, &l); code != 200 {
			t.Fatalf("list: %d", code)
		}
		m := map[string]bool{}
		for _, e := range l.Entries {
			m[e.Name] = true
		}
		return m
	}
	if l := listed(fp.viewer); l["forwarding.secret"] || !l["server.properties"] {
		t.Errorf("viewer list: %v", l)
	}
	if l := listed(fp.admin); !l["forwarding.secret"] {
		t.Errorf("admin list: %v", l)
	}
	if c := fp.viewer.do("GET", base+"/files/content?path=forwarding.secret", nil, nil); c != 403 {
		t.Errorf("viewer reads the secret: %d", c)
	}
	var f struct {
		Content  string
		Masked   bool
		CanWrite bool `json:"can_write"`
	}
	if c := fp.viewer.do("GET", base+"/files/content?path="+url.QueryEscape("plugins/AuthMe/config.yml"), nil, &f); c != 200 ||
		strings.Contains(f.Content, "hunter2") || !strings.Contains(f.Content, "steve") || !f.Masked || f.CanWrite {
		t.Errorf("viewer reads masked: %d %+v", c, f)
	}
	res := fp.viewer.raw("GET", base+"/files/download?path="+url.QueryEscape("plugins/AuthMe/config.yml"), "", nil)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || strings.Contains(string(body), "hunter2") || !strings.Contains(string(body), "steve") {
		t.Errorf("viewer download: %d %q", res.StatusCode, body)
	}
	for _, u := range []string{"/files/download?path=forwarding.secret", "/files/download?path=plugins"} {
		res := fp.viewer.raw("GET", base+u, "", nil)
		res.Body.Close()
		if res.StatusCode != 403 {
			t.Errorf("viewer %s: %d", u, res.StatusCode)
		}
	}
	var sr struct{ Entries []struct{ Path string } }
	fp.viewer.do("GET", base+"/files/search?q=secret", nil, &sr)
	if len(sr.Entries) != 0 {
		t.Errorf("search shows secrets: %+v", sr.Entries)
	}

	// an admin's own pattern
	if c := fp.admin.do("PUT", "/api/v1/settings/secret-files", map[string]string{"patterns": "plugins/authme/*.yml"}, nil); c != 200 {
		t.Fatalf("set patterns: %d", c)
	}
	if c := fp.viewer.do("GET", base+"/files/content?path="+url.QueryEscape("plugins/AuthMe/config.yml"), nil, nil); c != 403 {
		t.Errorf("admin pattern not applied: %d", c)
	}
	if c := fp.admin.do("PUT", "/api/v1/settings/secret-files", map[string]string{"patterns": "../x"}, nil); c != 422 {
		t.Errorf("bad pattern: %d", c)
	}
	if c := fp.viewer.do("PUT", "/api/v1/settings/secret-files", map[string]string{"patterns": ""}, nil); c != 403 {
		t.Errorf("viewer sets patterns: %d", c)
	}

	// with the right, everything as it is
	fp.grantViewer(t, store.RightFilesRead, store.RightSecrets)
	if c := fp.viewer.do("GET", base+"/files/content?path="+url.QueryEscape("plugins/AuthMe/config.yml"), nil, &f); c != 200 || !strings.Contains(f.Content, "hunter2") {
		t.Errorf("with secrets: %d %+v", c, f)
	}
}

// The resources right lets a non-admin change RAM, and nothing else.
func TestResourcesRight(t *testing.T) {
	fp := newFilesPanel(t)
	base := "/api/v1/servers/" + fp.id
	if c := fp.viewer.do("PATCH", base, map[string]any{"memory_mb": 2048}, nil); c != 403 {
		t.Fatalf("viewer without resources: %d", c)
	}
	fp.grantViewer(t, store.RightResources)
	if c := fp.viewer.do("PATCH", base, map[string]any{"memory_mb": 2048}, nil); c != 200 {
		t.Fatalf("viewer with resources: %d", c)
	}
	if c := fp.viewer.do("PATCH", base, map[string]any{"memory_mb": 2048, "name": "Mine"}, nil); c != 403 {
		t.Errorf("resources renames: %d", c)
	}
	if c := fp.viewer.do("PATCH", base, map[string]any{"java_extra": "-Dx"}, nil); c != 403 {
		t.Errorf("resources sets java: %d", c)
	}
}
