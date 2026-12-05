package configedit

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// ---- HOCON ----
//
// A small, line-preserving reader for the HOCON files BlueMap writes
// (core.conf, webserver.conf, maps/*.conf, ...). It understands what those
// files use and nothing more:
//
//   - key: value, key = value and key { ... } (an object block); keys are
//     unquoted (dotted keys are paths) or quoted ("Cache-Control")
//   - # and // comments, commas or newlines between fields
//   - scalars: "quoted strings", true, false, null, integers, floats and
//     simple unquoted strings (storage-type: file)
//   - arrays ([ ... ]) and inline objects ({ x: 0, z: 0 } on one line) are read
//     past but not offered as fields
//
// Everything else (substitutions ${...}, include, """multi-line strings""",
// +=, value concatenation like `a b` or `"a" b`) is an error, so the UI falls
// back to the plain editor instead of guessing.

// hoconEntry is one scalar with the byte range of its value token.
type hoconEntry struct {
	Scalar
	start, end int
	quoted     bool
	float      bool
}

type hoconParser struct {
	s       string
	i       int
	out     []hoconEntry
	seen    map[string]string // path -> scalar, object or array
	pending []string          // comment lines above the next key
}

// hoconForbidden are the characters that end an unquoted token.
const hoconForbidden = "$\"{}[]:=,+#`^?!@*&\\"

func parseHOCON(b []byte) ([]hoconEntry, error) {
	if !utf8.Valid(b) {
		return nil, errors.New("the file is not UTF-8 text")
	}
	p := &hoconParser{s: string(b), seen: map[string]string{}}
	p.s = strings.TrimPrefix(p.s, "\ufeff")
	off := len(b) - len(p.s)
	p.skipBlank()
	var err error
	if p.peek() == '{' {
		// the whole file in braces
		p.i++
		err = p.object("", true, true, '}')
		if err == nil {
			p.skipBlank()
			if p.i < len(p.s) {
				err = p.errorf("unexpected text after the closing }")
			}
		}
	} else {
		err = p.object("", true, true, 0)
	}
	if err != nil {
		return nil, err
	}
	for k := range p.out {
		p.out[k].start += off
		p.out[k].end += off
	}
	return p.out, nil
}

// HOCONScalars lists the editable scalar values of a HOCON document in file order.
func HOCONScalars(b []byte) ([]Scalar, error) {
	entries, err := parseHOCON(b)
	if err != nil {
		return nil, err
	}
	out := make([]Scalar, len(entries))
	for k, e := range entries {
		out[k] = e.Scalar
	}
	return out, nil
}

func (p *hoconParser) peek() byte {
	if p.i < len(p.s) {
		return p.s[p.i]
	}
	return 0
}

func (p *hoconParser) errorf(format string, a ...any) error {
	line := strings.Count(p.s[:min(p.i, len(p.s))], "\n") + 1
	return fmt.Errorf("line %d: %s", line, fmt.Sprintf(format, a...))
}

func (p *hoconParser) atComment() bool {
	return p.peek() == '#' || strings.HasPrefix(p.s[p.i:], "//")
}

// skipSpace skips spaces and tabs on the current line.
func (p *hoconParser) skipSpace() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t' || p.s[p.i] == '\r') {
		p.i++
	}
}

// comment reads a comment up to the end of the line (not the newline).
func (p *hoconParser) comment() string {
	j := strings.IndexByte(p.s[p.i:], '\n')
	if j < 0 {
		j = len(p.s) - p.i
	}
	c := p.s[p.i : p.i+j]
	p.i += j
	return strings.TrimRight(c, "\r")
}

// skipBlank skips whitespace, newlines, commas and comments between fields.
// Comments are kept for the next key; a blank line drops them.
func (p *hoconParser) skipBlank() {
	for p.i < len(p.s) {
		switch c := p.s[p.i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == ',':
			p.i++
		case c == '\n':
			p.i++
			j := p.i
			for j < len(p.s) && (p.s[j] == ' ' || p.s[j] == '\t' || p.s[j] == '\r') {
				j++
			}
			if j < len(p.s) && p.s[j] == '\n' {
				p.pending = nil
			}
		case p.atComment():
			p.pending = append(p.pending, strings.TrimPrefix(p.comment(), "//"))
		default:
			return
		}
	}
}

// endOfValue checks what may follow a value: a comment, a newline, a comma,
// the closing bracket of the enclosing object or array, or the end.
func (p *hoconParser) endOfValue(closing byte) error {
	p.skipSpace()
	if p.atComment() {
		p.comment()
		return nil
	}
	switch c := p.peek(); {
	case c == 0 || c == '\n' || c == ',':
		return nil
	case closing != 0 && c == closing:
		return nil
	}
	return p.errorf("unsupported value (concatenation or unexpected %q)", p.peek())
}

func (p *hoconParser) mark(path, kind string) error {
	if path == "" {
		return nil
	}
	prev, ok := p.seen[path]
	if ok && (prev != "object" || kind != "object") {
		return p.errorf("%s is set more than once", path)
	}
	p.seen[path] = kind
	return nil
}

