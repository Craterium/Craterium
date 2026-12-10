package backup

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/progress"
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

// receiver is a remote node whose agent can receive archives (or not).
type receiver struct {
	storeless
	disk    backupfs.Disk
	can     bool
	online  bool
	reports []progress.Progress
}

func (r *receiver) CanReceiveBackups() (bool, bool) { return r.can && r.online, r.online }

func (r *receiver) BackupReceive(ctx context.Context, serverID, file string, body io.Reader, size int64, sha string) error {
	fn := progress.From(ctx)
	ctx = progress.With(ctx, func(p progress.Progress) {
		r.reports = append(r.reports, p)
		fn(p)
	})
	m := progress.FromContext(ctx, "Sending to the node", progress.Bytes, size)
	err := r.disk.BackupReceive(ctx, serverID, file, m.Reader(body), size, sha)
	m.Finish()
	return err
}

// An agent that announces backup.store gets the converted archive; no S3 is
// needed, and the backup is on the node like any other.
func TestUploadRemoteReceives(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	rv := &receiver{storeless: storeless{e.rt}, disk: e.rt.Disk, can: true, online: true}
	e.svc.nodes = func(string) Node { return rv }
	raw := uploadZip(t)
	tmp := t.TempDir()
	b, err := e.svc.Import(ctx, Upload{Server: e.srv, Plan: plan(t, raw), Size: int64(len(raw)), Name: "x.zip", TempDir: tmp})
	if err != nil {
		t.Fatal(err)
	}
	onNode, err := os.ReadFile(e.path(b))
	if err != nil || b.RemoteKey != "" || int64(len(onNode)) != b.Size || len(b.SHA256) != 64 {
		t.Fatalf("backup %+v: %v", b, err)
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	if len(rv.reports) == 0 || rv.reports[len(rv.reports)-1].Done != b.Size {
		t.Errorf("progress %+v", rv.reports)
	}
	if err := e.svc.StartRestore(e.srv, b, ""); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, e)
	if got, _ := os.ReadFile(filepath.Join(e.dir, "server.properties")); string(got) != "motd=uploaded\n" {
		t.Errorf("after restore: %q", got)
	}

	// an old agent keeps the S3-only path and its message; an offline node
	// without S3 says so
	rv.can = false
	if _, err := e.svc.Import(ctx, Upload{Server: e.srv, Plan: plan(t, raw), Size: int64(len(raw)), Name: "x.zip", TempDir: tmp}); !errors.Is(err, ErrUploadNeedsS3) {
		t.Fatalf("old agent: %v", err)
	}
	rv.online = false
	if _, err := e.svc.Import(ctx, Upload{Server: e.srv, Plan: plan(t, raw), Size: int64(len(raw)), Name: "x.zip", TempDir: tmp}); !errors.Is(err, errUploadOffline) {
		t.Fatalf("offline: %v", err)
	}
}

// The running task carries the progress its steps report, and a new step
// clears it.
func TestOperationProgress(t *testing.T) {
	e := newEnv(t)
	unlock, err := e.svc.TryLock(e.srv.ID, Operation{Kind: "backup", Step: "archiving"})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	m := progress.FromContext(e.svc.tracked(context.Background(), e.srv.ID), "Archiving", progress.Bytes, 100)
	m.Set(40)
	m.Flush()
	op := e.svc.Current(e.srv.ID)
	if op.Progress == nil || op.Progress.Done != 40 || op.Progress.Total != 100 {
		t.Fatalf("progress %+v", op.Progress)
	}
	e.svc.SetStep(e.srv.ID, "uploading")
	if e.svc.Current(e.srv.ID).Progress != nil {
		t.Fatal("a new step keeps the old progress")
	}
}
