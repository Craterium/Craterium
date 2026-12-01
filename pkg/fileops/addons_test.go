package fileops

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var jarBytes = []byte("PK\x03\x04 pretend this is a plugin jar")

func sums(b []byte) (string, string, string) {
	a, c, d := sha1.Sum(b), sha256.Sum256(b), sha512.Sum512(b)
	return hex.EncodeToString(a[:]), hex.EncodeToString(c[:]), hex.EncodeToString(d[:])
}

// cdn serves jarBytes at /ok.jar and redirects /away to a host that is not allowed.
func cdn(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.jar":
			w.Write(jarBytes)
		case "/away":
			http.Redirect(w, r, "https://evil.example/x.jar", http.StatusFound)
		case "/big":
			w.Write(make([]byte, 1<<20))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	oldHosts, oldClient := AddonHosts, AddonClient
	AddonHosts = append([]string{"127.0.0.1"}, AddonHosts...)
	AddonClient = srv.Client()
	t.Cleanup(func() { AddonHosts, AddonClient = oldHosts, oldClient })
	return srv
}

func openRoot(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, dir
}

func fetch(root *os.Root, in AddonFetchParams) (AddonFetchResult, error) {
	raw, _ := json.Marshal(in)
	res, err := DoContext(context.Background(), root, OpAddonFetch, raw)
	if err != nil {
		return AddonFetchResult{}, err
	}
	return res.(AddonFetchResult), nil
}

func code(err error) string {
	var fe *Error
	if errors.As(err, &fe) {
		return fe.Code
	}
	return ""
}

func TestAddonFetch(t *testing.T) {
	srv := cdn(t)
	root, dir := openRoot(t)
	s1, s256, s512 := sums(jarBytes)
	in := AddonFetchParams{Dir: "plugins", Name: "Chunky.jar", URL: srv.URL + "/ok.jar", Size: int64(len(jarBytes)), SHA1: s1, SHA512: s512}
	res, err := fetch(root, in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Name != "Chunky.jar" || res.SHA512 != s512 || res.SHA256 != s256 || res.Already {
		t.Fatalf("result %+v", res)
	}
	got, err := os.ReadFile(filepath.Join(dir, "plugins", "Chunky.jar"))
	if err != nil || string(got) != string(jarBytes) {
		t.Fatalf("file %q %v", got, err)
	}
	// again: already there, nothing downloaded
	if res, err = fetch(root, in); err != nil || !res.Already {
		t.Fatalf("repeat: %+v %v", res, err)
	}
	assertNoTemp(t, filepath.Join(dir, "plugins"))
}

func TestAddonFetchChecksumMismatch(t *testing.T) {
	srv := cdn(t)
	root, dir := openRoot(t)
	_, _, s512 := sums([]byte("something else"))
	_, err := fetch(root, AddonFetchParams{Dir: "mods", Name: "x.jar", URL: srv.URL + "/ok.jar", SHA512: s512})
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "mods", "x.jar")); !os.IsNotExist(err) {
		t.Fatal("a file that failed its checksum was kept")
	}
	assertNoTemp(t, filepath.Join(dir, "mods"))

	// the size must match too
	_, _, good := sums(jarBytes)
	if _, err := fetch(root, AddonFetchParams{Dir: "mods", Name: "x.jar", URL: srv.URL + "/ok.jar", SHA512: good, Size: 3}); err == nil {
		t.Fatal("wrong size accepted")
	}
}

func TestAddonFetchRefusals(t *testing.T) {
	srv := cdn(t)
	root, dir := openRoot(t)
	_, s256, s512 := sums(jarBytes)
	ok := AddonFetchParams{Dir: "plugins", Name: "a.jar", URL: srv.URL + "/ok.jar", SHA512: s512}
	cases := map[string]func(p *AddonFetchParams){
		"no hash":         func(p *AddonFetchParams) { p.SHA512 = "" },
		"sha1 only":       func(p *AddonFetchParams) { p.SHA512, p.SHA1 = "", strings.Repeat("a", 40) },
		"http":            func(p *AddonFetchParams) { p.URL = strings.Replace(p.URL, "https:", "http:", 1) },
		"other host":      func(p *AddonFetchParams) { p.URL = "https://example.com/a.jar" },
		"redirect away":   func(p *AddonFetchParams) { p.URL = srv.URL + "/away" },
		"user info":       func(p *AddonFetchParams) { p.URL = strings.Replace(srv.URL, "https://", "https://u:p@", 1) + "/ok.jar" },
		"traversal name":  func(p *AddonFetchParams) { p.Name = "../a.jar" },
		"subfolder name":  func(p *AddonFetchParams) { p.Name = "x/a.jar" },
		"not a jar":       func(p *AddonFetchParams) { p.Name = "a.sh" },
		"hidden":          func(p *AddonFetchParams) { p.Name = ".a.jar" },
		"disabled name":   func(p *AddonFetchParams) { p.Name = "a.jar.disabled" },
		"world folder":    func(p *AddonFetchParams) { p.Dir = "world" },
		"nested dir":      func(p *AddonFetchParams) { p.Dir = "plugins/../world" },
		"too large":       func(p *AddonFetchParams) { p.Size = MaxAddonSize + 1 },
		"replace missing": func(p *AddonFetchParams) { p.Replace = "gone.jar" },
		"replace non-jar": func(p *AddonFetchParams) { p.Replace = "../server.properties" },
	}
	for name, mod := range cases {
		in := ok
		mod(&in)
		if _, err := fetch(root, in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "plugins", "a.jar")); !os.IsNotExist(err) {
		t.Fatal("a refused download left a file")
	}
	// sha256 alone (Hangar) is enough
	in := ok
	in.SHA512, in.SHA256 = "", s256
	if _, err := fetch(root, in); err != nil {
		t.Fatalf("sha256 only: %v", err)
	}
}