// object parses fields until closing ('}' or 0 for the end of the file).
// track: record paths (off inside arrays, where keys repeat per element);
// listed: offer scalars as fields (off inside inline objects and arrays).
func (p *hoconParser) object(prefix string, track, listed bool, closing byte) error {
	for {
		p.skipBlank()
		c := p.peek()
		if c == 0 {
			if closing != 0 {
				return p.errorf("missing closing }")
			}
			return nil
		}
		if c == '}' {
			if closing != '}' {
				return p.errorf("unexpected }")
			}
			p.i++
			p.pending = nil // comments at the end of a block belong to no key
			return nil
		}
		comment := strings.Join(p.pending, "\n")
		p.pending = nil
		segs, addressable, err := p.key()
		if err != nil {
			return err
		}
		p.skipSpace()
		switch {
		case strings.HasPrefix(p.s[p.i:], "+="):
			return p.errorf("+= is not supported")
		case p.peek() == ':' || p.peek() == '=':
			p.i++
			p.skipSpace()
		case p.peek() == '{':
		default:
			return p.errorf("expected : or = after %s", strings.Join(segs, "."))
		}
		path := ""
		if track {
			path = strings.Join(segs, ".")
			if prefix != "" {
				path = prefix + "." + path
			}
			// parent segments of a dotted key are objects
			parent := prefix
			for _, s := range segs[:len(segs)-1] {
				if parent != "" {
					parent += "."
				}
				parent += s
				if err := p.mark(parent, "object"); err != nil {
					return err
				}
			}
		}
		if err := p.value(path, track, listed && addressable, comment); err != nil {
			return err
		}
		if err := p.endOfValue(closing); err != nil {
			return err
		}
	}
}

// key reads a key: a quoted string (one segment) or an unquoted path.
// addressable is false when a quoted segment contains a dot.
func (p *hoconParser) key() ([]string, bool, error) {
	if p.peek() == '"' {
		if strings.HasPrefix(p.s[p.i:], `"""`) {
			return nil, false, p.errorf(`"""strings""" are not supported`)
		}
		k, err := p.quoted()
		if err != nil {
			return nil, false, err
		}
		if p.peek() == '.' {
			return nil, false, p.errorf("mixed quoted and dotted keys are not supported")
		}
		return []string{k}, !strings.Contains(k, ".") && k != "", nil
	}
	start := p.i
	for p.i < len(p.s) && !strings.ContainsRune(hoconForbidden+" \t\r\n", rune(p.s[p.i])) && !strings.HasPrefix(p.s[p.i:], "//") {
		p.i++
	}
	k := p.s[start:p.i]
	if k == "" {
		return nil, false, p.errorf("expected a key, found %q", p.peek())
	}
	if k == "include" {
		p.skipSpace()
		if c := p.peek(); c != ':' && c != '=' && c != '{' {
			return nil, false, p.errorf("include is not supported")
		}
	}
	segs := strings.Split(k, ".")
	for _, s := range segs {
		if s == "" {
			return nil, false, p.errorf("bad key %q", k)
		}
	}
	if p.peek() == '"' {
		return nil, false, p.errorf("mixed quoted and dotted keys are not supported")
	}
	return segs, true, nil
}

// quoted reads a JSON-style double-quoted string on one line.
func (p *hoconParser) quoted() (string, error) {
	p.i++ // opening quote
	var b strings.Builder
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == '"':
			p.i++
			return b.String(), nil
		case c == '\n':
			return "", p.errorf("unterminated string")
		case c == '\\':
			if p.i+1 >= len(p.s) {
				return "", p.errorf("unterminated string")
			}
			e := p.s[p.i+1]
			p.i += 2
			switch e {
			case '"', '\\', '/':
				b.WriteByte(e)
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case 'u':
				if p.i+4 > len(p.s) {
					return "", p.errorf("bad \\u escape")
				}
				n, err := strconv.ParseUint(p.s[p.i:p.i+4], 16, 32)
				if err != nil {
					return "", p.errorf("bad \\u escape")
				}
				p.i += 4
				b.WriteRune(rune(n))
			default:
				return "", p.errorf("bad escape \\%c", e)
			}
		default:
			b.WriteByte(c)
			p.i++
		}
	}
	return "", p.errorf("unterminated string")
}

var (
	hoconInt   = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	hoconFloat = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)
)

