package addons

// Project descriptions are Markdown with embedded HTML. They are turned into
// a small tree of blocks and inline runs that the web UI renders as plain
// elements and text, so nothing from a description is ever parsed as HTML in
// the panel's origin. HTML tags are mapped to their Markdown meaning or
// dropped; images are kept only when the panel can proxy them (ImageURL),
// otherwise they become links; only http, https and mailto links survive.

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

const (
	maxBody   = 256 << 10
	maxBlocks = 3000
)

// Inline is a run of text with its style, a link (In holds its content), an
// image or a line break.
type Inline struct {
	T    string   `json:"t"` // text, code, link, img, br
	Text string   `json:"text,omitempty"`
	B    bool     `json:"b,omitempty"`
	I    bool     `json:"i,omitempty"`
	S    bool     `json:"s,omitempty"`
	Href string   `json:"href,omitempty"`
	Src  string   `json:"src,omitempty"` // img: panel image proxy path
	In   []Inline `json:"in,omitempty"`
}

// Block is a heading, paragraph, list, code block, quote, rule or table.
type Block struct {
	T      string       `json:"t"` // h, p, ul, ol, code, quote, hr, table
	Level  int          `json:"level,omitempty"`
	In     []Inline     `json:"in,omitempty"`
	Items  []Item       `json:"items,omitempty"`
	Text   string       `json:"text,omitempty"`
	Blocks []Block      `json:"blocks,omitempty"`
	Rows   [][][]Inline `json:"rows,omitempty"` // first row: header
}

type Item struct {
	Level int      `json:"level"`
	In    []Inline `json:"in"`
}

// Render turns a description into blocks.
func Render(md string) []Block {
	if len(md) > maxBody {
		md = md[:maxBody]
	}
	md = strings.ToValidUTF8(strings.ReplaceAll(md, "\r\n", "\n"), "")
	md = stripHTML(md)
	out := parseBlocks(strings.Split(md, "\n"), 0)
	if len(out) > maxBlocks {
		out = out[:maxBlocks]
	}
	if out == nil {
		out = []Block{}
	}
	return out
}

// ---- HTML → Markdown ----

var (
	fenceRe     = regexp.MustCompile("(?m)^\\s*(```|~~~)")
	dropBlockRe = regexp.MustCompile(`(?is)<(script|style|iframe|object|embed|svg|video|audio|form|noscript|template)\b.*?</\s*(script|style|iframe|object|embed|svg|video|audio|form|noscript|template)\s*>|<!--.*?-->`)
	imgTagRe    = regexp.MustCompile(`(?is)<img\b([^>]*)>`)
	anchorRe    = regexp.MustCompile(`(?is)<a\b([^>]*)>(.*?)</a\s*>`)
	headingRe   = regexp.MustCompile(`(?is)<h([1-6])\b[^>]*>(.*?)</h[1-6]\s*>`)
	attrRe      = regexp.MustCompile(`(?is)\b(src|href|alt)\s*=\s*("([^"]*)"|'([^']*)'|([^\s>]+))`)
	knownTags   = `a|abbr|b|big|blockquote|br|center|code|dd|del|details|div|dl|dt|em|figcaption|figure|font|h[1-6]|hr|i|img|ins|kbd|li|mark|ol|p|picture|pre|s|samp|small|source|span|strike|strong|sub|summary|sup|table|tbody|td|tfoot|th|thead|tr|tt|u|ul`
	tagRe       = regexp.MustCompile(`(?is)</?(` + knownTags + `)\b[^>]*>`)
)

func attrs(s string) map[string]string {
	m := map[string]string{}
	for _, a := range attrRe.FindAllStringSubmatch(s, -1) {
		v := a[3] + a[4] + a[5]
		m[strings.ToLower(a[1])] = html.UnescapeString(v)
	}
	return m
}

// mdText makes text safe to put into generated Markdown link text.
func mdText(s string) string {
	return strings.NewReplacer("[", "(", "]", ")", "\n", " ").Replace(s)
}

// mdURL makes a URL safe inside (...).
func mdURL(s string) string {
	return strings.NewReplacer(" ", "%20", "(", "%28", ")", "%29", "\n", "").Replace(strings.TrimSpace(s))
}

