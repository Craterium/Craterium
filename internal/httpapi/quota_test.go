package httpapi

import (
	"archive/zip"
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/quota"
	"github.com/Craterium/Craterium/internal/store"
)

func TestDiskQuota(t *testing.T) {
	ap := newAccessPanel(t)
	reg := ap.srv.Nodes()
	q := quota.New(ap.st, func(id string) quota.Node {
		if rt := reg.For(id); rt != nil {
			return rt
		}
		return nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ap.srv.SetQuota(q)
	admin, op := ap.admin, ap.clients[store.RoleOperator]
	base := "/api/v1/servers/" + ap.id

	// only admins set the quota; operators with the settings right cannot
	if c := admin.do("PUT", base+"/access/"+ap.userIDs[store.RoleOperator], map[string]any{"rights": []string{store.RightSettings}}, nil); c != 200 && c != 204 {
		t.Fatalf("grant settings: %d", c)
	}
	var prob struct {
		Detail string `json:"detail"`
	}
	if c := op.do("PATCH", base, map[string]any{"disk_quota_mb": 100000}, &prob); c != http.StatusForbidden || !strings.Contains(prob.Detail, "disk quota") {
		t.Fatalf("operator set the quota: %d %q", c, prob.Detail)
	}
	if c := admin.do("PATCH", base, map[string]any{"disk_quota_mb": -1}, nil); c != http.StatusUnprocessableEntity {
		t.Fatalf("negative quota: %d", c)
	}
	var sv struct {
		DiskQuotaMB     int          `json:"disk_quota_mb"`
		DiskStopMinutes int          `json:"disk_stop_minutes"`
		Disk            quota.Status `json:"disk"`
	}
	if c := admin.do("PATCH", base, map[string]any{"disk_quota_mb": 1, "disk_stop_minutes": 15}, &sv); c != 200 || sv.DiskQuotaMB != 1 || sv.DiskStopMinutes != 15 {
		t.Fatalf("set quota: %d %+v", c, sv)
	}
	// operators may still save other settings that leave the quota as it is
	if c := op.do("PATCH", base, map[string]any{"name": "Survival 2", "disk_quota_mb": 1}, nil); c != 200 {
		t.Fatalf("operator rename: %d", c)
	}

	// usage, measured on demand
	var dv struct {
		quota.Status
		StopMinutes int           `json:"stop_minutes"`
		FS          *quota.FSInfo `json:"fs"`
	}
	if c := admin.do("POST", base+"/disk/refresh", nil, &dv); c != 200 || dv.UsedBytes <= 0 || dv.QuotaBytes != 1<<20 || dv.State != quota.StateOK || dv.StopMinutes != 15 {
		t.Fatalf("refresh: %d %+v", c, dv)
	}
	if dv.FS == nil {
		t.Fatal("admins see the file system")
	}
	dv.FS = nil
	if c := ap.viewer.do("GET", base+"/disk", nil, &dv); c != 200 || dv.FS != nil || dv.UsedBytes <= 0 {
		t.Fatalf("viewer: %d %+v", c, dv)
	}

	// uploads: refused up front when they do not fit
	upload := func(path string, size int) *http.Response {
		res := admin.raw("POST", base+"/files/upload?path="+path, "application/octet-stream", bytes.NewReader(make([]byte, size)))
		res.Body.Close()
		return res
	}
	if res := upload("big.bin", 2<<20); res.StatusCode != http.StatusInsufficientStorage {
		t.Fatalf("upload over the quota: %d", res.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(ap.dir, "big.bin")); err == nil {
		t.Fatal("refused upload left a file")
	}
	if res := upload("half.bin", 512<<10); res.StatusCode != http.StatusCreated {
		t.Fatalf("upload within the quota: %d", res.StatusCode)
	}
	// the first upload counts without a new measurement
	if res := upload("half2.bin", 600<<10); res.StatusCode != http.StatusInsufficientStorage {
		t.Fatalf("second upload: %d", res.StatusCode)
	}
	// replacing a file only counts the difference
	if res := upload("half.bin", 512<<10); res.StatusCode != http.StatusCreated {
		t.Fatalf("replace: %d", res.StatusCode)
	}

	// editor saves
	big := strings.Repeat("x", 700<<10)
	if c := admin.do("PUT", base+"/files/content", map[string]string{"path": "notes.txt", "content": big}, &prob); c != http.StatusInsufficientStorage || !strings.Contains(prob.Detail, "disk quota") {
		t.Fatalf("write over the quota: %d %q", c, prob.Detail)
	}
	if c := admin.do("PUT", base+"/files/content", map[string]string{"path": "notes.txt", "content": "small"}, nil); c != 200 {
		t.Fatalf("small write: %d", c)
	}

	// extracting an archive that does not fit: refused before writing
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	w, _ := zw.Create("world/region.mca")
	w.Write(make([]byte, 900<<10))
	zw.Close()
	os.WriteFile(filepath.Join(ap.dir, "world.zip"), zbuf.Bytes(), 0o644) // small: zeros compress
	q.Changed(ap.id)
	if c := admin.do("POST", base+"/files/extract", map[string]string{"path": "world.zip"}, &prob); c != http.StatusInsufficientStorage || !strings.Contains(prob.Detail, "unpacks to") {
		t.Fatalf("extract over the quota: %d %q", c, prob.Detail)
	}
	if _, err := os.Stat(filepath.Join(ap.dir, "world")); err == nil {
		t.Fatal("refused extract wrote files")
	}

	// the server's own growth: over the quota, starts are refused
	os.WriteFile(filepath.Join(ap.dir, "world.mca"), make([]byte, 2<<20), 0o644)
	q.Changed(ap.id) // the panel does not see the server write
	if c := admin.do("POST", base+"/disk/refresh", nil, &dv); c != 200 || dv.State != quota.StateOver {
		t.Fatalf("over: %d %+v", c, dv)
	}
	if c := admin.do("POST", base+"/power", map[string]string{"action": "start"}, &prob); c != http.StatusInsufficientStorage || !strings.Contains(prob.Detail, "over its disk quota") {
		t.Fatalf("start over the quota: %d %q", c, prob.Detail)
	}
	var list []struct {
		ID   string       `json:"id"`
		Disk quota.Status `json:"disk"`
	}
	if c := admin.do("GET", "/api/v1/servers", nil, &list); c != 200 || len(list) != 1 || list[0].Disk.State != quota.StateOver {
		t.Fatalf("list: %d %+v", c, list)
	}
	// deleting through the file manager brings it back (measured again)
	if c := admin.do("POST", base+"/files/delete", map[string]any{"paths": []string{"world.mca"}}, nil); c != 200 {
		t.Fatalf("delete: %d", c)
	}
	if err := q.CheckStart(t.Context(), mustServer(t, ap.filesPanel)); err != nil {
		t.Fatalf("after delete: %v", err)
	}

	// unlimited again
	if c := admin.do("PATCH", base, map[string]any{"disk_quota_mb": 0}, nil); c != 200 {
		t.Fatalf("unlimited: %d", c)
	}
	if res := upload("big.bin", 2<<20); res.StatusCode != http.StatusCreated {
		t.Fatalf("upload without quota: %d", res.StatusCode)
	}
}