// value parses the value of path. Scalars are recorded when listed.
func (p *hoconParser) value(path string, track, listed bool, comment string) error {
	switch c := p.peek(); {
	case c == '{':
		p.i++
		// a block opens at the end of its line; anything after { on the same
		// line is an inline object, read but not offered
		j := p.i
		for j < len(p.s) && (p.s[j] == ' ' || p.s[j] == '\t' || p.s[j] == '\r') {
			j++
		}
		block := j >= len(p.s) || p.s[j] == '\n' || p.s[j] == '#' || strings.HasPrefix(p.s[j:], "//")
		if err := p.mark(path, "object"); err != nil {
			return err
		}
		return p.object(path, track, listed && block, '}')
	case c == '[':
		if err := p.mark(path, "array"); err != nil {
			return err
		}
		p.i++
		for {
			p.skipBlank()
			switch p.peek() {
			case 0:
				return p.errorf("missing closing ]")
			case ']':
				p.i++
				p.pending = nil
				return nil
			}
			if err := p.value("", false, false, ""); err != nil {
				return err
			}
			if err := p.endOfValue(']'); err != nil {
				return err
			}
		}
	case c == '"':
		if strings.HasPrefix(p.s[p.i:], `"""`) {
			return p.errorf(`"""strings""" are not supported`)
		}
		start := p.i
		v, err := p.quoted()
		if err != nil {
			return err
		}
		return p.record(path, listed, hoconEntry{Scalar: Scalar{Key: path, Value: v, Comment: cleanComment(comment)}, start: start, end: p.i, quoted: true})
	case c == '$':
		return p.errorf("substitutions (${...}) are not supported")
	case c == 0 || c == '\n' || p.atComment():
		return p.errorf("missing value")
	}
	start := p.i
	for p.i < len(p.s) && !strings.ContainsRune(hoconForbidden+" \t\r\n", rune(p.s[p.i])) && !strings.HasPrefix(p.s[p.i:], "//") {
		p.i++
	}
	tok := p.s[start:p.i]
	if tok == "" {
		return p.errorf("unsupported value starting with %q", p.peek())
	}
	e := hoconEntry{Scalar: Scalar{Key: path, Comment: cleanComment(comment)}, start: start, end: p.i}
	switch {
	case tok == "true" || tok == "false":
		e.Value = tok == "true"
	case tok == "null":
		// nothing to edit, like an empty YAML value
		return p.mark(path, "scalar")
	case hoconInt.MatchString(tok):
		n, err := strconv.ParseInt(tok, 10, 64)
		if err != nil {
			return p.errorf("number out of range: %s", tok)
		}
		e.Value = n
	case hoconFloat.MatchString(tok):
		f, err := strconv.ParseFloat(tok, 64)
		if err != nil {
			return p.errorf("bad number: %s", tok)
		}
		e.Value, e.float = f, true
	default:
		e.Value = tok
	}
	return p.record(path, listed, e)
}

func (p *hoconParser) record(path string, listed bool, e hoconEntry) error {
	if err := p.mark(path, "scalar"); err != nil {
		return err
	}
	if listed && path != "" {
		p.out = append(p.out, e)
	}
	return nil
}

// SetHOCON changes existing scalar values. Only the bytes of each edited value
// token are replaced, so comments, layout and every other value stay as they
// are. The result is parsed again and refused if anything besides the edited
// keys changed.
func SetHOCON(b []byte, set map[string]any) ([]byte, error) {
	entries, err := parseHOCON(b)
	if err != nil {
		return nil, err
	}
	byKey := map[string]hoconEntry{}
	before := make([]Scalar, len(entries))
	for k, e := range entries {
		byKey[e.Key] = e
		before[k] = e.Scalar
	}
	type edit struct {
		start, end int
		text       string
	}
	var edits []edit
	for _, key := range sortedKeys(set) {
		e, ok := byKey[key]
		if !ok {
			return nil, fmt.Errorf("%s is not in this file", key)
		}
		lit, err := hoconLiteral(set[key], e)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		edits = append(edits, edit{e.start, e.end, lit})
	}
	sort.Slice(edits, func(a, c int) bool { return edits[a].start > edits[c].start })
	out := string(b)
	for _, e := range edits {
		out = out[:e.start] + e.text + out[e.end:]
	}
	after, err := HOCONScalars([]byte(out))
	if err != nil {
		return nil, fmt.Errorf("the edit would break the file: %w", err)
	}
	if err := checkOnlyChanged(before, after, set); err != nil {
		return nil, err
	}
	return []byte(out), nil
}

var hoconPlain = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_./-]*$`)

// hoconLiteral renders v for the place of e, keeping e's quoting where possible.
func hoconLiteral(v any, e hoconEntry) (string, error) {
	switch x := v.(type) {
	case bool:
		return strconv.FormatBool(x), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return "", errors.New("must be a finite number")
		}
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			if e.float {
				return strconv.FormatFloat(x, 'f', 1, 64), nil // keep 1.0 a float
			}
			return strconv.FormatInt(int64(x), 10), nil
		}
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case string:
		if !e.quoted && hoconPlain.MatchString(x) && !strings.Contains(x, "//") {
			switch strings.ToLower(x) {
			case "true", "false", "null", "yes", "no", "on", "off", "include":
			default:
				return x, nil
			}
		}
		return hoconQuote(x), nil
	}
	return "", fmt.Errorf("unsupported value type %T", v)
}

// hoconQuote writes a JSON-style double-quoted string on one line.
func hoconQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f || r == 0x2028 || r == 0x2029:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