// stripHTML rewrites HTML outside fenced code blocks.
func stripHTML(md string) string {
	var sb strings.Builder
	inFence := false
	var chunk []string
	flush := func() {
		if len(chunk) > 0 {
			sb.WriteString(htmlToMD(strings.Join(chunk, "\n")))
			sb.WriteString("\n")
			chunk = chunk[:0]
		}
	}
	for _, line := range strings.Split(md, "\n") {
		if fenceRe.MatchString(line) {
			if !inFence {
				flush()
			}
			inFence = !inFence
			sb.WriteString(line + "\n")
			continue
		}
		if inFence {
			sb.WriteString(line + "\n")
		} else {
			chunk = append(chunk, line)
		}
	}
	flush()
	return sb.String()
}

func htmlToMD(s string) string {
	s = dropBlockRe.ReplaceAllString(s, "")
	s = imgTagRe.ReplaceAllStringFunc(s, func(m string) string {
		a := attrs(imgTagRe.FindStringSubmatch(m)[1])
		if a["src"] == "" {
			return ""
		}
		return "![" + mdText(a["alt"]) + "](" + mdURL(a["src"]) + ")"
	})
	s = anchorRe.ReplaceAllStringFunc(s, func(m string) string {
		sm := anchorRe.FindStringSubmatch(m)
		a := attrs(sm[1])
		inner := strings.ReplaceAll(sm[2], "\n", " ")
		if a["href"] == "" {
			return inner
		}
		return "[" + inner + "](" + mdURL(a["href"]) + ")"
	})
	s = headingRe.ReplaceAllStringFunc(s, func(m string) string {
		sm := headingRe.FindStringSubmatch(m)
		inner := strings.TrimSpace(strings.ReplaceAll(sm[2], "\n", " "))
		return "\n\n" + strings.Repeat("#", int(sm[1][0]-'0')) + " " + inner + "\n\n"
	})
	s = tagRe.ReplaceAllStringFunc(s, func(m string) string {
		closing := strings.HasPrefix(m, "</")
		name := strings.ToLower(tagRe.FindStringSubmatch(m)[1])
		switch name {
		case "br":
			return "  \n" // a hard line break
		case "b", "strong":
			return "**"
		case "i", "em":
			return "*"
		case "s", "del", "strike":
			return "~~"
		case "code", "tt", "kbd", "samp":
			return "`"
		case "hr":
			return "\n\n---\n\n"
		case "li":
			if closing {
				return "\n"
			}
			return "\n- "
		case "td", "th":
			return " "
		case "p", "div", "center", "ul", "ol", "table", "tr", "details", "summary", "blockquote", "pre", "dl", "dt", "dd", "figure", "figcaption", "thead", "tbody", "tfoot":
			return "\n\n"
		}
		return ""
	})
	// entities become text; the result is shown as text, never parsed as HTML
	return html.UnescapeString(s)
}

// ---- blocks ----

