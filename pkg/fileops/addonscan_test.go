package fileops

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A scan with the previous result reuses the hashes of jars whose size and
// modification time did not change; changed ones are read again.
func TestAddonScanReusesKnownHashes(t *testing.T) {
	root, dir := openRoot(t)
	p := filepath.Join(dir, "plugins")
	os.MkdirAll(p, 0o755)
	os.WriteFile(filepath.Join(p, "a.jar"), []byte("aaaa"), 0o644)
	os.WriteFile(filepath.Join(p, "b.jar"), []byte("bbbb"), 0o644)
	scan := func(known []AddonJar) []AddonJar {
		raw, _ := json.Marshal(AddonScanParams{Dir: "plugins", Known: known})
		res, err := DoContext(context.Background(), root, OpAddonScan, raw)
		if err != nil {
			t.Fatal(err)
		}
		// through JSON, like the agent connection
		var out AddonScan
		b, _ := json.Marshal(res)
		json.Unmarshal(b, &out)
		return out.Jars
	}
	mt := time.Now().Add(-time.Hour).Truncate(time.Second)
	os.Chtimes(filepath.Join(p, "a.jar"), mt, mt)
	first := scan(nil)
	// same size and time, other bytes: the known hashes are kept (so it was not read)
	os.WriteFile(filepath.Join(p, "a.jar"), []byte("AAAA"), 0o644)
	os.Chtimes(filepath.Join(p, "a.jar"), mt, mt)
	_, _, oldA := sums([]byte("aaaa"))
	if got := scan(first); got[0].SHA512 != oldA {
		t.Fatalf("unchanged jar hashed again: %+v", got[0])
	}
	// a new modification time: hashed again
	now := time.Now()
	os.Chtimes(filepath.Join(p, "a.jar"), now, now)
	_, _, newA := sums([]byte("AAAA"))
	if got := scan(first); got[0].SHA512 != newA || got[1].Name != "b.jar" {
		t.Fatalf("changed jar not hashed again: %+v", got)
	}
	// known entries without hashes are never trusted
	if got := scan([]AddonJar{{Name: "b.jar", Size: 4, ModTime: first[1].ModTime}}); got[1].SHA512 == "" {
		t.Fatalf("empty known hashes used: %+v", got[1])
	}
}
