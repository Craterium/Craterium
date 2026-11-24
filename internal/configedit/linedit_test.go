package configedit

import (
	"os"
	"strings"
	"testing"
)

func readTestdata(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An edit must change exactly the edited value and leave every other byte alone:
// blank lines, comments, list indentation, quoting, folded text.
func TestYAMLEditIsByteExact(t *testing.T) {
	cases := []struct {
		file     string
		set      map[string]any
		old, new string
	}{
		{"paper-global.yml", map[string]any{"proxies.proxy-protocol": true}, "proxy-protocol: false", "proxy-protocol: true"},
		{"paper-global.yml", map[string]any{"proxies.velocity.secret": "s3cr:et"}, "secret: ''", "secret: 's3cr:et'"},
		{"paper-global.yml", map[string]any{"packet-limiter.all-packets.interval": float64(8)}, "interval: 7.0", "interval: 8.0"},
		{"paper-global.yml", map[string]any{"watchdog.early-warning-delay": float64(20000)}, "early-warning-delay: 10000", "early-warning-delay: 20000"},
		{"paper-global.yml", map[string]any{"messages.kick.connection-throttle": "Slow down"}, "connection-throttle: Connection throttled! Please wait before reconnecting.", "connection-throttle: Slow down"},
		{"essentials-config.yml", map[string]any{"heal-cooldown": float64(30)}, "heal-cooldown: 60", "heal-cooldown: 30"},
		{"essentials-config.yml", map[string]any{"teleport-cooldown": float64(5)}, "teleport-cooldown: 0 # seconds", "teleport-cooldown: 5 # seconds"},
		{"essentials-config.yml", map[string]any{"ops-name-color": "c"}, "ops-name-color: '4'", "ops-name-color: 'c'"},
		{"essentials-config.yml", map[string]any{"chat.group-formats.admins": `{DISPLAYNAME} "x"`}, `admins: "{WORLDNAME} &c[{GROUP}]&r {DISPLAYNAME}&7:&c {MESSAGE}"`, `admins: "{DISPLAYNAME} \"x\""`},
		{"essentials-config.yml", map[string]any{"motd": "Hi\nthere"}, `motd: "Welcome, {PLAYER}!\nType /help"`, `motd: "Hi\nthere"`},
		{"essentials-config.yml", map[string]any{"inline.y": "three", "inline.x": float64(2)}, "inline: {x: 1, y: two}", "inline: {x: 2, y: three}"},
		{"essentials-config.yml", map[string]any{"kits.tools.delay": float64(0)}, "    delay: 10\n", "    delay: 0\n"},
	}
	for _, c := range cases {
		in := readTestdata(t, c.file)
		if strings.Count(in, c.old) != 1 {
			t.Fatalf("fixture %s: %q must occur once", c.file, c.old)
		}
		out, err := SetYAML([]byte(in), c.set)
		if err != nil {
			t.Errorf("%s %v: %v", c.file, c.set, err)
			continue
		}
		if want := strings.Replace(in, c.old, c.new, 1); string(out) != want {
			t.Errorf("%s %v: output differs from a one-value change:\n%s", c.file, c.set, out)
		}
	}
}

func TestYAMLRefusesWhatItCannotEditSafely(t *testing.T) {
	in := readTestdata(t, "essentials-config.yml")
	for _, set := range []map[string]any{
		{"folded": "x"},         // block scalar
		{"long-plain": "x"},     // plain scalar over two lines
		{"anchors.tagged": "6"}, // explicit tag
		{"anchors.own": 8.0},    // anchored value: its alias would silently change too
		{"nope": "x"},           // unknown key
		{"kits.tools": "x"},     // a map, not a value
	} {
		if out, err := SetYAML([]byte(in), set); err == nil {
			t.Errorf("%v accepted:\n%s", set, out)
		}
	}
	// editing inside an anchored map is fine: the alias follows, as YAML means it
	out, err := SetYAML([]byte(in), map[string]any{"anchors.base.x": 2.0})
	if err != nil || !strings.Contains(string(out), "    x: 2\n  copy: *b") {
		t.Errorf("anchored map edit: %v\n%s", err, out)
	}
}

func TestYAMLKeepsCRLF(t *testing.T) {
	in := "# head\r\na: 1\r\n\r\nb:\r\n  c: x # note\r\n"
	out, err := SetYAML([]byte(in), map[string]any{"b.c": "z", "a": float64(2)})
	if err != nil {
		t.Fatal(err)
	}
	if want := "# head\r\na: 2\r\n\r\nb:\r\n  c: z # note\r\n"; string(out) != want {
		t.Fatalf("got %q", out)
	}
}

func TestYAMLValuesThatNeedQuotes(t *testing.T) {
	in := "a: plain\n"
	for v, want := range map[string]string{
		"yes":        "a: 'yes'\n",
		"123":        "a: '123'\n",
		"#hash":      "a: '#hash'\n",
		"it's: here": "a: 'it''s: here'\n",
		"":           "a: ''\n",
		"tab\there":  "a: \"tab\\there\"\n",
		"just words": "a: just words\n",
	} {
		out, err := SetYAML([]byte(in), map[string]any{"a": v})
		if err != nil {
			t.Errorf("%q: %v", v, err)
			continue
		}
		if string(out) != want {
			t.Errorf("%q: got %q want %q", v, out, want)
		}
		if got, _ := YAMLScalars(out); len(got) != 1 || got[0].Value != v {
			t.Errorf("%q: read back %v", v, got)
		}
	}
}

func TestTOMLArrayOfTablesNotConfused(t *testing.T) {
	in := `[a]
k = 1

[[servers]]
k = 2

[b]
k = 3
`
	out, err := SetTOML([]byte(in), map[string]any{"a.k": float64(9), "b.k": float64(8)})
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(strings.Replace(in, "k = 1", "k = 9", 1), "k = 3", "k = 8", 1); string(out) != want {
		t.Fatalf("got:\n%s", out)
	}
}

func TestTOMLRefusesMultilineStringTrap(t *testing.T) {
	// a line inside a multi-line string looks like a key; editing it must be refused
	in := "text = \"\"\"\nk = 1\n\"\"\"\nk = 2\n"
	if out, err := SetTOML([]byte(in), map[string]any{"k": float64(5)}); err == nil {
		t.Fatalf("accepted:\n%s", out)
	}
}

func TestYAMLHelpSkipsCommentedCodeAndNulls(t *testing.T) {
	vals, err := YAMLScalars([]byte(readTestdata(t, "essentials-config.yml")))
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]Scalar{}
	for _, v := range vals {
		by[v.Key] = v
	}
	if _, ok := by["nick-blacklist"]; ok {
		t.Error("empty list nick-blacklist offered as a text field")
	}
	if c := by["teleport-cooldown"].Comment; c != "seconds" {
		t.Errorf("teleport-cooldown help = %q, want %q", c, "seconds")
	}
	if c := by["ops-name-color"].Comment; c != "Set this to true to override the default /nick." {
		t.Errorf("ops-name-color help = %q", c)
	}
	if c := by["chat.group-formats.admins"].Comment; c != "" {
		t.Errorf("admins help = %q (commented-out default should be dropped)", c)
	}
}
