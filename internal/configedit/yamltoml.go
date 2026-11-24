package configedit

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"
)

// Scalar is one editable leaf value with its dotted path.
type Scalar struct {
	Key     string
	Value   any // bool, int64, float64 or string
	Comment string
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---- YAML ----

// YAMLScalars lists all scalar leaves of a YAML document in file order.
// Keys containing dots are skipped (they cannot be addressed by a dotted path).
func YAMLScalars(b []byte) ([]Scalar, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	var out []Scalar
	if len(doc.Content) == 0 {
		return out, nil
	}
	var walk func(n *yaml.Node, prefix string)
	walk = func(n *yaml.Node, prefix string) {
		if n.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if strings.Contains(k.Value, ".") {
				continue
			}
			key := k.Value
			if prefix != "" {
				key = prefix + "." + k.Value
			}
			switch v.Kind {
			case yaml.MappingNode:
				walk(v, key)
			case yaml.ScalarNode:
				out = append(out, Scalar{Key: key, Value: yamlValue(v), Comment: cleanComment(k.HeadComment + "\n" + v.LineComment)})
			}
		}
	}
	walk(doc.Content[0], "")
	return out, nil
}

func yamlValue(v *yaml.Node) any {
	switch v.Tag {
	case "!!bool":
		b, _ := strconv.ParseBool(strings.ToLower(v.Value))
		return b
	case "!!int":
		if n, err := strconv.ParseInt(v.Value, 0, 64); err == nil {
			return n
		}
	case "!!float":
		if f, err := strconv.ParseFloat(v.Value, 64); err == nil {
			return f
		}
	}
	return v.Value
}

func cleanComment(c string) string {
	var out []string
	for _, l := range strings.Split(c, "\n") {
		l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "#"))
		if l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// SetYAML changes existing scalar values; comments and key order are kept.
// Unknown keys are an error: forms only edit keys that exist in the file.
func SetYAML(b []byte, set map[string]any) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, errors.New("empty YAML document")
	}
	for _, key := range sortedKeys(set) {
		n := findYAML(doc.Content[0], strings.Split(key, "."))
		if n == nil || n.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("%s is not in this file", key)
		}
		val := set[key]
		switch x := val.(type) {
		case bool:
			n.Tag, n.Value, n.Style = "!!bool", strconv.FormatBool(x), 0
		case float64:
			if x == float64(int64(x)) && n.Tag != "!!float" {
				n.Tag, n.Value = "!!int", strconv.FormatInt(int64(x), 10)
			} else {
				n.Tag, n.Value = "!!float", strconv.FormatFloat(x, 'f', -1, 64)
			}
			n.Style = 0
		case string:
			n.Tag, n.Value = "!!str", x
			if n.Style == 0 && needsQuote(x) {
				n.Style = yaml.SingleQuotedStyle
			}
		default:
			return nil, fmt.Errorf("%s: unsupported value type %T", key, val)
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), enc.Close()
}

func findYAML(n *yaml.Node, path []string) *yaml.Node {
	for _, p := range path {
		if n.Kind != yaml.MappingNode {
			return nil
		}
		var next *yaml.Node
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == p {
				next = n.Content[i+1]
				break
			}
		}
		if next == nil {
			return nil
		}
		n = next
	}
	return n
}

var plainSafe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9 _./-]*$`)

func needsQuote(s string) bool {
	if s == "" || !plainSafe.MatchString(s) || strings.HasSuffix(s, " ") {
		return true
	}
	switch strings.ToLower(s) {
	case "true", "false", "yes", "no", "on", "off", "null", "~", "y", "n":
		return true
	}
	return false
}

// ---- TOML ----

// TOMLScalars lists scalar leaves with dotted keys (table.key).
func TOMLScalars(b []byte) ([]Scalar, error) {
	var m map[string]any
	md, err := toml.Decode(string(b), &m)
	if err != nil {
		return nil, err
	}
	var out []Scalar
	for _, k := range md.Keys() {
		parts := []string(k)
		v := lookup(m, parts)
		switch x := v.(type) {
		case bool, string, float64:
			out = append(out, Scalar{Key: strings.Join(parts, "."), Value: x})
		case int64:
			out = append(out, Scalar{Key: strings.Join(parts, "."), Value: x})
		}
	}
	return out, nil
}

func lookup(m map[string]any, parts []string) any {
	var cur any = m
	for _, p := range parts {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[p]
	}
	return cur
}

var (
	tomlTable = regexp.MustCompile(`^\s*\[([^\[\]]+)\]\s*(#.*)?$`)
	tomlKV    = regexp.MustCompile(`^(\s*)("[^"]+"|[A-Za-z0-9_-]+)(\s*=\s*)(.*)$`)
)

// SetTOML rewrites only the value of existing keys (table.key), keeping comments.
// It handles the flat layout of files like velocity.toml.
func SetTOML(b []byte, set map[string]any) ([]byte, error) {
	crlf := bytes.Contains(b, []byte("\r\n"))
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	table := ""
	done := map[string]bool{}
	for n, l := range lines {
		if m := tomlTable.FindStringSubmatch(l); m != nil {
			table = strings.TrimSpace(m[1])
			continue
		}
		m := tomlKV.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		key := strings.Trim(m[2], `"`)
		if table != "" {
			key = table + "." + key
		}
		v, ok := set[key]
		if !ok {
			continue
		}
		value, comment := splitTOMLComment(m[4])
		_ = value
		lit, err := tomlLiteral(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		lines[n] = m[1] + m[2] + m[3] + lit + comment
		done[key] = true
	}
	for k := range set {
		if !done[k] {
			return nil, fmt.Errorf("%s is not in this file", k)
		}
	}
	out := strings.Join(lines, "\n")
	if crlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	// make sure the result still parses
	var check map[string]any
	if _, err := toml.Decode(out, &check); err != nil {
		return nil, fmt.Errorf("result is not valid TOML: %w", err)
	}
	return []byte(out), nil
}

// splitTOMLComment separates a trailing "# comment" that is not inside a string.
func splitTOMLComment(s string) (value, comment string) {
	inStr := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inStr != 0 && c == '\\' && inStr == '"':
			i++
		case inStr != 0 && c == inStr:
			inStr = 0
		case inStr == 0 && (c == '"' || c == '\''):
			inStr = c
		case inStr == 0 && c == '#':
			j := i
			for j > 0 && (s[j-1] == ' ' || s[j-1] == '\t') {
				j--
			}
			return s[:j], s[j:]
		}
	}
	return s, ""
}

func tomlLiteral(v any) (string, error) {
	switch x := v.(type) {
	case bool:
		return strconv.FormatBool(x), nil
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10), nil
		}
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case string:
		return tomlQuote(x), nil
	}
	return "", fmt.Errorf("unsupported value type %T", v)
}

// tomlQuote writes a TOML basic string: only \, " and control characters are escaped.
func tomlQuote(s string) string {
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
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
