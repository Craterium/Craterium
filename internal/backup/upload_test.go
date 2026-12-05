package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
)

// uploadZip builds a zip of a server folder from another host, wrapped in
// one top folder.
func uploadZip(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range map[string]string{
		"other-host/server.properties": "motd=uploaded\n",
		"other-host/world/level.dat":   "level uploaded",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	zw.Close()
	return buf.Bytes()
}

func plan(t *testing.T, b []byte) *backupfs.ImportPlan {
	t.Helper()
	p, err := backupfs.ScanImport(bytes.NewReader(b), int64(len(b)), backupfs.DefaultImportLimits)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestUploadThenRestore(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	raw := uploadZip(t)
	b, err := e.svc.Import(ctx, Upload{Server: e.srv, Plan: plan(t, raw), Size: int64(len(raw)), Name: "other-host.zip",
		Note: "Uploaded: other-host.zip", TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if b.Status != store.BackupDone || b.Kind != store.BackupManual || b.File == "" || len(b.SHA256) != 64 || b.Unpacked != 28 {
		t.Fatalf("backup %+v", b)
	}
	got, _ := e.st.Backup(ctx, b.ID)
	if got.UploadName != "other-host.zip" || got.Note != "Uploaded: other-host.zip" || got.Status != store.BackupDone {
		t.Errorf("stored %+v", got)
	}
	// the server folder is untouched until a restore
	if got, _ := os.ReadFile(filepath.Join(e.dir, "server.properties")); string(got) != "motd=one\n" {
		t.Errorf("the upload changed the server: %q", got)
	}
	if fi, err := os.Stat(e.path(b)); err != nil || fi.Size() != b.Size || fi.Mode().Perm() != 0o600 {
		t.Fatalf("archive: %v %v", fi, err)
	}

	if err := e.svc.StartRestore(e.srv, got, ""); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, e)
	if got, _ := os.ReadFile(filepath.Join(e.dir, "server.properties")); string(got) != "motd=uploaded\n" {
		t.Errorf("after restore: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(e.dir, "world/level.dat")); string(got) != "level uploaded" {
		t.Errorf("after restore: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(e.dir, ".craterium/console.log")); string(got) != "log" {
		t.Errorf(".craterium after restore: %q", got)
	}
}

// storeless hides BackupStore, like the agent of a remote node.
type storeless struct{ Node }

func TestUploadRemoteNeedsS3(t *testing.T) {
	e := newEnv(t)
	e.svc.nodes = func(string) Node { return storeless{e.rt} }
	raw := uploadZip(t)
	_, err := e.svc.Import(context.Background(), Upload{Server: e.srv, Plan: plan(t, raw), Size: int64(len(raw)), Name: "x.zip", TempDir: t.TempDir()})
	if !errors.Is(err, ErrUploadNeedsS3) {
		t.Fatalf("got %v", err)
	}
	if list, _ := e.st.Backups(context.Background(), e.srv.ID); len(list) != 0 {
		t.Errorf("rows left behind: %+v", list)
	}
}

// A node that cannot receive archives (an agent) gets the upload through S3:
// the panel puts it there, the node downloads it for the restore.
func TestUploadRemoteThroughS3(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.svc.nodes = func(string) Node { return storeless{e.rt} }
	m := &memS3{objects: map[string][]byte{}}
	ts := httptest.NewServer(m)
	defer ts.Close()
	e.st.SetSettings(ctx, map[string]string{
		store.SettingS3Enabled: "true", store.SettingS3Endpoint: ts.URL, store.SettingS3Bucket: "bucket",
		store.SettingS3AccessKey: "a", store.SettingS3SecretKey: "b", store.SettingS3PathStyle: "true",
	})
	raw := uploadZip(t)
	tmp := t.TempDir()
	b, err := e.svc.Import(ctx, Upload{Server: e.srv, Plan: plan(t, raw), Size: int64(len(raw)), Name: "x.zip", TempDir: tmp})
	if err != nil {
		t.Fatal(err)
	}
	if b.File != "" || !strings.HasPrefix(b.RemoteKey, e.srv.ID+"/") || len(m.objects) != 1 || len(b.SHA256) != 64 || b.Size != int64(len(m.objects[b.RemoteKey])) {
		t.Fatalf("backup %+v, objects %d", b, len(m.objects))
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	if err := e.svc.StartRestore(e.srv, b, ""); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, e)
	if got, _ := os.ReadFile(filepath.Join(e.dir, "server.properties")); string(got) != "motd=uploaded\n" {
		t.Errorf("after restore: %q", got)
	}
}

func TestUploadLimitAndBusy(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	raw := uploadZip(t)
	up := Upload{Server: e.srv, Plan: plan(t, raw), Size: int64(len(raw)), Name: "x.zip", TempDir: t.TempDir()}

	unlock, err := e.svc.TryLock(e.srv.ID, Operation{Kind: "backup"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Import(ctx, up); !errors.Is(err, ErrBusy) {
		t.Errorf("busy: %v", err)
	}
	unlock()

	e.st.SetSettings(ctx, map[string]string{store.SettingBackupMax: strconv.Itoa(1)})
	e.backup(t, Request{})
	if _, err := e.svc.Import(ctx, up); !errors.Is(err, ErrLimit) {
		t.Errorf("limit: %v", err)
	}
}
