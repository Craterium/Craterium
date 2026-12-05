package httpapi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/pkg/backupfs"
)

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, body)
	}
	zw.Close()
	return buf.Bytes()
}

// uploadBackup posts an archive; out gets the JSON answer.
func (p *testPanel) uploadBackup(id, query string, body []byte, out any) int {
	p.t.Helper()
	res := p.raw("POST", "/api/v1/servers/"+id+"/backups/upload"+query, "application/octet-stream", bytes.NewReader(body))
	defer res.Body.Close()
	if out != nil {
		json.NewDecoder(res.Body).Decode(out)
	}
	return res.StatusCode
}

func TestBackupUploadAPI(t *testing.T) {
	fp := newFilesPanel(t)
	base := "/api/v1/servers/" + fp.id + "/backups"
	good := zipOf(t, map[string]string{
		"old-host/server.properties": "motd=from the old host\n",
		"old-host/world/level.dat":   "old level",
	})

	// rights: backups and files.write; operators lack files.write on native servers
	if c := fp.admin.do("POST", "/api/v1/users", map[string]string{
		"username": "olga", "display_name": "Olga", "role": "operator", "password": "a third good password",
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create operator: %d", c)
	}
	op := newClientLike(fp.admin)
	if c := op.do("POST", "/api/v1/auth/login", map[string]string{"username": "olga", "password": "a third good password"}, nil); c != 200 {
		t.Fatalf("operator login: %d", c)
	}
	if c := fp.viewer.uploadBackup(fp.id, "?name=x.zip", good, nil); c != 403 {
		t.Errorf("viewer: %d", c)
	}
	if c := op.uploadBackup(fp.id, "?name=x.zip", good, nil); c != 403 {
		t.Errorf("operator on a native server: %d", c)
	}

	// refusals: nothing is stored
	if res := fp.admin.raw("POST", base+"/upload?name=x.zip", "application/zip", bytes.NewReader(good)); res.StatusCode != 415 {
		t.Errorf("content type: %d", res.StatusCode)
	}
	var prob struct{ Detail string }
	for name, body := range map[string][]byte{
		"garbage":   []byte(strings.Repeat("garbage ", 200)),
		"traversal": zipOf(t, map[string]string{"server.properties": "x", "../../evil": "x"}),
		"absolute":  zipOf(t, map[string]string{"/etc/cron.d/evil": "x"}),
		"empty":     {},
	} {
		prob.Detail = ""
		if c := fp.admin.uploadBackup(fp.id, "?name="+name, body, &prob); c != 422 || !strings.HasPrefix(prob.Detail, "The archive was refused") {
			t.Errorf("%s: %d %q", name, c, prob.Detail)
		}
	}
	// a symlink out of the folder, in a tar.gz
	var tb bytes.Buffer
	gw := gzip.NewWriter(&tb)
	tw := tar.NewWriter(gw)
	tw.WriteHeader(&tar.Header{Name: "server.properties", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	tw.Write([]byte("x"))
	tw.WriteHeader(&tar.Header{Name: "plugins", Typeflag: tar.TypeSymlink, Linkname: "/home"})
	tw.Close()
	gw.Close()
	if c := fp.admin.uploadBackup(fp.id, "?name=link.tar.gz", tb.Bytes(), &prob); c != 422 || !strings.Contains(prob.Detail, "symlink") {
		t.Errorf("symlink: %d %q", c, prob.Detail)
	}
	// a bomb: more than the limit unpacked
	old := backupUploadLimits
	backupUploadLimits = backupfs.ImportLimits{MaxBytes: 1 << 20, MaxEntries: 1000}
	bomb := zipOf(t, map[string]string{"server.properties": strings.Repeat("\x00", 2<<20)})
	if c := fp.admin.uploadBackup(fp.id, "?name=bomb.zip", bomb, &prob); c != 422 || !strings.Contains(prob.Detail, "unpacks to more than") {
		t.Errorf("bomb: %d %q", c, prob.Detail)
	}
	backupUploadLimits = old
	if c := fp.admin.uploadBackup(fp.id, "?name=x.zip&note=two%0Alines", good, nil); c != 422 {
		t.Errorf("bad note: %d", c)
	}
	if l := fp.waitBackups(t); len(l.Backups) != 0 {
		t.Fatalf("refused uploads were stored: %+v", l.Backups)
	}

	// the upload: a manual backup, marked as uploaded; the server is unchanged
	var b struct {
		apiBackup
		UploadName string `json:"upload_name"`
		Unpacked   int64
	}
	if c := fp.admin.uploadBackup(fp.id, "?name="+"..%2Fold-host.zip", good, &b); c != 201 {
		t.Fatalf("upload: %d", c)
	}
	if b.Status != "done" || b.Kind != "manual" || b.UploadName != "old-host.zip" || b.Note != "Uploaded: old-host.zip" ||
		b.Size == 0 || b.Unpacked != int64(len("motd=from the old host\n")+len("old level")) || len(b.Storage) != 1 {
		t.Fatalf("uploaded: %+v", b)
	}
	if got, _ := os.ReadFile(filepath.Join(fp.dir, "server.properties")); strings.Contains(string(got), "old host") {
		t.Fatal("the upload changed the server folder")
	}
	l := fp.waitBackups(t)
	if len(l.Backups) != 1 || l.Backups[0].ID != b.ID {
		t.Fatalf("list: %+v", l.Backups)
	}
	entries, err := fp.st.RecentAudit(context.Background(), []string{"backup.uploaded"}, 5)
	if err != nil || len(entries) != 1 || entries[0].Target != fp.id || !strings.Contains(entries[0].Detail, "old-host.zip") {
		t.Errorf("audit: %+v %v", entries, err)
	}

	// downloadable as a backup, restorable like one
	res := fp.admin.raw("GET", base+"/"+b.ID+"/download", "", nil)
	check := t.TempDir()
	if _, err := backupfs.Extract(res.Body, check); err != nil {
		t.Fatalf("download: %v", err)
	}
	res.Body.Close()
	if got, _ := os.ReadFile(filepath.Join(check, "server.properties")); string(got) != "motd=from the old host\n" {
		t.Errorf("downloaded: %q", got)
	}
	if c := fp.admin.do("POST", base+"/"+b.ID+"/restore", nil, nil); c != 202 {
		t.Fatalf("restore: %d", c)
	}
	fp.waitBackups(t)
	if got, _ := os.ReadFile(filepath.Join(fp.dir, "server.properties")); string(got) != "motd=from the old host\n" {
		t.Errorf("after restore: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(fp.dir, "world/level.dat")); string(got) != "old level" {
		t.Errorf("after restore: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(fp.dir, ".craterium/console.log")); string(got) != "secret log" {
		t.Errorf(".craterium after restore: %q", got)
	}

	// the staged upload is gone
	if list, _ := os.ReadDir(fp.srv.backupUploadsDir()); len(list) != 0 {
		t.Errorf("staged uploads left: %v", list)
	}

	// operators may upload to Docker servers
	if err := fp.st.UpdateServerRuntime(context.Background(), fp.id, "docker", 0, "", false); err != nil {
		t.Fatal(err)
	}
	if c := op.uploadBackup(fp.id, "?name=y.zip&note=from+olga", good, &b); c != 201 || b.Note != "from olga" || b.UploadName != "y.zip" {
		t.Errorf("operator on a Docker server: %d %+v", c, b)
	}
}
