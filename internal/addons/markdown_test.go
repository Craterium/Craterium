package addons

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// flat collects every text, href and src in blocks.
func flat(bs []Block) (texts, hrefs, srcs []string) {
	var in func([]Inline)
	in = func(xs []Inline) {
		for _, x := range xs {
			texts = append(texts, x.Text)
			if x.Href != "" {
				hrefs = append(hrefs, x.Href)
			}
			if x.Src != "" {
				srcs = append(srcs, x.Src)
			}
			in(x.In)
		}
	}
	var walk func([]Block)
	walk = func(bs []Block) {
		for _, b := range bs {
			texts = append(texts, b.Text)
			in(b.In)
			for _, it := range b.Items {
				in(it.In)
			}
			for _, r := range b.Rows {
				for _, c := range r {
					in(c)
				}
			}
			walk(b.Blocks)
		}
	}
	walk(bs)
	return
}

func TestRenderDropsHTML(t *testing.T) {
	md := `<h2 align="center">Hello <b>World</b></h2>
<p align="center"><a href="https://example.com/x"><img src="https://cdn.modrinth.com/data/abc/icon.png" alt="Logo"></a></p>
<script>alert(1)</script><iframe src="https://evil.example"></iframe>
<img src="https://i.imgur.com/tracker.png" alt="Remote">
<img src=x onerror=alert(1)>
[click](javascript:alert(1)) and [ok](https://example.org) and <a href="data:text/html,x">data</a>
<style>body{display:none}</style><!-- secret comment -->
<details><summary>More</summary>Inside<br>next line</details>

` + "```html\n<b>kept as code</b>\n```"
	blocks := Render(md)
	texts, hrefs, srcs := flat(blocks)
	all := strings.Join(texts, "|")
	for _, bad := range []string{"alert(1)", "display:none", "secret comment", "<script", "<iframe", "onerror"} {
		if strings.Contains(all, bad) {
			t.Errorf("%q survived: %s", bad, all)
		}
	}
	for _, h := range hrefs {
		if !strings.HasPrefix(h, "https://") {
			t.Errorf("unsafe href %q", h)
		}
	}
	if len(srcs) != 1 || !strings.HasPrefix(srcs[0], ImagePath+"?url=https%3A%2F%2Fcdn.modrinth.com") {
		t.Errorf("only the Modrinth CDN image should be proxied: %v", srcs)
	}
	if !strings.Contains(strings.Join(hrefs, " "), "https://i.imgur.com/tracker.png") {
		t.Error("a remote image should become a link")
	}
	if blocks[0].T != "h" || blocks[0].Level != 2 {
		t.Errorf("heading: %+v", blocks[0])
	}
	last := blocks[len(blocks)-1]
	if last.T != "code" || last.Text != "<b>kept as code</b>" {
		t.Errorf("code block: %+v", last)
	}
	b, _ := json.Marshal(blocks)
	if strings.Contains(string(b), "javascript") {
		t.Error("javascript: URL in output")
	}
}