func TestAddonFetchNeverOverwrites(t *testing.T) {
	srv := cdn(t)
	root, dir := openRoot(t)
	os.MkdirAll(filepath.Join(dir, "plugins"), 0o755)
	mine := filepath.Join(dir, "plugins", "a.jar")
	os.WriteFile(mine, []byte("my own build"), 0o644)
	_, _, s512 := sums(jarBytes)
	_, err := fetch(root, AddonFetchParams{Dir: "plugins", Name: "a.jar", URL: srv.URL + "/ok.jar", SHA512: s512})
	if code(err) != CodeConflict {
		t.Fatalf("err = %v", err)
	}
	// a disabled file with that name counts too
	os.WriteFile(filepath.Join(dir, "plugins", "b.jar.disabled"), []byte("old"), 0o644)
	if _, err := fetch(root, AddonFetchParams{Dir: "plugins", Name: "b.jar", URL: srv.URL + "/ok.jar", SHA512: s512}); code(err) != CodeConflict {
		t.Fatalf("disabled twin: %v", err)
	}
	if b, _ := os.ReadFile(mine); string(b) != "my own build" {
		t.Fatal("an unrelated file was overwritten")
	}
}

func TestAddonFetchReplace(t *testing.T) {
	srv := cdn(t)
	root, dir := openRoot(t)
	p := filepath.Join(dir, "plugins")
	os.MkdirAll(p, 0o755)
	os.WriteFile(filepath.Join(p, "Chunky-1.0.jar.disabled"), []byte("v1"), 0o644)
	os.WriteFile(filepath.Join(p, "Other.jar"), []byte("other"), 0o644)
	_, _, s512 := sums(jarBytes)
	res, err := fetch(root, AddonFetchParams{Dir: "plugins", Name: "Chunky-2.0.jar", URL: srv.URL + "/ok.jar", SHA512: s512, Replace: "Chunky-1.0.jar.disabled"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Name != "Chunky-2.0.jar.disabled" {
		t.Fatalf("a disabled plugin should stay disabled after an update, got %s", res.Name)
	}
	names := dirNames(t, p)
	if strings.Join(names, ",") != "Chunky-2.0.jar.disabled,Other.jar" {
		t.Fatalf("files after update: %v", names)
	}
	// same file name: replaced in place
	os.WriteFile(filepath.Join(p, "Same.jar"), []byte("v1"), 0o644)
	if _, err := fetch(root, AddonFetchParams{Dir: "plugins", Name: "Same.jar", URL: srv.URL + "/ok.jar", SHA512: s512, Replace: "Same.jar"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(p, "Same.jar")); string(b) != string(jarBytes) {
		t.Fatal("same-name update did not replace the file")
	}
}

func TestAddonSandbox(t *testing.T) {
	srv := cdn(t)
	root, dir := openRoot(t)
	outside := t.TempDir()
	// plugins/ is a symlink out of the server folder (made by a plugin, say)
	if err := os.Symlink(outside, filepath.Join(dir, "plugins")); err != nil {
		t.Skip("no symlinks:", err)
	}
	_, _, s512 := sums(jarBytes)
	if _, err := fetch(root, AddonFetchParams{Dir: "plugins", Name: "a.jar", URL: srv.URL + "/ok.jar", SHA512: s512}); err == nil {
		t.Fatal("wrote through a symlink out of the server folder")
	}
	if len(dirNames(t, outside)) != 0 {
		t.Fatal("a file landed outside the server folder")
	}
	os.WriteFile(filepath.Join(outside, "victim.jar"), []byte("x"), 0o644)
	for _, op := range []string{OpAddonRemove, OpAddonToggle} {
		raw, _ := json.Marshal(AddonToggleParams{Dir: "plugins", Name: "victim.jar"})
		if _, err := DoContext(context.Background(), root, op, raw); err == nil {
			t.Fatalf("%s followed a symlink out of the server folder", op)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "victim.jar")); err != nil {
		t.Fatal("a file outside the server folder was touched")
	}
}

func TestAddonScanToggleRemove(t *testing.T) {
	root, dir := openRoot(t)
	p := filepath.Join(dir, "mods")
	os.MkdirAll(filepath.Join(p, "sub.jar"), 0o755) // a folder named like a jar
	os.WriteFile(filepath.Join(p, "a.jar"), jarBytes, 0o644)
	os.WriteFile(filepath.Join(p, "b.jar.disabled"), []byte("b"), 0o644)
	os.WriteFile(filepath.Join(p, "readme.txt"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(dir, "server.properties"), []byte("x"), 0o644)
	os.Symlink(filepath.Join(dir, "server.properties"), filepath.Join(p, "link.jar"))

	do := func(op string, in any) (any, error) {
		raw, _ := json.Marshal(in)
		return DoContext(context.Background(), root, op, raw)
	}
	res, err := do(OpAddonScan, AddonScanParams{Dir: "mods"})
	if err != nil {
		t.Fatal(err)
	}
	scan := res.(AddonScan)
	s1, s256, s512 := sums(jarBytes)
	if len(scan.Jars) != 2 || scan.Jars[0].Name != "a.jar" || !scan.Jars[0].Enabled || scan.Jars[0].SHA1 != s1 || scan.Jars[0].SHA256 != s256 || scan.Jars[0].SHA512 != s512 ||
		scan.Jars[1].Name != "b.jar.disabled" || scan.Jars[1].Enabled {
		t.Fatalf("scan: %+v", scan.Jars)
	}
	if res, err := do(OpAddonScan, AddonScanParams{Dir: "plugins"}); err != nil || len(res.(AddonScan).Jars) != 0 {
		t.Fatalf("missing folder: %v %v", res, err)
	}
	if _, err := do(OpAddonScan, AddonScanParams{Dir: "."}); err == nil {
		t.Fatal("scanned the server folder")
	}

	if res, err := do(OpAddonToggle, AddonToggleParams{Dir: "mods", Name: "a.jar", Enabled: false}); err != nil || res.(AddonToggleResult).Name != "a.jar.disabled" {
		t.Fatalf("disable: %v %v", res, err)
	}
	if res, err := do(OpAddonToggle, AddonToggleParams{Dir: "mods", Name: "b.jar.disabled", Enabled: true}); err != nil || res.(AddonToggleResult).Name != "b.jar" {
		t.Fatalf("enable: %v %v", res, err)
	}
	// a disabled twin blocks enabling instead of being overwritten
	os.WriteFile(filepath.Join(p, "a.jar"), []byte("other"), 0o644)
	if _, err := do(OpAddonToggle, AddonToggleParams{Dir: "mods", Name: "a.jar.disabled", Enabled: true}); code(err) != CodeConflict {
		t.Fatalf("toggle onto an existing file: %v", err)
	}

	for _, bad := range []string{"readme.txt", "sub.jar", "link.jar", "../server.properties", "missing.jar"} {
		if _, err := do(OpAddonRemove, AddonNameParams{Dir: "mods", Name: bad}); err == nil {
			t.Errorf("removed %s", bad)
		}
	}
	if _, err := do(OpAddonRemove, AddonNameParams{Dir: "mods", Name: "b.jar"}); err != nil {
		t.Fatal(err)
	}
	if names := strings.Join(dirNames(t, p), ","); names != "a.jar,a.jar.disabled,link.jar,readme.txt,sub.jar" {
		t.Fatalf("after remove: %s", names)
	}
	if _, err := os.Stat(filepath.Join(dir, "server.properties")); err != nil {
		t.Fatal("the symlink target was removed")
	}
}

func TestIsJarName(t *testing.T) {
	for name, want := range map[string]bool{
		"a.jar": true, "A-1.2.JAR": true, "a.jar.disabled": true, ".jar": false, "a.zip": false,
		"../a.jar": false, "a/b.jar": false, `a\b.jar`: false, ".hidden.jar": false, "": false, "C:a.jar": false,
		strings.Repeat("a", 300) + ".jar": false,
	} {
		if IsJarName(name) != want {
			t.Errorf("IsJarName(%q) = %v", name, !want)
		}
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Name())
	}
	return out
}

func assertNoTemp(t *testing.T, dir string) {
	t.Helper()
	list, _ := os.ReadDir(dir)
	for _, e := range list {
		if strings.Contains(e.Name(), ".craterium-") {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}
