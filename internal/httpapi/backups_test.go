package httpapi

import (
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/pkg/backupfs"
)

type apiBackup struct {
	ID, Kind, Status, Note, Error string
	Size                          int64
	Storage                       []string
}

type backupList struct {
	Backups   []apiBackup
	Operation *struct{ Kind, Step string }
	Ignore    string
}

func (fp *filesPanel) waitBackups(t *testing.T) backupList {
	t.Helper()
	var l backupList
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if c := fp.viewer.do("GET", "/api/v1/servers/"+fp.id+"/backups", nil, &l); c != 200 {
			t.Fatalf("list: %d", c)
		}
		// the lock is released just before the row is marked done
		running := false
		for _, b := range l.Backups {
			running = running || b.Status == "running"
		}
		if l.Operation == nil && !running {
			return l
		}
	}
	t.Fatal("the backup task did not finish")
	return l
}

func TestBackupsAPI(t *testing.T) {
	fp := newFilesPanel(t)
	base := "/api/v1/servers/" + fp.id + "/backups"

	// an operator: takes, downloads and restores, but does not delete
	if c := fp.admin.do("POST", "/api/v1/users", map[string]string{
		"username": "olga", "display_name": "Olga", "role": "operator", "password": "a third good password",
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create operator: %d", c)
	}
	op := newClientLike(fp.admin)
	if c := op.do("POST", "/api/v1/auth/login", map[string]string{"username": "olga", "password": "a third good password"}, nil); c != 200 {
		t.Fatalf("operator login: %d", c)
	}

	if c := fp.viewer.do("POST", base, map[string]string{}, nil); c != 403 {
		t.Errorf("viewer create: %d", c)
	}
	if c := op.do("POST", base, map[string]string{"note": "two\nlines"}, nil); c != 422 {
		t.Errorf("bad note: %d", c)
	}
	var b apiBackup
	if c := op.do("POST", base, map[string]string{"note": "before the update"}, &b); c != 202 || b.Status != "running" {
		t.Fatalf("create: %d %+v", c, b)
	}
	l := fp.waitBackups(t)
	if len(l.Backups) != 1 || l.Backups[0].Status != "done" || l.Backups[0].Note != "before the update" ||
		l.Backups[0].Size == 0 || len(l.Backups[0].Storage) != 1 || l.Backups[0].Storage[0] != "local" {
		t.Fatalf("after create: %+v", l.Backups)
	}

	// the note: editable by operators, one line, trimmed
	if c := fp.viewer.do("PATCH", base+"/"+b.ID, map[string]string{"note": "x"}, nil); c != 403 {
		t.Errorf("viewer note: %d", c)
	}
	if c := op.do("PATCH", base+"/"+b.ID, map[string]string{"note": "a\nb"}, nil); c != 422 {
		t.Errorf("two-line note: %d", c)
	}
	if c := op.do("PATCH", base+"/"+b.ID, map[string]string{"note": strings.Repeat("x", 201)}, nil); c != 422 {
		t.Errorf("long note: %d", c)
	}
	if c := op.do("PATCH", base+"/"+b.ID, map[string]any{}, nil); c != 422 {
		t.Errorf("empty patch: %d", c)
	}
	var nb apiBackup
	if c := op.do("PATCH", base+"/"+b.ID, map[string]string{"note": "  before 1.21.11  "}, &nb); c != 200 || nb.Note != "before 1.21.11" {
		t.Fatalf("note: %d %+v", c, nb)
	}
	if l := fp.waitBackups(t); l.Backups[0].Note != "before 1.21.11" {
		t.Errorf("note not stored: %+v", l.Backups[0])
	}
	if c := op.do("PATCH", "/api/v1/servers/nope/backups/"+b.ID, map[string]string{"note": "x"}, nil); c != 404 {
		t.Errorf("note on another server: %d", c)
	}
	if c := op.do("PATCH", base+"/"+b.ID, map[string]string{"note": "before the update"}, nil); c != 200 {
		t.Errorf("note back: %d", c)
	}

	// download: viewers no, operators yes, a valid archive without .craterium
	if c := fp.viewer.do("GET", base+"/"+b.ID+"/download", nil, nil); c != 403 {
		t.Errorf("viewer download: %d", c)
	}
	res := op.raw("GET", base+"/"+b.ID+"/download", "", nil)
	if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Disposition"), `filename=Survival-`) ||
		res.Header.Get("Content-Type") != "application/zstd" {
		t.Fatalf("download: %d %v", res.StatusCode, res.Header)
	}
	check := t.TempDir()
	if _, err := backupfs.Extract(res.Body, check); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if _, err := os.Stat(filepath.Join(check, "server.properties")); err != nil {
		t.Error("server.properties missing from the download")
	}
	if _, err := os.Stat(filepath.Join(check, ".craterium")); err == nil {
		t.Error(".craterium in the download")
	}
	if c := op.do("GET", "/api/v1/servers/nope/backups/"+b.ID+"/download", nil, nil); c != 404 {
		t.Errorf("other server: %d", c)
	}

	// restore: the changed file comes back, a safety backup appears
	os.WriteFile(filepath.Join(fp.dir, "server.properties"), []byte("motd=changed\n"), 0o644)
	var rr struct {
		SafetyNote string `json:"safety_note"`
	}
	if c := fp.viewer.do("POST", base+"/"+b.ID+"/restore", nil, nil); c != 403 {
		t.Errorf("viewer restore: %d", c)
	}
	if c := op.do("POST", base+"/"+b.ID+"/restore", nil, &rr); c != 202 || !strings.HasPrefix(rr.SafetyNote, "Before restoring") {
		t.Fatalf("restore: %d %+v", c, rr)
	}
	l = fp.waitBackups(t)
	if got, _ := os.ReadFile(filepath.Join(fp.dir, "server.properties")); !strings.Contains(string(got), "motd=A Minecraft Server") {
		t.Errorf("after restore: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(fp.dir, ".craterium/console.log")); string(got) != "secret log" {
		t.Errorf(".craterium after restore: %q", got)
	}
	if len(l.Backups) != 2 || l.Backups[0].Kind != "safety" || l.Backups[0].Note != rr.SafetyNote {
		t.Errorf("safety backup: %+v", l.Backups)
	}

	// ignore list
	if c := op.do("PUT", base+"/options", map[string]string{"ignore": "!nope"}, nil); c != 422 {
		t.Errorf("bad ignore: %d", c)
	}
	if c := op.do("PUT", base+"/options", map[string]string{"ignore": "logs/\n*.tmp"}, nil); c != 200 {
		t.Errorf("ignore: %d", c)
	}

	// delete: admins only
	if c := op.do("DELETE", base+"/"+b.ID, nil, nil); c != 403 {
		t.Errorf("operator delete: %d", c)
	}
	if c := fp.admin.do("DELETE", base+"/"+b.ID, nil, nil); c != 204 {
		t.Errorf("admin delete: %d", c)
	}
	l = fp.waitBackups(t)
	if len(l.Backups) != 1 || l.Ignore != "logs/\n*.tmp" {
		t.Errorf("after delete: %+v", l)
	}
}

// newClientLike returns a fresh signed-out client for the same panel.
func newClientLike(p *testPanel) *testPanel {
	jar, _ := cookiejar.New(nil)
	return &testPanel{t: p.t, url: p.url, code: p.code, c: &http.Client{Jar: jar}}
}

func TestSchedulesAPI(t *testing.T) {
	fp := newFilesPanel(t)
	base := "/api/v1/servers/" + fp.id + "/schedules"
	type sched struct {
		ID, Kind, Cron, Payload, Name string
		Keep                          int
		WarnSeconds                   int `json:"warn_seconds"`
		Enabled                       bool
		NextRun                       *time.Time `json:"next_run"`
	}
	for _, bad := range []map[string]any{
		{"kind": "backup", "cron": "61 * * * *"},
		{"kind": "reboot", "cron": "@daily"},
		{"kind": "command", "cron": "@daily", "payload": "# only a comment"},
		{"kind": "restart", "cron": "@daily", "warn_seconds": 99999},
		{"kind": "backup", "cron": "@daily", "keep": -1},
	} {
		if c := fp.admin.do("POST", base, bad, nil); c != 422 {
			t.Errorf("POST %v: %d, want 422", bad, c)
		}
	}
	if c := fp.viewer.do("POST", base, map[string]any{"kind": "backup", "cron": "@daily"}, nil); c != 403 {
		t.Errorf("viewer create: %d", c)
	}
	var s sched
	if c := fp.admin.do("POST", base, map[string]any{"kind": "backup", "cron": "0  4 * * *", "keep": 7, "name": "Nightly", "payload": "ignored"}, &s); c != 201 {
		t.Fatalf("create: %d", c)
	}
	if s.Cron != "0 4 * * *" || s.Keep != 7 || s.Payload != "" || !s.Enabled || s.NextRun == nil || s.NextRun.Minute() != 0 {
		t.Errorf("created %+v", s)
	}
	// disabling clears the next run, a partial update keeps the rest
	if c := fp.admin.do("PATCH", base+"/"+s.ID, map[string]any{"enabled": false}, &s); c != 200 || s.NextRun != nil || s.Keep != 7 {
		t.Errorf("disable: %+v", s)
	}
	var list struct {
		Schedules []sched
		Timezone  string
	}
	if c := fp.viewer.do("GET", base, nil, &list); c != 200 || len(list.Schedules) != 1 || list.Timezone == "" {
		t.Errorf("list: %+v", list)
	}

	// run now: a backup appears
	if c := fp.admin.do("POST", base+"/"+s.ID+"/run", nil, nil); c != 202 {
		t.Fatalf("run: %d", c)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if l := fp.waitBackups(t); len(l.Backups) == 1 && l.Backups[0].Kind == "scheduled" && l.Backups[0].Status == "done" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("scheduled backup did not appear")
		}
		time.Sleep(20 * time.Millisecond)
	}

	var prev struct {
		OK    bool
		Next  []time.Time
		Error string
	}
	if c := fp.viewer.do("GET", "/api/v1/schedules/preview?cron=*/15+*+*+*+*", nil, &prev); c != 200 || !prev.OK || len(prev.Next) != 3 {
		t.Errorf("preview: %+v", prev)
	}
	fp.viewer.do("GET", "/api/v1/schedules/preview?cron=nope", nil, &prev)
	if prev.OK || prev.Error == "" {
		t.Errorf("bad preview: %+v", prev)
	}

	if c := fp.admin.do("DELETE", base+"/"+s.ID, nil, nil); c != 204 {
		t.Errorf("delete: %d", c)
	}
	if c := fp.admin.do("DELETE", base+"/"+s.ID, nil, nil); c != 404 {
		t.Errorf("delete again: %d", c)
	}
}

func TestBackupSettingsAPI(t *testing.T) {
	fp := newFilesPanel(t)
	type settings struct {
		MaxPerServer int    `json:"max_per_server"`
		Timezone     string `json:"timezone"`
		S3           struct {
			Enabled   bool
			Bucket    string
			SecretSet bool   `json:"secret_set"`
			SecretKey string `json:"secret_key"`
			PathStyle bool   `json:"path_style"`
		}
	}
	if c := fp.viewer.do("GET", "/api/v1/settings/backups", nil, nil); c != 403 {
		t.Errorf("viewer: %d", c)
	}
	s3 := map[string]any{"enabled": true, "endpoint": "http://127.0.0.1:1", "bucket": "mc-backups", "access_key": "AK", "secret_key": "SK", "path_style": true, "keep_local": true}
	for _, bad := range []map[string]any{
		{"max_per_server": -1},
		{"timezone": "Mars/Olympus"},
		{"s3": map[string]any{"enabled": true, "endpoint": "ftp://x", "bucket": "mc-backups", "access_key": "a", "secret_key": "b"}},
		{"s3": map[string]any{"enabled": true, "endpoint": "http://x", "bucket": "mc-backups", "access_key": "a"}},
	} {
		if c := fp.admin.do("PUT", "/api/v1/settings/backups", bad, nil); c != 422 {
			t.Errorf("PUT %v: %d", bad, c)
		}
	}
	var got settings
	if c := fp.admin.do("PUT", "/api/v1/settings/backups", map[string]any{"max_per_server": 10, "timezone": "Europe/Berlin", "s3": s3}, &got); c != 200 {
		t.Fatalf("PUT: %d", c)
	}
	if got.MaxPerServer != 10 || got.Timezone != "Europe/Berlin" || !got.S3.Enabled || !got.S3.SecretSet || got.S3.SecretKey != "" {
		t.Errorf("after PUT: %+v", got)
	}
	// an empty secret keeps the stored one
	s3["secret_key"] = ""
	if c := fp.admin.do("PUT", "/api/v1/settings/backups", map[string]any{"s3": s3}, &got); c != 200 || !got.S3.SecretSet {
		t.Errorf("keep secret: %d %+v", c, got)
	}
	var test struct {
		OK    bool
		Error string
	}
	if c := fp.admin.do("POST", "/api/v1/settings/backups/s3/test", s3, &test); c != 200 || test.OK || test.Error == "" {
		t.Errorf("test against nothing: %d %+v", c, test)
	}
	var list struct {
		Timezone string
	}
	fp.viewer.do("GET", "/api/v1/servers/"+fp.id+"/schedules", nil, &list)
	if list.Timezone != "Europe/Berlin" {
		t.Errorf("schedule time zone %q", list.Timezone)
	}
}
