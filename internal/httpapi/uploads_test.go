package httpapi

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestChunkedUpload(t *testing.T) {
	fp := newFilesPanel(t)
	fp.srv.uploads = newUploadStore(t.TempDir())
	base := "/api/v1/servers/" + fp.id

	data := make([]byte, 2*uploadChunk+3) // three parts, the last one 3 bytes
	for i := range data {
		data[i] = byte(i * 7)
	}
	var st struct {
		ID     string `json:"id"`
		Chunk  int    `json:"chunk_size"`
		Chunks int    `json:"chunks"`
	}
	if c := fp.admin.do("POST", "/api/v1/uploads", map[string]any{"size": len(data)}, &st); c != 201 || st.Chunks != 3 || st.Chunk != uploadChunk {
		t.Fatalf("start: %d %+v", c, st)
	}
	part := func(who *testPanel, id string, i int, b []byte) int {
		t.Helper()
		res := who.raw("PUT", fmt.Sprintf("/api/v1/uploads/%s?chunk=%d", id, i), "application/octet-stream", bytes.NewReader(b))
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return res.StatusCode
	}
	chunk := func(i int) []byte { return data[i*uploadChunk : min((i+1)*uploadChunk, len(data))] }
	finish := func(who *testPanel, id, p string) int {
		t.Helper()
		res := who.raw("POST", base+"/files/upload?path="+p+"&upload="+id, "application/octet-stream", nil)
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		return res.StatusCode
	}

	if c := part(fp.admin, st.ID, 1, chunk(1)[:100]); c != 422 {
		t.Fatalf("short part: %d", c)
	}
	if c := part(fp.admin, st.ID, 3, []byte("x")); c != 422 {
		t.Fatalf("part out of range: %d", c)
	}
	// any order, a retry counts once
	for _, i := range []int{2, 0, 0} {
		if c := part(fp.admin, st.ID, i, chunk(i)); c != 204 {
			t.Fatalf("part %d: %d", i, c)
		}
	}
	if c := finish(fp.admin, st.ID, "big.bin"); c != 409 {
		t.Fatalf("finish with a part missing: %d", c)
	}
	// another user can neither add to it nor use it
	if c := part(fp.viewer, st.ID, 1, chunk(1)); c != 404 {
		t.Fatalf("viewer adds a part: %d", c)
	}
	if c := part(fp.admin, st.ID, 1, chunk(1)); c != 204 {
		t.Fatalf("part 1: %d", c)
	}
	if c := finish(fp.admin, st.ID, "plugins/big.bin"); c != 201 {
		t.Fatalf("finish: %d", c)
	}
	got, err := os.ReadFile(filepath.Join(fp.dir, "plugins", "big.bin"))
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("assembled file differs (%d bytes, err %v)", len(got), err)
	}
	if c := finish(fp.admin, st.ID, "again.bin"); c != 404 {
		t.Fatalf("an upload is used once: %d", c)
	}
	if left, _ := os.ReadDir(fp.srv.uploads.dir); len(left) != 0 {
		t.Fatalf("staged files left: %v", left)
	}

	// the rights of the endpoint still apply: a viewer's own upload is refused
	var vs struct {
		ID string `json:"id"`
	}
	if c := fp.viewer.do("POST", "/api/v1/uploads", map[string]any{"size": 3}, &vs); c != 201 {
		t.Fatalf("viewer start: %d", c)
	}
	if c := part(fp.viewer, vs.ID, 0, []byte("abc")); c != 204 {
		t.Fatalf("viewer part: %d", c)
	}
	if c := finish(fp.viewer, vs.ID, "evil.jar"); c != 403 {
		t.Fatalf("viewer finish: %d", c)
	}
	if c := fp.viewer.do("DELETE", "/api/v1/uploads/"+vs.ID, nil, nil); c != 204 {
		t.Fatalf("viewer cancel: %d", c)
	}
	if left, _ := os.ReadDir(fp.srv.uploads.dir); len(left) != 0 {
		t.Fatalf("cancelled upload left: %v", left)
	}

	// an empty file is one request less: no parts
	var es struct {
		ID     string `json:"id"`
		Chunks int    `json:"chunks"`
	}
	if c := fp.admin.do("POST", "/api/v1/uploads", map[string]any{"size": 0}, &es); c != 201 || es.Chunks != 0 {
		t.Fatalf("empty start: %d %+v", c, es)
	}
	if c := finish(fp.admin, es.ID, "empty.txt"); c != 201 {
		t.Fatalf("empty finish: %d", c)
	}
	if fi, err := os.Stat(filepath.Join(fp.dir, "empty.txt")); err != nil || fi.Size() != 0 {
		t.Fatalf("empty file: %v %v", fi, err)
	}
	if c := fp.admin.do("POST", "/api/v1/uploads", map[string]any{"size": int64(1) << 40}, nil); c != 413 {
		t.Fatalf("too big: %d", c)
	}
}