var (
	atxRe    = regexp.MustCompile(`^\s{0,3}(#{1,6})\s+(.*?)\s*#*\s*$`)
	hrRe     = regexp.MustCompile(`^\s{0,3}([-*_])(\s*[-*_]){2,}\s*$`)
	listRe   = regexp.MustCompile(`^(\s*)([-*+]|\d{1,9}[.)])\s+(.*)$`)
	quoteRe  = regexp.MustCompile(`^\s{0,3}>\s?(.*)$`)
	tableSep = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$`)
	setext1  = regexp.MustCompile(`^\s{0,3}=+\s*$`)
	setext2  = regexp.MustCompile(`^\s{0,3}-+\s*$`)
)

func parseBlocks(lines []string, depth int) []Block {
	var out []Block
	var para []string
	flush := func() {
		if len(para) > 0 {
			if in := parseInline(strings.Join(para, "\n")); len(in) > 0 {
				out = append(out, Block{T: "p", In: in})
			}
			para = nil
		}
	}
	for i := 0; i < len(lines) && len(out) < maxBlocks; i++ {
		line := lines[i]
		trim := strings.TrimSpace(line)
		switch {
		case trim == "":
			flush()
		case strings.HasPrefix(trim, "```") || strings.HasPrefix(trim, "~~~"):
			flush()
			fence := trim[:3]
			var code []string
			for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), fence); i++ {
				code = append(code, lines[i])
			}
			out = append(out, Block{T: "code", Text: strings.Join(code, "\n")})
		case len(para) > 0 && setext1.MatchString(line):
			out = append(out, Block{T: "h", Level: 1, In: parseInline(strings.Join(para, " "))})
			para = nil
		case len(para) > 0 && setext2.MatchString(line):
			out = append(out, Block{T: "h", Level: 2, In: parseInline(strings.Join(para, " "))})
			para = nil
		case atxRe.MatchString(line):
			flush()
			m := atxRe.FindStringSubmatch(line)
			out = append(out, Block{T: "h", Level: len(m[1]), In: parseInline(m[2])})
		case hrRe.MatchString(line):
			flush()
			out = append(out, Block{T: "hr"})
		case quoteRe.MatchString(line) && depth < 4:
			flush()
			var q []string
			for ; i < len(lines) && quoteRe.MatchString(lines[i]); i++ {
				q = append(q, quoteRe.FindStringSubmatch(lines[i])[1])
			}
			i--
			out = append(out, Block{T: "quote", Blocks: parseBlocks(q, depth+1)})
		case strings.Contains(line, "|") && i+1 < len(lines) && tableSep.MatchString(lines[i+1]) && strings.Contains(lines[i+1], "-"):
			flush()
			t := Block{T: "table", Rows: [][][]Inline{cells(line)}}
			for i += 2; i < len(lines) && strings.Contains(lines[i], "|") && strings.TrimSpace(lines[i]) != ""; i++ {
				if len(t.Rows) < 500 {
					t.Rows = append(t.Rows, cells(lines[i]))
				}
			}
			i--
			out = append(out, t)
		case listRe.MatchString(line):
			flush()
			first := listRe.FindStringSubmatch(line)
			b := Block{T: "ul"}
			if unicode.IsDigit(rune(first[2][0])) {
				b.T = "ol"
			}
			var cur *Item
			var text []string
			end := func() {
				if cur != nil {
					cur.In = parseInline(strings.Join(text, "\n"))
					b.Items = append(b.Items, *cur)
				}
			}
			for ; i < len(lines); i++ {
				l := lines[i]
				if m := listRe.FindStringSubmatch(l); m != nil && !hrRe.MatchString(l) {
					end()
					cur = &Item{Level: min(indentOf(m[1])/2, 4)}
					text = []string{m[3]}
					continue
				}
				if strings.TrimSpace(l) == "" || (indentOf(l) == 0 && (atxRe.MatchString(l) || quoteRe.MatchString(l) || hrRe.MatchString(l))) {
					break
				}
				text = append(text, strings.TrimSpace(l))
			}
			end()
			i--
			out = append(out, b)
		default:
			para = append(para, strings.TrimLeft(line, " \t"))
		}
	}
	flush()
	return out
}

func indentOf(s string) int {
	n := 0
	for _, r := range s {
		switch r {
		case ' ':
			n++
		case '\t':
			n += 4
		default:
			return n
		}
	}
	return n
}

func cells(line string) [][]Inline {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	var out [][]Inline
	for _, c := range strings.Split(line, "|") {
		in := parseInline(strings.TrimSpace(c))
		if in == nil {
			in = []Inline{}
		}
		out = append(out, in)
		if len(out) == 20 {
			break
		}
	}
	return out
}

// ---- inline ----

var bareURLRe = regexp.MustCompile(`^https?://[^\s<>()\[\]]+[^\s<>()\[\].,;:!?'"]`)

type style struct{ b, i, s bool }

// parseInline handles **bold**, *italic*, ~~strike~~, `code`, [links](url),
// ![images](url), <autolinks>, bare URLs, backslash escapes and line breaks.
func parseInline(s string) []Inline {
	return inlineDepth(s, 0)
}