func TestRenderMarkdown(t *testing.T) {
	md := "# Title\n\nSome **bold**, *it*, ~~gone~~, `code` and snake_case_name.\nSame paragraph.  \nNew line.\n\n" +
		"- one\n- two\n  - nested\n\n1. first\n2. second\n\n> quoted\n\n---\n\n| Cmd | Perm |\n|---|---|\n| /chunky | chunky.use |\n\nSee https://example.com/docs."
	bs := Render(md)
	kinds := []string{}
	for _, b := range bs {
		kinds = append(kinds, b.T)
	}
	if got := strings.Join(kinds, ","); got != "h,p,ul,ol,quote,hr,table,p" {
		t.Fatalf("blocks: %s", got)
	}
	p := bs[1].In
	var bold, ital, strike, code, br bool
	for _, x := range p {
		bold = bold || (x.B && x.Text == "bold")
		ital = ital || (x.I && x.Text == "it")
		strike = strike || (x.S && x.Text == "gone")
		code = code || (x.T == "code" && x.Text == "code")
		br = br || x.T == "br"
	}
	if !bold || !ital || !strike || !code || !br {
		t.Errorf("inline styles: %+v", p)
	}
	texts, _, _ := flat(bs[1:2])
	if !strings.Contains(strings.Join(texts, ""), "snake_case_name. Same paragraph.") {
		t.Errorf("soft break or intraword underscore: %q", strings.Join(texts, ""))
	}
	if bs[2].Items[2].Level != 1 {
		t.Errorf("nested item: %+v", bs[2].Items)
	}
	if len(bs[6].Rows) != 2 || len(bs[6].Rows[1]) != 2 {
		t.Errorf("table: %+v", bs[6].Rows)
	}
	if l := bs[7].In[1]; l.T != "link" || l.Href != "https://example.com/docs" {
		t.Errorf("bare URL: %+v", bs[7].In)
	}
}

// The recorded descriptions render without HTML leaking through.
func TestRenderRecorded(t *testing.T) {
	var p struct{ Body string }
	b, _ := os.ReadFile("testdata/modrinth/project_fALzjamp.json")
	json.Unmarshal(b, &p)
	page, _ := os.ReadFile("testdata/hangar/page_ViaBackwards.md")
	for name, md := range map[string]string{"modrinth": p.Body, "hangar": string(page)} {
		bs := Render(md)
		if len(bs) < 3 {
			t.Errorf("%s: %d blocks", name, len(bs))
		}
		texts, _, _ := flat(bs)
		if all := strings.Join(texts, " "); strings.Contains(all, "<h2") || strings.Contains(all, "<h3") || strings.Contains(all, "</br") || strings.Contains(all, "<p ") {
			t.Errorf("%s: HTML tags left in text", name)
		}
	}
}

func TestImageURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://cdn.modrinth.com/data/x/icon.png":                 true,
		"https://hangarcdn.papermc.io/avatars/project/12.webp?v=1": true,
		"http://cdn.modrinth.com/data/x/icon.png":                  false,
		"https://evil.example/cdn.modrinth.com/x.png":              false,
		"https://user@cdn.modrinth.com/x.png":                      false,
		"javascript:alert(1)":                                      false,
		"":                                                         false,
	} {
		if (ImageURL(raw) != "") != ok {
			t.Errorf("ImageURL(%q) = %q", raw, ImageURL(raw))
		}
	}
}

func TestPlatformFor(t *testing.T) {
	cases := []struct {
		software, kind, dir, hangar, gv string
		supported                       bool
	}{
		{"paper", "server", "plugins", "PAPER", "1.21.11", true},
		{"purpur", "server", "plugins", "PAPER", "1.21.11", true},
		{"velocity", "proxy", "plugins", "VELOCITY", "", true},
		{"fabric", "loader", "mods", "", "1.21.11", true},
		{"neoforge", "loader", "mods", "", "1.21.11", true},
		{"vanilla", "server", "", "", "", false},
		{"bedrock", "server", "", "", "", false},
	}
	for _, c := range cases {
		p := For(c.software, c.kind, "1.21.11")
		if p.Supported != c.supported || p.Dir != c.dir || p.Hangar != c.hangar || p.GameVersion != c.gv {
			t.Errorf("%s: %+v", c.software, p)
		}
		if !c.supported && p.Reason == "" {
			t.Errorf("%s: no reason", c.software)
		}
	}
	if !For("paper", "server", "1.21.11").Fits([]string{"bukkit"}) || For("paper", "server", "1.21.11").Fits([]string{"fabric"}) {
		t.Error("Fits")
	}
	if p := For("fabric", "loader", "1.21.11"); p.Has(Hangar) || p.Label != "Mods" {
		t.Errorf("fabric: %+v", p)
	}
}
