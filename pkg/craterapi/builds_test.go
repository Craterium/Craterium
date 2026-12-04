package craterapi

import (
	"context"
	"crypto/sha1"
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

func TestDownloadNeedsChecksum(t *testing.T) {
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

	// no checksum at all: refused before anything is fetched
	if _, err := dl(&Artifact{FileName: "x.jar", DownloadURL: "/dl", Checksums: map[string]string{}}); !errors.Is(err, ErrUnverified) {
		t.Fatalf("no checksum: %v", err)
	}
	// only a sha1 (Mojang's vanilla jars): checked against it
	s1 := sha1.Sum(jar)
	if got, err := dl(&Artifact{FileName: "x.jar", DownloadURL: "/dl", Checksums: map[string]string{"sha1": hex.EncodeToString(s1[:])}}); err != nil || got != string(jar) {
		t.Fatalf("sha1 verified: %q %v", got, err)
	}
	if _, err := dl(&Artifact{FileName: "x.jar", DownloadURL: "/dl", Checksums: map[string]string{"sha1": "abc"}}); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("wrong sha1: %v", err)
	}
	// the strongest one counts: a wrong sha512 fails even with a right sha1
	if _, err := dl(&Artifact{FileName: "x.jar", DownloadURL: "/dl", Checksums: map[string]string{"sha1": hex.EncodeToString(s1[:]), "sha512": strings.Repeat("0", 128)}}); err == nil || !strings.Contains(err.Error(), "sha512") {
		t.Fatalf("wrong sha512: %v", err)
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
