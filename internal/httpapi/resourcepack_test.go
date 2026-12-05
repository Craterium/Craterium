package httpapi

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func packZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const mcmeta = `{"pack":{"pack_format":46,"description":"test"}}`

func TestResourcePack(t *testing.T) {
	fp := newFilesPanel(t)
	if err := os.WriteFile(filepath.Join(fp.dir, "server.properties"), []byte("motd=Hi\nresource-pack=\nrequire-resource-pack=true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/servers/" + fp.id + "/resource-pack"
	upload := func(c *testPanel, body []byte) (*http.Response, map[string]any) {
		res := c.raw("POST", base+"?name=My%20Pack.zip", "application/octet-stream", bytes.NewReader(body))
		var out map[string]any
		json.NewDecoder(res.Body).Decode(&out)
		res.Body.Close()
		return res, out
	}

	// refused: no zip, no pack.mcmeta, broken mcmeta, folder next to other files
	for _, c := range []struct {
		body []byte
		want string
	}{
		{[]byte("not a zip"), "not a zip"},
		{packZip(t, map[string]string{"assets/x.png": "x"}), "No pack.mcmeta"},
		{packZip(t, map[string]string{"pack.mcmeta": "{}"}), "not valid"},
		{packZip(t, map[string]string{"Pack/pack.mcmeta": mcmeta, "readme.txt": "x"}), "Zip the contents"},
	} {
		res, out := upload(fp.admin, c.body)
		if res.StatusCode != 422 || !strings.Contains(out["detail"].(string), c.want) {
			t.Errorf("want 422 %q, got %d %v", c.want, res.StatusCode, out["detail"])
		}
	}
	// viewers may not upload
	if res, _ := upload(fp.viewer, packZip(t, map[string]string{"pack.mcmeta": mcmeta})); res.StatusCode != 403 {
		t.Errorf("viewer upload: %d", res.StatusCode)
	}

	// a pack zipped as its folder is flattened
	res, out := upload(fp.admin, packZip(t, map[string]string{"Pack/pack.mcmeta": mcmeta, "Pack/assets/minecraft/x.txt": "hello", "__MACOSX/._x": "junk"}))
	if res.StatusCode != 200 {
		t.Fatalf("upload: %d %v", res.StatusCode, out)
	}
	hosted := out["hosted"].(map[string]any)
	sum := hosted["sha1"].(string)
	if hosted["flattened"] != true || hosted["name"] != "My Pack.zip" || out["in_use"] != true {
		t.Fatalf("view: %v", out)
	}
	props, _ := os.ReadFile(filepath.Join(fp.dir, "server.properties"))
	url := out["url"].(string)
	if !strings.Contains(string(props), "resource-pack="+url) || !strings.Contains(string(props), "resource-pack-sha1="+sum) ||
		!strings.Contains(string(props), "resource-pack-id=") || !strings.Contains(string(props), "require-resource-pack=true") || !strings.Contains(string(props), "motd=Hi") {
		t.Fatalf("server.properties:\n%s", props)
	}

	// Minecraft downloads it without signing in; the bytes match the hash
	path := url[strings.Index(url, "/rp/"):]
	dl, err := http.Get(fp.admin.url + path)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(dl.Body)
	dl.Body.Close()
	h := sha1.Sum(body)
	if dl.StatusCode != 200 || hex.EncodeToString(h[:]) != sum || dl.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("download: %d sha1 %x", dl.StatusCode, h)
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != "assets/minecraft/x.txt,pack.mcmeta" && strings.Join(names, ",") != "pack.mcmeta,assets/minecraft/x.txt" {
		t.Fatalf("flattened zip holds %v", names)
	}
	// other hashes and servers do not answer
	for _, p := range []string{"/rp/" + fp.id + "/" + strings.Repeat("0", 40) + ".zip", "/rp/nope/" + sum + ".zip", "/rp/" + fp.id + "/../../test.db"} {
		if r, _ := http.Get(fp.admin.url + p); r.StatusCode != 404 {
			t.Errorf("%s: %d", p, r.StatusCode)
		}
	}

	// removing clears the properties it set, keeps the rest
	if r := fp.admin.raw("DELETE", base, "application/json", nil); r.StatusCode != 204 {
		t.Fatalf("delete: %d", r.StatusCode)
	}
	props, _ = os.ReadFile(filepath.Join(fp.dir, "server.properties"))
	if strings.Contains(string(props), sum) || !strings.Contains(string(props), "require-resource-pack=true") {
		t.Fatalf("after delete:\n%s", props)
	}
	if r, _ := http.Get(fp.admin.url + path); r.StatusCode != 404 {
		t.Errorf("deleted pack still served: %d", r.StatusCode)
	}
}

func TestPackUUID(t *testing.T) {
	u := packUUID(strings.Repeat("a", 40))
	if len(u) != 36 || u[14] != '5' || !strings.ContainsAny(u[19:20], "89ab") || u != packUUID(strings.Repeat("a", 40)) {
		t.Fatalf("uuid %s", u)
	}
}