func inlineDepth(s string, depth int) []Inline {
	var out []Inline
	var st style
	var buf strings.Builder
	emit := func() {
		if buf.Len() > 0 {
			t := buf.String()
			if n := len(out); n > 0 && out[n-1].T == "text" && out[n-1].B == st.b && out[n-1].I == st.i && out[n-1].S == st.s {
				out[n-1].Text += t
			} else {
				out = append(out, Inline{T: "text", Text: t, B: st.b, I: st.i, S: st.s})
			}
			buf.Reset()
		}
	}
	for i := 0; i < len(s); {
		rest := s[i:]
		c := s[i]
		switch {
		case c == '\\' && i+1 < len(s) && strings.ContainsRune("\\`*_[]()#+-.!~<>|{}", rune(s[i+1])):
			buf.WriteByte(s[i+1])
			i += 2
			continue
		case c == '\n':
			// two trailing spaces make a hard break (also what <br> became);
			// otherwise Markdown joins the lines
			t := buf.String()
			if strings.HasSuffix(t, "  ") {
				buf.Reset()
				buf.WriteString(strings.TrimRight(t, " "))
				emit()
				out = append(out, Inline{T: "br"})
			} else {
				buf.Reset()
				buf.WriteString(strings.TrimRight(t, " ") + " ")
			}
			i++
			continue
		case c == '`':
			n := 1
			for n < len(rest) && rest[n] == '`' {
				n++
			}
			fence := rest[:n]
			if end := strings.Index(rest[n:], fence); end >= 0 {
				emit()
				out = append(out, Inline{T: "code", Text: strings.TrimSpace(rest[n : n+end])})
				i += n + end + n
				continue
			}
		case c == '!' && strings.HasPrefix(rest, "!["):
			if alt, u, n, ok := linkAt(rest[1:]); ok {
				emit()
				out = append(out, image(alt, u, ""))
				i += 1 + n
				continue
			}
		case c == '[' && depth < 3:
			if text, u, n, ok := linkAt(rest); ok {
				emit()
				inner := inlineDepth(text, depth+1)
				href := safeHref(u)
				switch {
				case href == "":
					for _, x := range inner {
						if x.T == "text" {
							x.B, x.I, x.S = x.B || st.b, x.I || st.i, x.S || st.s
						}
						out = append(out, x)
					}
				case len(inner) == 1 && inner[0].T == "img":
					// a linked image (badges): the image links to href
					img := inner[0]
					img.Href = href
					if img.Src == "" {
						img.Text = cmpOr(img.Text, "link")
					}
					out = append(out, img)
				default:
					out = append(out, Inline{T: "link", Href: href, In: inner, B: st.b, I: st.i})
				}
				i += n
				continue
			}
		case c == '<':
			if end := strings.IndexByte(rest, '>'); end > 0 {
				if href := safeHref(rest[1:end]); href != "" && !strings.ContainsAny(rest[1:end], " \n") {
					emit()
					out = append(out, Inline{T: "link", Href: href, In: []Inline{{T: "text", Text: rest[1:end]}}})
					i += end + 1
					continue
				}
			}
		case (c == 'h' || c == 'H') && (i == 0 || !isWord(s[i-1])):
			if m := bareURLRe.FindString(rest); m != "" {
				emit()
				out = append(out, Inline{T: "link", Href: safeHref(m), In: []Inline{{T: "text", Text: m}}})
				i += len(m)
				continue
			}
		case c == '~' && strings.HasPrefix(rest, "~~"):
			if st.s || strings.Contains(rest[2:], "~~") {
				emit()
				st.s = !st.s
				i += 2
				continue
			}
		case c == '*' || c == '_':
			n := 1
			if i+1 < len(s) && s[i+1] == c {
				n = 2
			}
			marker := rest[:n]
			// "_" only counts at word boundaries (snake_case stays as is)
			intraword := c == '_' && i > 0 && isWord(s[i-1]) && i+n < len(s) && isWord(s[i+n])
			on := st.i
			if n == 2 {
				on = st.b
			}
			if !intraword && (on || (i+n < len(s) && s[i+n] != ' ' && strings.Contains(rest[n:], marker))) {
				emit()
				if n == 2 {
					st.b = !st.b
				} else {
					st.i = !st.i
				}
				i += n
				continue
			}
		}
		buf.WriteByte(c)
		i++
	}
	emit()
	return out
}

func isWord(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// linkAt parses "[text](url ...)" at the start of s.
func linkAt(s string) (text, u string, n int, ok bool) {
	if !strings.HasPrefix(s, "[") {
		return
	}
	depth := 0
	end := -1
	for j := 0; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				end = j
			}
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 || end+1 >= len(s) || s[end+1] != '(' {
		return
	}
	depth = 0
	close := -1
	for j := end + 1; j < len(s); j++ {
		if s[j] == '(' {
			depth++
		} else if s[j] == ')' {
			depth--
			if depth == 0 {
				close = j
				break
			}
		} else if s[j] == '\n' {
			return
		}
	}
	if close < 0 {
		return
	}
	target := strings.TrimSpace(s[end+2 : close])
	if f := strings.Fields(target); len(f) > 0 {
		target = strings.Trim(f[0], "<>")
	}
	return s[1:end], target, close + 1, true
}

func image(alt, src, href string) Inline {
	img := Inline{T: "img", Text: strings.TrimSpace(alt), Src: ImageURL(src), Href: href}
	if img.Src == "" {
		// not proxied: link to it instead of loading it
		img.Href = cmpOr(href, safeHref(src))
	}
	return img
}

// safeHref returns u when it is an absolute http, https or mailto URL.
func safeHref(u string) string {
	u = strings.TrimSpace(u)
	p, err := url.Parse(u)
	if err != nil || len(u) > 2000 {
		return ""
	}
	switch strings.ToLower(p.Scheme) {
	case "http", "https":
		if p.Host == "" {
			return ""
		}
		return p.String()
	case "mailto":
		return p.String()
	}
	return ""
}
