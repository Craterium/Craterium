package configedit

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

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
				if v.Tag == "!!null" {
					// "key:" with nothing after it is almost always an empty list or
					// map ("nick-blacklist:"); a text box would turn it into a string
					continue
				}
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

// commentedCode matches comment lines that are disabled config, not prose:
// "#- Notch" (a list item) or "#some-key: value". yaml.v3 attaches those to
// the next key, where they would read as its help text.
var commentedCode = regexp.MustCompile(`^(-(\s|'|"|$)|[a-z0-9]+([_-][a-z0-9]+)+:(\s|$)|[a-z0-9_-]+:\s*['"{\[])`)

func cleanComment(c string) string {
	var out []string
	for _, l := range strings.Split(c, "\n") {
		l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "#"))
		if l != "" && !commentedCode.MatchString(l) && strings.Trim(l, "#=-+|* ") != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// SetYAML changes existing scalar values. Only the bytes of each edited value are
// replaced; everything else (comments, blank lines, indentation, quoting of other
// values, block text) stays byte-for-byte. yaml.v3 is used only to find where a
// value sits. Re-encoding the whole node tree instead drops blank lines, re-wraps
// folded text and re-indents comments, which is noisy on hand-written plugin configs.
//
// The result is parsed again and compared with the original: if anything other
// than the edited keys changed, the edit is refused. Unknown keys are an error:
// forms only edit keys that exist in the file.
func SetYAML(b []byte, set map[string]any) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, errors.New("empty YAML document")
	}
	before, err := YAMLScalars(b)
	if err != nil {
		return nil, err
	}
	lines := splitLines(b)

	type edit struct {
		line, start, end int // byte offsets within lines[line]
		text             string
	}
	var edits []edit
	for _, key := range sortedKeys(set) {
		n, flow := findYAML(doc.Content[0], strings.Split(key, "."))
		if n == nil || n.Kind != yaml.ScalarNode {
			return nil, fmt.Errorf("%s is not in this file", key)
		}
		if n.Anchor != "" || n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return nil, fmt.Errorf("%s uses YAML features the form cannot edit safely; use the editor", key)
		}
		li := n.Line - 1
		if li < 0 || li >= len(lines) {
			return nil, fmt.Errorf("%s: value position not found", key)
		}
		start := runeOffset(lines[li], n.Column-1)
		end, ok := scalarEnd(lines[li], start, n.Style, flow)
		if !ok || !sameScalar(lines[li][start:end], n.Value) {
			// multi-line values, tags or anything unusual: do not guess
			return nil, fmt.Errorf("%s spans several lines or uses YAML features the form cannot edit safely; use the editor", key)
		}
		lit, err := yamlLiteral(set[key], n)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		edits = append(edits, edit{li, start, end, lit})
	}
	// apply right to left so earlier offsets on the same line stay valid
	sort.Slice(edits, func(a, c int) bool {
		if edits[a].line != edits[c].line {
			return edits[a].line > edits[c].line
		}
		return edits[a].start > edits[c].start
	})
	for _, e := range edits {
		l := lines[e.line]
		lines[e.line] = l[:e.start] + e.text + l[e.end:]
	}
	out := []byte(strings.Join(lines, ""))

	after, err := YAMLScalars(out)
	if err != nil {
		return nil, fmt.Errorf("the edit would break the file: %w", err)
	}
	if err := checkOnlyChanged(before, after, set); err != nil {
		return nil, err
	}
	return out, nil
}

// findYAML returns the node at path and whether any enclosing collection is in
// flow style ({a: 1}), where plain scalars also end at , ] and }.
func findYAML(n *yaml.Node, path []string) (*yaml.Node, bool) {
	flow := false
	for _, p := range path {
		if n.Kind != yaml.MappingNode {
			return nil, false
		}
		if n.Style&yaml.FlowStyle != 0 {
			flow = true
		}
		var next *yaml.Node
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == p {
				next = n.Content[i+1]
				break
			}
		}
		if next == nil {
			return nil, false
		}
		n = next
	}
	return n, flow
}

// splitLines splits after each "\n", keeping line endings (so "\r\n" survives).
func splitLines(b []byte) []string {
	return strings.SplitAfter(string(b), "\n")
}

// runeOffset converts a 0-based character column (as yaml.v3 reports it) to a byte offset.
func runeOffset(line string, col int) int {
	i := 0
	for n := 0; n < col && i < len(line); n++ {
		_, size := utf8.DecodeRuneInString(line[i:])
		i += size
	}
	return i
}

