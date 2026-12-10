package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/store"
)

type backupFilesList struct {
	State   string
	Path    string
	Hidden  int
	Entries []struct {
		Name, Path, Type string
		Size             int64
	}
	SideFolder string `json:"side_folder"`
}

// browse lists a folder of a backup, waiting while its file list is read.
func (p *testPanel) browseBackup(t *testing.T, base, q string) (int, backupFilesList) {
	t.Helper()
	var l backupFilesList
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		l = backupFilesList{}
		c := p.do("GET", base+"/files"+q, nil, &l)
		if c != 202 {
			return c, l
		}
	}
	t.Fatal("the backup's file list was not read")
	return 0, l
}

func TestBackupFilesAPI(t *testing.T) {
	fp := newFilesPanel(t)
	write := func(p, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(fp.dir, p)), 0o755)
		os.WriteFile(filepath.Join(fp.dir, p), []byte(s), 0o644)
	}
	write("forwarding.secret", "s3cr3t")
	write("plugins/AuthMe/config.yml", "DataSource:\n  mySQLPassword: 'hunter2'\n  mySQLUsername: steve\n")
	write("plugins/floodgate/key.pem", "KEY")
	write("world/level.dat", "level one")
	write("world/data/raids.dat", "\x00\x01binary")

	var b apiBackup
	if c := fp.admin.do("POST", "/api/v1/servers/"+fp.id+"/backups", map[string]string{}, &b); c != 202 {
		t.Fatalf("backup: %d", c)
	}
	fp.waitBackups(t)
	base := "/api/v1/servers/" + fp.id + "/backups/" + b.ID

	// the backups right alone does not show files
	fp.grantViewer(t, store.RightBackups)
	if c := fp.viewer.do("GET", base+"/files", nil, nil); c != 403 {
		t.Fatalf("browse without files.read: %d", c)
	}
	fp.grantViewer(t, store.RightBackups, store.RightFilesRead)
	c, l := fp.viewer.browseBackup(t, base, "")
	if c != 200 || l.State != "ready" || l.Hidden != 1 || !strings.HasPrefix(l.SideFolder, "restored/") {
		t.Fatalf("browse: %d %+v", c, l)
	}
	for _, e := range l.Entries {
		if e.Name == "forwarding.secret" {
			t.Error("the secret file is listed")
		}
	}
	if c, l := fp.admin.browseBackup(t, base, ""); c != 200 || l.Hidden != 0 {
		t.Errorf("admin browse: %d %+v", c, l)
	}
	if c, l := fp.viewer.browseBackup(t, base, "?q=secret"); c != 200 || len(l.Entries) != 0 {
		t.Errorf("search shows the secret: %+v", l.Entries)
	}
	if c, _ := fp.viewer.browseBackup(t, base, "?path="+url.QueryEscape("../..")); c != 400 {
		t.Errorf("traversal: %d", c)
	}
	if c, _ := fp.viewer.browseBackup(t, base, "?path=nope"); c != 404 {
		t.Errorf("missing folder: %d", c)
	}

	// preview: masked without secrets, secret files and the Floodgate key refused
	var f struct {
		Content string
		Masked  bool
		Entry   struct{ Size int64 }
	}
	if c := fp.viewer.do("GET", base+"/files/content?path="+url.QueryEscape("plugins/AuthMe/config.yml"), nil, &f); c != 200 ||
		strings.Contains(f.Content, "hunter2") || !strings.Contains(f.Content, "steve") || !f.Masked {
		t.Errorf("masked preview: %d %+v", c, f)
	}
	for p, want := range map[string]int{"forwarding.secret": 403, "plugins/floodgate/key.pem": 403, "world/data/raids.dat": 422, "world": 409, "gone.txt": 404, "../x": 404, ".craterium/console.log": 400} {
		if c := fp.viewer.do("GET", base+"/files/content?path="+url.QueryEscape(p), nil, nil); c != want {
			t.Errorf("preview %s: %d, want %d", p, c, want)
		}
	}
	// download: needs secrets
	res := fp.viewer.raw("GET", base+"/files/download?path=world", "", nil)
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Errorf("download without secrets: %d", res.StatusCode)
	}
	fp.grantViewer(t, store.RightBackups, store.RightFilesRead, store.RightSecrets)
	if c := fp.viewer.do("GET", base+"/files/content?path="+url.QueryEscape("plugins/AuthMe/config.yml"), nil, &f); c != 200 || !strings.Contains(f.Content, "hunter2") || f.Masked {
		t.Errorf("preview with secrets: %d %+v", c, f)
	}
	if c := fp.viewer.do("GET", base+"/files/content?path=plugins/floodgate/key.pem", nil, nil); c != 403 {
		t.Errorf("Floodgate key with secrets: %d", c)
	}
	res = fp.viewer.raw("GET", base+"/files/download?path=plugins", "", nil)
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Errorf("download of the Floodgate key's folder: %d", res.StatusCode)
	}
	res = fp.viewer.raw("GET", base+"/files/download?path=world&path=server.properties", "", nil)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if res.StatusCode != 200 || err != nil || res.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("download: %d %v", res.StatusCode, err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	if !names["world/level.dat"] || !names["server.properties"] {
		t.Errorf("zip: %v", names)
	}
	res = fp.viewer.raw("GET", base+"/files/download?path=gone", "", nil)
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Errorf("download of a missing path: %d", res.StatusCode)
	}

	// restore into the side folder, then in place
	write("server.properties", "motd=changed\n")
	var out struct {
		Into       string
		SafetyNote string `json:"safety_note"`
	}
	if c := fp.viewer.do("POST", base+"/files/restore", map[string]any{"paths": []string{"server.properties", "world"}}, &out); c != 202 || !strings.HasPrefix(out.Into, "restored/") {
		t.Fatalf("restore: %d %+v", c, out)
	}
	fp.waitBackups(t)
	if got, _ := os.ReadFile(filepath.Join(fp.dir, out.Into, "world/level.dat")); string(got) != "level one" {
		t.Errorf("side folder: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(fp.dir, "server.properties")); string(got) != "motd=changed\n" {
		t.Errorf("the live file changed: %q", got)
	}
	if c := fp.viewer.do("POST", base+"/files/restore", map[string]any{"paths": []string{"server.properties"}, "in_place": true}, &out); c != 202 || out.Into != "" || out.SafetyNote == "" {
		t.Fatalf("in place: %d %+v", c, out)
	}
	fp.waitBackups(t)
	if got, _ := os.ReadFile(filepath.Join(fp.dir, "server.properties")); strings.Contains(string(got), "changed") {
		t.Errorf("in place: %q", got)
	}
	if c := fp.viewer.do("POST", base+"/files/restore", map[string]any{"paths": []string{}}, nil); c != 422 {
		t.Errorf("nothing chosen: %d", c)
	}
	entries, _ := fp.st.AuditFor(context.Background(), fp.id, 20)
	actions := map[string]string{}
	for _, e := range entries {
		actions[e.Action] = e.Detail
	}
	if d := actions["backup.restore_files"]; !strings.Contains(d, "server.properties") {
		t.Errorf("audit: %v", actions)
	}
	if _, ok := actions["backup.files_downloaded"]; !ok {
		t.Errorf("download not audited: %v", actions)
	}
}
