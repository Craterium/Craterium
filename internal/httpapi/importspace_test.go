package httpapi

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Imports and zip uploads are refused early when the disk cannot hold them.
func TestImportFreeSpace(t *testing.T) {
	p := newImportPanel(t)
	free := int64(1 << 40)
	old := freeSpaceOf
	freeSpaceOf = func(string) (int64, error) { return free, nil }
	t.Cleanup(func() { freeSpaceOf = old })

	src := filepath.Join(t.TempDir(), "srv")
	vanillaServer(t, src, 25565)
	body := map[string]any{"path": src, "name": "Big", "software": "vanilla", "version": "26.3", "memory_mb": 1024, "jar": "server.jar", "accept_eula": true}

	free = 100 << 20 // less than the margin alone
	var pr struct{ Detail string }
	if c := p.admin.do("POST", "/api/v1/import", body, &pr); c != 507 || !strings.Contains(pr.Detail, "Not enough free space on the panel host for the import") {
		t.Fatalf("import without space: %d %q", c, pr.Detail)
	}
	if list, _ := p.st.Servers(t.Context()); len(list) != 0 {
		t.Fatal("a server was created")
	}

	// a zip upload: the zip and its files must fit
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, _ := z.Create("server.properties")
	w.Write([]byte("motd=x\n"))
	z.Close()
	res := p.admin.raw("POST", "/api/v1/import/upload?name=x.zip", "application/octet-stream", bytes.NewReader(buf.Bytes()))
	json.NewDecoder(res.Body).Decode(&pr)
	res.Body.Close()
	if res.StatusCode != 507 || !strings.Contains(pr.Detail, "for the upload") {
		t.Fatalf("upload without space: %d %q", res.StatusCode, pr.Detail)
	}
	if list, _ := os.ReadDir(filepath.Join(p.data, "imports")); len(list) != 0 {
		t.Fatalf("staging left behind: %v", list)
	}

	free = 1 << 40
	var v serverView
	if c := p.admin.do("POST", "/api/v1/import", body, &v); c != 201 {
		t.Fatalf("import with space: %d", c)
	}
	p.waitInstalled(t, v.ID)
}