// scalarEnd finds where a single-line scalar token that starts at start ends.
func scalarEnd(line string, start int, style yaml.Style, flow bool) (int, bool) {
	if start >= len(line) {
		return 0, false
	}
	switch {
	case style&yaml.DoubleQuotedStyle != 0:
		if line[start] != '"' {
			return 0, false
		}
		for i := start + 1; i < len(line); i++ {
			switch line[i] {
			case '\\':
				i++
			case '"':
				return i + 1, true
			}
		}
		return 0, false
	case style&yaml.SingleQuotedStyle != 0:
		if line[start] != '\'' {
			return 0, false
		}
		for i := start + 1; i < len(line); i++ {
			if line[i] == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++
					continue
				}
				return i + 1, true
			}
		}
		return 0, false
	default:
		end := len(line)
		for i := start; i < len(line); i++ {
			c := line[i]
			if c == '\n' || c == '\r' {
				end = i
				break
			}
			if c == '#' && i > start && (line[i-1] == ' ' || line[i-1] == '\t') {
				end = i
				break
			}
			if flow && (c == ',' || c == ']' || c == '}') {
				end = i
				break
			}
		}
		for end > start && (line[end-1] == ' ' || line[end-1] == '\t') {
			end--
		}
		return end, end > start
	}
}

// sameScalar reports whether token, parsed on its own, is the scalar value want.
func sameScalar(token, want string) bool {
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(token), &n); err != nil || len(n.Content) != 1 {
		return false
	}
	c := n.Content[0]
	return c.Kind == yaml.ScalarNode && c.Value == want && c.Anchor == "" && c.Tag != "" && !strings.HasPrefix(token, "!")
}

// yamlLiteral renders v for the place of node n, keeping n's quote style where possible.
func yamlLiteral(v any, n *yaml.Node) (string, error) {
	switch x := v.(type) {
	case bool:
		return strconv.FormatBool(x), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return "", errors.New("must be a finite number")
		}
		if x == math.Trunc(x) && math.Abs(x) < 1<<53 {
			if n.Tag == "!!float" {
				return strconv.FormatFloat(x, 'f', 1, 64), nil // keep 7.0 a float
			}
			return strconv.FormatInt(int64(x), 10), nil
		}
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case string:
		switch {
		case hasControl(x) || n.Style&yaml.DoubleQuotedStyle != 0:
			return yamlDoubleQuote(x), nil
		case n.Style&yaml.SingleQuotedStyle != 0 || needsQuote(x):
			return "'" + strings.ReplaceAll(x, "'", "''") + "'", nil
		default:
			return x, nil
		}
	}
	return "", fmt.Errorf("unsupported value type %T", v)
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029 || r == 0xfeff {
			return true
		}
	}
	return false
}

// yamlDoubleQuote writes a YAML double-quoted scalar on one line.
func yamlDoubleQuote(s string) string {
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
		case r < 0x20 || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029 || r == 0xfeff:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// checkOnlyChanged makes sure an edit changed exactly the requested keys, to the
// requested values, and nothing else (same keys, same order, same other values).
func checkOnlyChanged(before, after []Scalar, set map[string]any) error {
	if len(before) != len(after) {
		return errors.New("the edit would change the structure of the file; use the editor")
	}
	for i := range before {
		b, a := before[i], after[i]
		if b.Key != a.Key {
			return errors.New("the edit would change the structure of the file; use the editor")
		}
		want, edited := set[b.Key]
		if !edited {
			want = b.Value
		}
		if !sameValue(a.Value, want) {
			return fmt.Errorf("%s did not keep its value after the edit; use the editor", b.Key)
		}
	}
	return nil
}

func sameValue(got, want any) bool {
	num := func(v any) (float64, bool) {
		switch x := v.(type) {
		case int64:
			return float64(x), true
		case float64:
			return x, true
		}
		return 0, false
	}
	if g, ok := num(got); ok {
		w, ok := num(want)
		return ok && g == w
	}
	return got == want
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
	tomlTable      = regexp.MustCompile(`^\s*\[([^\[\]]+)\]\s*(#.*)?$`)
	tomlArrayTable = regexp.MustCompile(`^\s*\[\[([^\[\]]+)\]\]\s*(#.*)?$`)
	tomlKV         = regexp.MustCompile(`^(\s*)("[^"]+"|[A-Za-z0-9_-]+)(\s*=\s*)(.*)$`)
)

// SetTOML rewrites only the value of existing keys (table.key), keeping comments.
// It handles the flat layout of files like velocity.toml. Keys inside arrays of
// tables ([[x]]) cannot be addressed and are left alone. The result is parsed
// again and refused if anything besides the edited keys changed.
func SetTOML(b []byte, set map[string]any) ([]byte, error) {
	before, err := TOMLScalars(b)
	if err != nil {
		return nil, err
	}
	crlf := bytes.Contains(b, []byte("\r\n"))
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	table := ""
	inArray := false
	done := map[string]bool{}
	for n, l := range lines {
		if tomlArrayTable.MatchString(l) {
			inArray = true
			continue
		}
		if m := tomlTable.FindStringSubmatch(l); m != nil {
			table, inArray = strings.TrimSpace(m[1]), false
			continue
		}
		if inArray {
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
		if done[key] {
			return nil, fmt.Errorf("%s appears more than once; use the editor", key)
		}
		_, comment := splitTOMLComment(m[4])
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
	// make sure the result still parses and only the edited keys changed
	after, err := TOMLScalars([]byte(out))
	if err != nil {
		return nil, fmt.Errorf("result is not valid TOML: %w", err)
	}
	if err := checkOnlyChanged(before, after, set); err != nil {
		return nil, err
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
