package httpapi

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/gameproxy/limbo"
)

// structureNBT is a structure block's file: size 2×1×1, two stone blocks.
func structureNBT(t *testing.T) []byte {
	t.Helper()
	var b []byte
	str := func(s string) { b = binary.BigEndian.AppendUint16(b, uint16(len(s))); b = append(b, s...) }
	tag := func(typ byte, name string) { b = append(b, typ); str(name) }
	i32 := func(v int32) { b = binary.BigEndian.AppendUint32(b, uint32(v)) }
	tag(10, "")
	tag(9, "size")
	b = append(b, 3)
	i32(3)
	i32(2)
	i32(1)
	i32(1)
	tag(9, "palette")
	b = append(b, 10)
	i32(1)
	tag(8, "Name")
	str("minecraft:stone")
	b = append(b, 0)
	tag(9, "blocks")
	b = append(b, 10)
	i32(2)
	for x := int32(0); x < 2; x++ {
		tag(3, "state")
		i32(0)
		tag(9, "pos")
		b = append(b, 3)
		i32(3)
		i32(x)
		i32(0)
		i32(0)
		b = append(b, 0)
	}
	b = append(b, 0)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(b)
	zw.Close()
	return buf.Bytes()
}

func TestLimboWorld(t *testing.T) {
	fp := newFilesPanel(t)
	fp.srv.cfg.Data.Dir = t.TempDir()
	base := "/api/v1/servers/" + fp.id

	var v struct {
		LimboWorld string `json:"limbo_world"`
	}
	if c := fp.admin.do("GET", base, nil, &v); c != 200 || v.LimboWorld != "void" {
		t.Fatalf("default: %d %q", c, v.LimboWorld)
	}
	if c := fp.admin.do("PATCH", base, map[string]any{"limbo_world": "castle"}, nil); c != 422 {
		t.Errorf("unknown world: %d", c)
	}
	if c := fp.admin.do("PATCH", base, map[string]any{"limbo_world": "room"}, &v); c != 200 || v.LimboWorld != "room" {
		t.Errorf("room: %d %q", c, v.LimboWorld)
	}
	if c := fp.admin.do("GET", base+"/limbo-structure", nil, nil); c != 404 {
		t.Errorf("no structure yet: %d", c)
	}

	upload := func(p *testPanel, body []byte) (int, map[string]any) {
		res := p.raw("POST", base+"/limbo-structure", "application/octet-stream", bytes.NewReader(body))
		defer res.Body.Close()
		var out map[string]any
		json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	if c, _ := upload(fp.viewer, structureNBT(t)); c != 403 {
		t.Errorf("viewer upload: %d", c)
	}
	if c, out := upload(fp.admin, []byte("no nbt here")); c != 422 || !strings.Contains(out["detail"].(string), "structure block") {
		t.Errorf("garbage: %d %v", c, out)
	}
	if c, _ := upload(fp.admin, bytes.Repeat([]byte{1}, limbo.MaxStructureFile+1)); c != http.StatusRequestEntityTooLarge {
		t.Errorf("too large: %d", c)
	}
	c, out := upload(fp.admin, structureNBT(t))
	if c != 200 || out["blocks"].(float64) != 2 {
		t.Fatalf("upload: %d %v", c, out)
	}
	path := limbo.StructurePath(fp.srv.cfg.Data.Dir, fp.id)
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	var info struct {
		Size [3]int `json:"size"`
	}
	if c := fp.admin.do("GET", base+"/limbo-structure", nil, &info); c != 200 || info.Size != [3]int{2, 1, 1} {
		t.Errorf("info: %d %v", c, info)
	}
	if c := fp.admin.do("PATCH", base, map[string]any{"limbo_world": "custom"}, &v); c != 200 || v.LimboWorld != "custom" {
		t.Errorf("custom: %d %q", c, v.LimboWorld)
	}
	if c := fp.admin.do("DELETE", base+"/limbo-structure", nil, nil); c != 204 {
		t.Errorf("delete: %d", c)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the file is still there: %v", err)
	}
}
