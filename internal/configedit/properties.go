// Package configedit reads and edits server config files (properties, YAML, TOML)
// while keeping comments, order and untouched lines exactly as they were.
package configedit

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// PropEntry is one key in a .properties file, with the comment block above it.
type PropEntry struct {
	Key     string
	Value   string
	Comment string
}

// ParseProperties reads Java .properties (as written by Minecraft): key=value or key:value,
// # and ! comments, \uXXXX escapes. Multi-line continuations are joined.
func ParseProperties(b []byte) []PropEntry {
	var out []PropEntry
	var comment []string
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	for n := 0; n < len(lines); n++ {
		l := strings.TrimLeft(lines[n], " \t\f")
		if l == "" {
			comment = nil
			continue
		}
		if l[0] == '#' || l[0] == '!' {
			comment = append(comment, strings.TrimSpace(l[1:]))
			continue
		}
		for strings.HasSuffix(l, "\\") && !strings.HasSuffix(l, "\\\\") && n+1 < len(lines) {
			n++
			l = l[:len(l)-1] + strings.TrimLeft(lines[n], " \t\f")
		}
		k, v := splitProp(l)
		out = append(out, PropEntry{Key: unescapeProp(k), Value: unescapeProp(v), Comment: strings.Join(comment, "\n")})
		comment = nil
	}
	return out
}

func splitProp(l string) (string, string) {
	for i := 0; i < len(l); i++ {
		switch l[i] {
		case '\\':
			i++
		case '=', ':', ' ', '\t':
			k := l[:i]
			rest := strings.TrimLeft(l[i:], " \t")
			if rest != "" && (rest[0] == '=' || rest[0] == ':') {
				rest = strings.TrimLeft(rest[1:], " \t")
			}
			return k, rest
		}
	}
	return l, ""
}

func unescapeProp(s string) string {
	if !strings.Contains(s, "\\") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'f':
			b.WriteByte('\f')
		case 'u':
			if i+4 < len(s) {
				if r, err := strconv.ParseUint(s[i+1:i+5], 16, 32); err == nil {
					b.WriteRune(rune(r))
					i += 4
					continue
				}
			}
			b.WriteByte('u')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// EscapePropValue writes a value the way Java's Properties.store does: backslashes,
// leading spaces and non-ASCII (as \uXXXX, e.g. § in a MOTD) are escaped.
func EscapePropValue(s string) string {
	var b strings.Builder
	for i, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == ' ' && i == 0:
			b.WriteString(`\ `)
		case r > 0x7e || r < 0x20:
			if r > 0xffff {
				// surrogate pair
				r1, r2 := utf16Pair(r)
				fmt.Fprintf(&b, `\u%04X\u%04X`, r1, r2)
			} else {
				fmt.Fprintf(&b, `\u%04X`, r)
			}
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func utf16Pair(r rune) (rune, rune) {
	r -= 0x10000
	return 0xd800 + (r>>10)&0x3ff, 0xdc00 + r&0x3ff
}

// SetProperties changes or adds keys and leaves every other line untouched.
func SetProperties(b []byte, set map[string]string) []byte {
	crlf := strings.Contains(string(b), "\r\n")
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	done := map[string]bool{}
	for n, raw := range lines {
		l := strings.TrimLeft(raw, " \t\f")
		if l == "" || l[0] == '#' || l[0] == '!' {
			continue
		}
		k, _ := splitProp(l)
		k = unescapeProp(k)
		if v, ok := set[k]; ok && !done[k] {
			lines[n] = k + "=" + EscapePropValue(v)
			done[k] = true
		}
	}
	// drop the trailing empty element from a final newline before appending
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for _, k := range sortedKeys(set) {
		if !done[k] {
			lines = append(lines, k+"="+EscapePropValue(set[k]))
		}
	}
	out := strings.Join(lines, "\n") + "\n"
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	if !utf8.ValidString(out) {
		return b
	}
	return []byte(out)
}
