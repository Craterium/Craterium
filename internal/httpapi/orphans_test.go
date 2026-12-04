package httpapi

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOrphansAPI(t *testing.T) {
	fp := newFilesPanel(t)
	// an archive in the local backups folder that no record names, two days old
	p := filepath.Join(filepath.Dir(fp.srv.rt.Dir("")), "backups", fp.id, "20261101-040000-lost.tar.zst")
	os.MkdirAll(filepath.Dir(p), 0o700)
	os.WriteFile(p, []byte("zst"), 0o600)
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(p, old, old)

	if c := fp.viewer.do("GET", "/api/v1/settings/backups/orphans", nil, nil); c != 403 {
		t.Errorf("viewer: %d", c)
	}
	var got struct {
		Nodes []struct {
			NodeID string `json:"node_id"`
			Files  []struct {
				Server     string
				File       string
				Size       int64
				ServerName string `json:"server_name"`
			}
			Error string
		}
		GraceDays int `json:"grace_days"`
	}
	if c := fp.admin.do("GET", "/api/v1/settings/backups/orphans", nil, &got); c != 200 || len(got.Nodes) != 1 || len(got.Nodes[0].Files) != 1 || got.GraceDays != 0 {
		t.Fatalf("list: %d %+v", c, got)
	}
	f := got.Nodes[0].Files[0]
	if f.Server != fp.id || f.ServerName != "Survival" || f.Size != 3 {
		t.Errorf("orphan: %+v", f)
	}
	if c := fp.admin.do("PUT", "/api/v1/settings/backups/orphans", map[string]int{"grace_days": -1}, nil); c != 422 {
		t.Errorf("bad grace: %d", c)
	}
	if c := fp.admin.do("PUT", "/api/v1/settings/backups/orphans", map[string]int{"grace_days": 14}, nil); c != 200 {
		t.Errorf("grace: %d", c)
	}
	var del struct {
		Deleted int
		Failed  []string
	}
	files := []map[string]string{
		{"node_id": got.Nodes[0].NodeID, "server": fp.id, "file": f.File},
		{"node_id": got.Nodes[0].NodeID, "server": fp.id, "file": "../../etc/passwd"},
	}
	if c := fp.admin.do("POST", "/api/v1/settings/backups/orphans/delete", map[string]any{"files": files}, &del); c != 200 || del.Deleted != 1 || len(del.Failed) != 1 {
		t.Fatalf("delete: %d %+v", c, del)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("not deleted")
	}
	got.Nodes = nil
	if fp.admin.do("GET", "/api/v1/settings/backups/orphans", nil, &got); len(got.Nodes[0].Files) != 0 || got.GraceDays != 14 {
		t.Fatalf("after delete: %+v", got)
	}
}
