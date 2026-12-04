package craterapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDownloadNeedsSHA256(t *testing.T) {
	jar := []byte("server jar bytes")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(jar) }))
	defer ts.Close()
	sum := sha256.Sum256(jar)
	c := New("test")
	ctx := context.Background()

	dl := func(a *Artifact) (string, error) {
		dir := t.TempDir()
		err := c.Download(ctx, ts.URL, a, false, dir, "server.jar", nil)
		b, _ := os.ReadFile(filepath.Join(dir, "server.jar"))
		if entries, _ := os.ReadDir(dir); err != nil && len(entries) != 0 {
			t.Errorf("files left after a refused download: %v", entries)
		}
		return string(b), err
	}

	// no sha256: refused before anything is fetched
	if _, err := dl(&Artifact{FileName: "x.jar", DownloadURL: "/dl", Checksums: map[string]string{"sha1": "abc"}}); !errors.Is(err, ErrUnverified) {
		t.Fatalf("no sha256: %v", err)
	}
	// confirmed by an admin
	if got, err := dl(&Artifact{FileName: "x.jar", DownloadURL: "/dl", AllowUnverified: true}); err != nil || got != string(jar) {
		t.Fatalf("unverified allowed: %q %v", got, err)
	}
	// with a sha256: checked
	if got, err := dl(&Artifact{FileName: "x.jar", DownloadURL: "/dl", Checksums: map[string]string{"sha256": hex.EncodeToString(sum[:])}}); err != nil || got != string(jar) {
		t.Fatalf("verified: %q %v", got, err)
	}
	if _, err := dl(&Artifact{FileName: "x.jar", DownloadURL: "/dl", Checksums: map[string]string{"sha256": strings.Repeat("0", 64)}}); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("wrong sha256: %v", err)
	}
}
