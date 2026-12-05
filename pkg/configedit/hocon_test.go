package configedit

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func readDefault(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/defaults/" + p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func hoconValues(t *testing.T, in string) map[string]Scalar {
	t.Helper()
	vals, err := HOCONScalars([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Scalar{}
	for _, v := range vals {
		out[v.Key] = v
	}
	return out
}

// Edits on BlueMap's real files replace only the value token.
func TestHOCONEditIsByteExact(t *testing.T) {
	cases := []struct {
		file     string
		set      map[string]any
		old, new string
	}{
		{"plugins/BlueMap/core.conf", map[string]any{"accept-download": true}, "accept-download: false", "accept-download: true"},
		{"plugins/BlueMap/core.conf", map[string]any{"render-thread-count": float64(-2)}, "render-thread-count: 1\n", "render-thread-count: -2\n"},
		{"plugins/BlueMap/core.conf", map[string]any{"log.append": true}, "  append: false", "  append: true"},
		{"plugins/BlueMap/core.conf", map[string]any{"data": "data/bm"}, `data: "bluemap"`, `data: "data/bm"`},
		{"plugins/BlueMap/webserver.conf", map[string]any{"port": float64(8200)}, "port: 8100", "port: 8200"},
		{"plugins/BlueMap/webserver.conf", map[string]any{"additional-headers.CDN-Cache-Control": "max-age=5"}, `"CDN-Cache-Control": "max-age=60"`, `"CDN-Cache-Control": "max-age=5"`},
		{"plugins/BlueMap/maps/world.conf", map[string]any{"ambient-light": 0.25}, "ambient-light: 0.1", "ambient-light: 0.25"},
		{"plugins/BlueMap/maps/world.conf", map[string]any{"ambient-light": float64(1)}, "ambient-light: 0.1", "ambient-light: 1.0"},
		{"plugins/BlueMap/maps/world.conf", map[string]any{"name": `My "big" map`}, `name: "world (overworld)"`, `name: "My \"big\" map"`},
		{"plugins/BlueMap/maps/world.conf", map[string]any{"remove-caves-below-y": float64(-64), "enable-hires": false}, "remove-caves-below-y: 55", "remove-caves-below-y: -64"},
	}
	for _, c := range cases {
		in := readDefault(t, c.file)
		if strings.Count(in, c.old) != 1 {
			t.Fatalf("%s: %q must occur once", c.file, c.old)
		}
		out, err := SetHOCON([]byte(in), c.set)
		if err != nil {
			t.Errorf("%s %v: %v", c.file, c.set, err)
			continue
		}
		want := strings.Replace(in, c.old, c.new, 1)
		if _, ok := c.set["enable-hires"]; ok {
			want = strings.Replace(want, "enable-hires: true", "enable-hires: false", 1)
		}
		if string(out) != want {
			t.Errorf("%s %v: output differs from a one-value change:\n%s", c.file, c.set, out)
		}
	}
}

func TestHOCONSyntax(t *testing.T) {
	const in = "\ufeff" + `# The storage
// several lines
storage-type: file
web.port = 8100
a.b { c = 1, d: "x" }
block {
  # inner
  n: 1.5
  deep {
    flag: on-off
  }
}
"quoted.key": 1
"Plain-Key": 2
start-pos: { x: 0, z: 0 }
list: [
  { name: "a" }
  1, 2
]
empty: null
url: "http://example.com/a"

# dropped by the blank line

after: true // trailing
`
	got := hoconValues(t, in)
	var keys []string
	for k := range got {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"Plain-Key", "after", "block.deep.flag", "block.n", "storage-type", "url", "web.port"}
	if !slices.Equal(keys, want) {
		t.Fatalf("keys %v, want %v", keys, want)
	}
	if v := got["storage-type"]; v.Value != "file" || v.Comment != "The storage\nseveral lines" {
		t.Errorf("storage-type: %+v", v)
	}
	if v := got["web.port"]; v.Value != int64(8100) {
		t.Errorf("web.port: %+v", v)
	}
	if v := got["block.n"]; v.Value != 1.5 || v.Comment != "inner" {
		t.Errorf("block.n: %+v", v)
	}
	if v := got["block.deep.flag"]; v.Value != "on-off" {
		t.Errorf("block.deep.flag: %+v", v)
	}
	if v := got["after"]; v.Value != true || v.Comment != "" {
		t.Errorf("after: %+v", v)
	}
	if v := got["url"]; v.Value != "http://example.com/a" {
		t.Errorf("url: %+v", v)
	}

	// unquoted strings stay unquoted when they can; anything that would read
	// as something else is quoted
	for v, lit := range map[string]string{
		"sql":       "storage-type: sql\n",
		"two words": `storage-type: "two words"` + "\n",
		"true":      `storage-type: "true"` + "\n",
		"8100":      `storage-type: "8100"` + "\n",
		"a//b":      `storage-type: "a//b"` + "\n",
		"${x}":      `storage-type: "${x}"` + "\n",
		"":          `storage-type: ""` + "\n",
	} {
		out, err := SetHOCON([]byte(in), map[string]any{"storage-type": v})
		if err != nil {
			t.Errorf("%q: %v", v, err)
			continue
		}
		if want := strings.Replace(in, "storage-type: file\n", lit, 1); string(out) != want {
			t.Errorf("%q: got\n%s", v, out)
		}
		if got := hoconValues(t, string(out))["storage-type"].Value; got != v {
			t.Errorf("%q reads back as %q", v, got)
		}
	}
	out, err := SetHOCON([]byte(in), map[string]any{"block.n": float64(2), "web.port": float64(8200)})
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(strings.Replace(in, "n: 1.5", "n: 2.0", 1), "web.port = 8100", "web.port = 8200", 1); string(out) != want {
		t.Errorf("got\n%s", out)
	}
	if _, err := SetHOCON([]byte(in), map[string]any{"start-pos.x": float64(5)}); err == nil {
		t.Error("an inline object's value was edited")
	}
	if _, err := SetHOCON([]byte(in), map[string]any{"missing": true}); err == nil {
		t.Error("an unknown key was added")
	}
}

func TestHOCONRootBracesCommasAndCRLF(t *testing.T) {
	in := "{\r\n  # Port\r\n  port: 8100,\r\n  user: \"root\",\r\n}\r\n"
	got := hoconValues(t, in)
	if got["port"].Value != int64(8100) || got["port"].Comment != "Port" || got["user"].Value != "root" {
		t.Fatalf("%+v", got)
	}
	out, err := SetHOCON([]byte(in), map[string]any{"port": float64(9000), "user": "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if want := "{\r\n  # Port\r\n  port: 9000,\r\n  user: \"admin\",\r\n}\r\n"; string(out) != want {
		t.Errorf("got %q", out)
	}
}

// What the parser does not understand is an error, so the UI falls back to
// the text editor instead of guessing.
func TestHOCONRefusesUnsupported(t *testing.T) {
	for name, in := range map[string]string{
		"substitution":         "a: ${b}\n",
		"optional subst":       "a: ${?b}\n",
		"include":              "include \"other.conf\"\n",
		"include file()":       "include file(\"x.conf\")\n",
		"triple quotes":        "a: \"\"\"x\"\"\"\n",
		"triple quoted key":    "\"\"\"a\"\"\": 1\n",
		"append":               "a += 1\n",
		"concatenation":        "a: b c\n",
		"quoted concatenation": "a: \"x\" y\n",
		"number concatenation": "a: 1 2\n",
		"duplicate":            "a: 1\na: 2\n",
		"duplicate dotted":     "a.b: 1\na { b: 2 }\n",
		"object then scalar":   "a { b: 1 }\na: 2\n",
		"mixed key":            "a.\"b\": 1\n",
		"missing value":        "a:\n",
		"unclosed object":      "a {\n b: 1\n",
		"unclosed array":       "a: [1, 2\n",
		"stray brace":          "a: 1\n}\n",
		"unterminated string":  "a: \"x\n",
		"text after root":      "{ a: 1 }\nb: 2\n",
		"not utf-8":            "a: \"\xff\"\n",
	} {
		if _, err := HOCONScalars([]byte(in)); err == nil {
			t.Errorf("%s: parsed %q", name, in)
		}
		if _, err := Build("plugins/BlueMap/core.conf", []byte(in)); err == nil {
			t.Errorf("%s: Build accepted %q", name, in)
		}
		if _, err := Apply("plugins/BlueMap/core.conf", []byte(in), map[string]any{"accept-download": true}); err == nil {
			t.Errorf("%s: Apply accepted %q", name, in)
		}
	}
	// a key merely named like a keyword is fine
	if got := hoconValues(t, "include-all: true\nincludes: 1\n"); len(got) != 2 {
		t.Errorf("keyword-like keys: %v", got)
	}
}

func TestHOCONBuildAndApply(t *testing.T) {
	in := readDefault(t, "plugins/BlueMap/maps/world.conf")
	doc, err := Build("plugins/BlueMap/maps/world.conf", []byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if doc.Format != "hocon" || !doc.Curated || doc.Title != "BlueMap map (world)" {
		t.Errorf("doc: %s %v %q", doc.Format, doc.Curated, doc.Title)
	}
	fields := map[string]Field{}
	for _, sec := range append(doc.Sections, doc.Other...) {
		for _, f := range sec.Fields {
			fields[f.Key] = f
		}
	}
	for _, k := range []string{"start-pos.x", "render-mask", "marker-sets"} {
		if _, ok := fields[k]; ok {
			t.Errorf("%s is offered", k)
		}
	}
	if f := fields["sky-light"]; f.Value != int64(1) || !strings.Contains(f.Help, "sky light strength") {
		t.Errorf("sky-light generic field: %+v", f)
	}
	out, err := Apply("plugins/BlueMap/maps/world.conf", []byte(in), map[string]any{"ambient-light": 0.5, "sorting": float64(3)})
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(strings.Replace(in, "ambient-light: 0.1", "ambient-light: 0.5", 1), "sorting: 0", "sorting: 3", 1)
	if string(out) != want {
		t.Errorf("Apply changed more than the values:\n%s", out)
	}
	if _, err := Apply("plugins/BlueMap/maps/world.conf", []byte(in), map[string]any{"ambient-light": 2.0}); err == nil {
		t.Error("ambient-light above its max accepted")
	}
}
