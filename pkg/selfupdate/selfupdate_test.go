package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCompare(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.2.3", "1.2.3", 0},
		{"1.2.10", "1.2.9", 1},
		{"1.10.0", "1.9.9", 1},
		{"1.0.0", "1.0.0-rc.1", 1},
		{"1.0.0-rc.2", "1.0.0-rc.10", -1},
		{"1.0.0-rc.1", "1.0.0-beta.9", 1},
		{"1.0.0-alpha", "1.0.0-alpha.1", -1},
		{"dev", "0.0.1", -1},
	} {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

// fakeRelease serves a GitHub release list with one signed release.
type fakeRelease struct {
	priv   ed25519.PrivateKey
	pub    string
	assets map[string][]byte
	list   []map[string]any
	srv    *httptest.Server
	tamper string // asset to corrupt when served
}

func newFake(t *testing.T) *fakeRelease {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	f := &fakeRelease{priv: priv, pub: base64.StdEncoding.EncodeToString(pub), assets: map[string][]byte{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/releases") {
			json.NewEncoder(w).Encode(f.list)
			return
		}
		b, ok := f.assets[strings.TrimPrefix(r.URL.Path, "/dl/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if strings.TrimPrefix(r.URL.Path, "/dl/") == f.tamper {
			b = append(append([]byte(nil), b...), 'x')
		}
		w.Write(b)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRelease) add(t *testing.T, project, version string, pre bool, binary string) {
	var tgz bytes.Buffer
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "LICENSE", Mode: 0o644, Size: 3, Typeflag: tar.TypeReg})
	tw.Write([]byte("lic"))
	tw.WriteHeader(&tar.Header{Name: project, Mode: 0o755, Size: int64(len(binary)), Typeflag: tar.TypeReg})
	tw.Write([]byte(binary))
	tw.Close()
	gz.Close()
	archive := ArchiveName(project, version, runtime.GOOS, runtime.GOARCH)
	h := sha256.Sum256(tgz.Bytes())
	sums := []byte(hex.EncodeToString(h[:]) + "  " + archive + "\n")
	sh := sha256.Sum256(sums)
	man, _ := json.Marshal(Manifest{Project: project, Version: version, ChecksumsSHA256: hex.EncodeToString(sh[:])})
	sig, _ := Sign(man, base64.StdEncoding.EncodeToString(f.priv))
	prefix := "v" + version + "/"
	assets := []map[string]string{}
	for name, b := range map[string][]byte{archive: tgz.Bytes(), ChecksumsAsset: sums, ManifestAsset: man, SignatureAsset: []byte(sig)} {
		f.assets[prefix+name] = b
		assets = append(assets, map[string]string{"name": name, "browser_download_url": f.srv.URL + "/dl/" + prefix + name})
	}
	f.list = append(f.list, map[string]any{"tag_name": "v" + version, "prerelease": pre, "assets": assets})
}

func TestUpdateFlow(t *testing.T) {
	f := newFake(t)
	f.add(t, "craterium", "1.1.0", false, "new binary 1.1.0")
	f.add(t, "craterium", "1.2.0-rc.1", true, "rc")
	src := &Source{Repo: "Craterium/Craterium", Project: "craterium", API: f.srv.URL, Keys: []string{f.pub}}
	ctx := context.Background()

	if r, err := src.Latest(ctx, "1.1.0", false); err != nil || r != nil {
		t.Fatalf("up to date: %v %v", r, err)
	}
	r, err := src.Latest(ctx, "1.0.0", false)
	if err != nil || r == nil || r.Version != "1.1.0" {
		t.Fatalf("stable: %+v %v", r, err)
	}
	if rc, _ := src.Latest(ctx, "1.0.0", true); rc == nil || rc.Version != "1.2.0-rc.1" {
		t.Fatalf("pre-release: %+v", rc)
	}

	v, err := src.Verify(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "craterium")
	os.WriteFile(exe, []byte("old binary"), 0o755)
	next, err := src.FetchBinary(ctx, v, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := Replace(exe, next); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(exe); string(b) != "new binary 1.1.0" {
		t.Fatalf("binary now %q", b)
	}
	if b, _ := os.ReadFile(exe + ".old"); string(b) != "old binary" {
		t.Fatalf("old binary kept as %q", b)
	}

	// a key that did not sign it
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	bad := &Source{Repo: src.Repo, Project: "craterium", API: f.srv.URL, Keys: []string{base64.StdEncoding.EncodeToString(other)}}
	if _, err := bad.Verify(ctx, r); err != ErrBadSignature {
		t.Errorf("foreign key: %v", err)
	}
	// no keys at all
	none := &Source{Repo: src.Repo, Project: "craterium", API: f.srv.URL, Keys: []string{}}
	if _, err := none.Verify(ctx, r); err != ErrNoKeys {
		t.Errorf("no keys: %v", err)
	}
	// a manifest for another project
	agent := &Source{Repo: src.Repo, Project: "craterium-agent", API: f.srv.URL, Keys: []string{f.pub}}
	if _, err := agent.Verify(ctx, r); err == nil {
		t.Error("manifest of another project accepted")
	}
	// tampered checksums, tampered archive
	for _, a := range []string{ChecksumsAsset, ArchiveName("craterium", "1.1.0", runtime.GOOS, runtime.GOARCH)} {
		f.tamper = "v1.1.0/" + a
		v, err := src.Verify(ctx, r)
		if err == nil {
			_, err = src.FetchBinary(ctx, v, dir)
		}
		if err == nil {
			t.Errorf("tampered %s accepted", a)
		}
	}
	f.tamper = ""
	_ = fmt.Sprint()
}
