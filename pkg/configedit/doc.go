package configedit

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
)

//go:embed schemas/*.json
var schemaFS embed.FS

// Option is one choice of an enum. On int and float fields, options name
// special values instead (e.g. 0 = "Never"); any number in range stays valid.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
	// Icon is a hint for the segmented widget: an icon name from web/icons, or
	// "level-0" to "level-3" for a small strength meter.
	Icon string `json:"icon,omitempty"`
}

// Field is one form control. Value is filled from the file. Everything after
// Type is an optional hint; schemas without them still work.
type Field struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Help  string `json:"help,omitempty"`
	Type  string `json:"type"` // bool, int, float, string, enum
	// Widget picks a richer control, see widgets.
	Widget  string   `json:"widget,omitempty"`
	Options []Option `json:"options,omitempty"`
	// Min and Max are enforced on save; Step is a UI hint.
	Min  *float64 `json:"min,omitempty"`
	Max  *float64 `json:"max,omitempty"`
	Step *float64 `json:"step,omitempty"`
	// SliderMax ends a slider's track below Max: the common range is easy to
	// drag, larger values can still be typed (e.g. max-players).
	SliderMax *float64 `json:"slider_max,omitempty"`
	// Unit is shown next to numbers; the duration widget converts from it.
	Unit string `json:"unit,omitempty"`
	// Wide makes the field span both columns of the form.
	Wide    bool `json:"wide,omitempty"`
	Managed bool `json:"managed,omitempty"`
	Value   any  `json:"value"`
}

// widgets maps each widget name to the field types it works with.
var widgets = map[string][]string{
	"motd":      {"string"},       // Minecraft § text with a server list preview
	"secret":    {"string"},       // hidden until revealed
	"seed":      {"string"},       // world seed with a random button
	"slider":    {"int", "float"}, // needs min and max
	"duration":  {"int", "float"}, // needs a time unit; shown as e.g. "1 h 30 min"
	"port":      {"int"},          // 1 to 65535, warns about clashes
	"segmented": {"enum"},         // buttons instead of a select, for a few options
}

// durationUnits are the units the duration widget understands.
var durationUnits = map[string]bool{"ticks": true, "ms": true, "s": true, "min": true}

// previews are visual aids a section can show next to its fields; the
// frontend reads the keys it needs from the form values.
var previews = map[string]bool{
	"server-list": true, // motd, max-players, hide-online-players, server icon
	"chunks":      true, // view-distance, simulation-distance
	"spawn":       true, // spawn-protection, max-world-size
	// resource-pack: upload a zip the panel hosts (sets resource-pack, -sha1, -id)
	"resource-pack": true,
}

type Section struct {
	Title string `json:"title"`
	// Preview names a visual aid shown in this section, see previews.
	Preview string  `json:"preview,omitempty"`
	Fields  []Field `json:"fields"`
}

// Schema is a curated form for one config file (see schemas/).
type Schema struct {
	ID   string `json:"id"`
	File string `json:"file"`
	// Also lists other paths with the same layout, e.g. a plugin's config on
	// Paper and on Velocity (plugins/Geyser-Spigot, plugins/Geyser-Velocity).
	Also        []string  `json:"also,omitempty"`
	Format      string    `json:"format"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Kinds       []string  `json:"kinds"`
	Enhanced    bool      `json:"enhanced"`
	Sections    []Section `json:"sections"`
}

var schemas = func() map[string]*Schema {
	out := map[string]*Schema{}
	entries, _ := schemaFS.ReadDir("schemas")
	for _, e := range entries {
		b, _ := schemaFS.ReadFile("schemas/" + e.Name())
		var s Schema
		if err := json.Unmarshal(b, &s); err != nil {
			panic(fmt.Sprintf("schema %s: %v", e.Name(), err))
		}
		if err := checkSchema(&s); err != nil {
			panic(fmt.Sprintf("schema %s: %v", e.Name(), err))
		}
		for _, p := range s.Paths() {
			if prev, ok := out[p]; ok {
				panic(fmt.Sprintf("schema %s: %s is already covered by %s", e.Name(), p, prev.ID))
			}
			out[p] = &s
		}
	}
	return out
}()

// Paths lists every file the schema covers: File first, then Also.
func (s *Schema) Paths() []string {
	return append([]string{s.File}, s.Also...)
}

// titleFor names the file at p. When the schema covers several files in one
// folder (BlueMap's maps), the file name tells them apart.
func (s *Schema) titleFor(p string) string {
	for _, q := range s.Paths() {
		if q != p && path.Dir(q) == path.Dir(p) {
			return fmt.Sprintf("%s (%s)", s.Title, strings.TrimSuffix(path.Base(p), path.Ext(p)))
		}
	}
	return s.Title
}

// checkSchema catches mistakes in a curated schema when the package loads, so a
// typo in a hint fails every test instead of showing a broken control.
func checkSchema(s *Schema) error {
	files := map[string]bool{}
	for _, p := range s.Paths() {
		if p == "" || path.Clean(p) != p || path.IsAbs(p) || p == "." || p == ".." || strings.HasPrefix(p, "../") {
			return fmt.Errorf("bad path %q", p)
		}
		if f := FormatOf(p); f != s.Format {
			return fmt.Errorf("%s reads as format %q, the schema says %q", p, f, s.Format)
		}
		if files[p] {
			return fmt.Errorf("%s is listed twice", p)
		}
		files[p] = true
	}
	seen := map[string]bool{}
	for _, sec := range s.Sections {
		if sec.Preview != "" && !previews[sec.Preview] {
			return fmt.Errorf("section %q: unknown preview %q", sec.Title, sec.Preview)
		}
		for _, f := range sec.Fields {
			if err := checkField(f); err != nil {
				return fmt.Errorf("%s: %w", f.Key, err)
			}
			if seen[f.Key] {
				return fmt.Errorf("%s: listed twice", f.Key)
			}
			seen[f.Key] = true
		}
	}
	return nil
}

func checkField(f Field) error {
	numeric := f.Type == "int" || f.Type == "float"
	switch f.Type {
	case "bool", "int", "float", "string":
	case "enum":
		if len(f.Options) == 0 {
			return errors.New("enum without options")
		}
	default:
		return fmt.Errorf("unknown type %q", f.Type)
	}
	if f.Widget != "" {
		types, ok := widgets[f.Widget]
		if !ok {
			return fmt.Errorf("unknown widget %q", f.Widget)
		}
		if !slices.Contains(types, f.Type) {
			return fmt.Errorf("widget %q does not fit type %s", f.Widget, f.Type)
		}
	}
	if !numeric && (f.Min != nil || f.Max != nil || f.Step != nil || f.SliderMax != nil) {
		return errors.New("min, max, step and slider_max are for numbers")
	}
	if f.Min != nil && f.Max != nil && *f.Min > *f.Max {
		return errors.New("min is above max")
	}
	if f.Step != nil && *f.Step <= 0 {
		return errors.New("step must be positive")
	}
	switch f.Widget {
	case "slider":
		if f.Min == nil || f.Max == nil {
			return errors.New("a slider needs min and max")
		}
	case "duration":
		if !durationUnits[f.Unit] {
			return fmt.Errorf("duration needs a unit (ticks, ms, s, min), got %q", f.Unit)
		}
	case "port":
		if f.Min == nil || f.Max == nil || *f.Min < 1 || *f.Max > 65535 {
			return errors.New("a port needs min >= 1 and max <= 65535")
		}
	}
	if f.SliderMax != nil && (f.Widget != "slider" || *f.SliderMax <= *f.Min || *f.SliderMax > *f.Max) {
		return errors.New("slider_max must lie between min and max of a slider")
	}
	for _, o := range f.Options {
		switch {
		case numeric:
			n, err := strconv.ParseFloat(o.Value, 64)
			if err != nil {
				return fmt.Errorf("option %q is not a number", o.Value)
			}
			if (f.Min != nil && n < *f.Min) || (f.Max != nil && n > *f.Max) {
				return fmt.Errorf("option %q is out of range", o.Value)
			}
		case f.Type != "enum":
			return errors.New("options are for enums and numbers")
		}
	}
	return nil
}

// SchemaFor returns the curated schema for a root-relative path, if any.
func SchemaFor(p string) *Schema { return schemas[p] }

// CuratedFiles lists the files with schemas, for discovery: server.properties
// first (it is what people look for), then by path.
func CuratedFiles() []string {
	out := sortedKeys(schemas)
	sort.SliceStable(out, func(a, b int) bool { return out[a] == "server.properties" && out[b] != "server.properties" })
	return out
}

// FormatOf derives the format from a file name; "" means not editable as a form.
func FormatOf(p string) string {
	if p == dynmapConfig {
		return "yaml" // Dynmap's YAML config has a .txt name
	}
	switch strings.ToLower(path.Ext(p)) {
	case ".properties":
		return "properties"
	case ".yml", ".yaml":
		return "yaml"
	case ".toml":
		return "toml"
	case ".conf":
		// HOCON only where it is known to be: BlueMap (plugin and mod)
		if lp := strings.ToLower(p); strings.HasPrefix(lp, "plugins/bluemap/") || strings.HasPrefix(lp, "config/bluemap/") {
			return "hocon"
		}
	}
	return ""
}

const dynmapConfig = "plugins/dynmap/configuration.txt"

// Doc is what the config tab renders.
type Doc struct {
	Path        string    `json:"path"`
	Format      string    `json:"format"`
	Title       string    `json:"title"`
	Description string    `json:"description,omitempty"`
	Curated     bool      `json:"curated"`
	Enhanced    bool      `json:"enhanced"`
	Sections    []Section `json:"sections"`
	// Other holds generic fields not covered by the schema.
	Other []Section `json:"other"`
}

func scalars(format string, b []byte) ([]Scalar, error) {
	switch format {
	case "properties":
		var out []Scalar
		for _, e := range ParseProperties(b) {
			out = append(out, Scalar{Key: e.Key, Value: e.Value, Comment: e.Comment})
		}
		return out, nil
	case "yaml":
		return YAMLScalars(b)
	case "toml":
		return TOMLScalars(b)
	case "hocon":
		return HOCONScalars(b)
	}
	return nil, errors.New("this file type has no form; use the editor")
}

// Build turns a config file into form sections. Curated fields only appear when
// their key exists in the file, so a schema can never add unknown keys.
func Build(p string, b []byte) (*Doc, error) {
	format := FormatOf(p)
	vals, err := scalars(format, b)
	if err != nil {
		return nil, err
	}
	byKey := map[string]Scalar{}
	for _, v := range vals {
		byKey[v.Key] = v
	}
	title := path.Base(p)
	if dir := path.Dir(p); path.Dir(dir) == "plugins" {
		title = path.Base(dir) // plugins/Essentials/config.yml -> Essentials
	}
	doc := &Doc{Path: p, Format: format, Title: title, Sections: []Section{}, Other: []Section{}}
	used := map[string]bool{}
	if s := SchemaFor(p); s != nil {
		doc.Title, doc.Description, doc.Curated, doc.Enhanced = s.titleFor(p), s.Description, true, s.Enhanced
		for _, sec := range s.Sections {
			out := Section{Title: sec.Title, Preview: sec.Preview}
			for _, f := range sec.Fields {
				v, ok := byKey[f.Key]
				if !ok {
					continue
				}
				used[f.Key] = true
				f.Value = coerce(format, f.Type, v.Value)
				out.Fields = append(out.Fields, f)
			}
			// the resource pack upload shows even before the file has its lines
			if len(out.Fields) > 0 || sec.Preview == "resource-pack" {
				if out.Fields == nil {
					out.Fields = []Field{}
				}
				doc.Sections = append(doc.Sections, out)
			}
		}
	}
	// everything else, grouped by first path segment
	groups := map[string]*Section{}
	var order []string
	for _, v := range vals {
		if used[v.Key] {
			continue
		}
		group := "Settings"
		if format != "properties" {
			group = "General" // top-level keys; nested ones are grouped by their parent
			if g, _, ok := strings.Cut(v.Key, "."); ok {
				group = g
			}
		}
		sec, ok := groups[group]
		if !ok {
			sec = &Section{Title: group}
			groups[group] = sec
			order = append(order, group)
		}
		sec.Fields = append(sec.Fields, genericField(format, v))
	}
	for _, g := range order {
		doc.Other = append(doc.Other, *groups[g])
	}
	return doc, nil
}

func genericField(format string, v Scalar) Field {
	f := Field{Key: v.Key, Label: v.Key, Help: v.Comment, Value: v.Value}
	switch x := v.Value.(type) {
	case bool:
		f.Type = "bool"
	case int64:
		f.Type = "int"
	case float64:
		f.Type = "float"
	case string:
		f.Type = "string"
		if format == "properties" {
			// properties are untyped: guess from the text
			if x == "true" || x == "false" {
				f.Type, f.Value = "bool", x == "true"
			} else if n, err := strconv.ParseInt(x, 10, 64); err == nil && x != "" {
				f.Type, f.Value = "int", n
			}
		}
	}
	return f
}

// coerce converts a raw file value to what the form control expects.
func coerce(format, typ string, v any) any {
	s := fmt.Sprint(v)
	switch typ {
	case "bool":
		if b, ok := v.(bool); ok {
			return b
		}
		return strings.EqualFold(s, "true")
	case "int":
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
	case "float":
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
	case "enum", "string":
		return s
	}
	return v
}

// Apply validates values against the curated schema (when there is one) and writes them.
func Apply(p string, b []byte, values map[string]any) ([]byte, error) {
	format := FormatOf(p)
	if format == "" {
		return nil, errors.New("this file type has no form; use the editor")
	}
	if len(values) == 0 {
		return b, nil
	}
	fields := map[string]Field{}
	if s := SchemaFor(p); s != nil {
		for _, sec := range s.Sections {
			for _, f := range sec.Fields {
				fields[f.Key] = f
			}
		}
	}
	vals, err := scalars(format, b)
	if err != nil {
		return nil, err
	}
	existing := map[string]Scalar{}
	for _, v := range vals {
		existing[v.Key] = v
	}

	clean := map[string]any{}
	for _, k := range sortedKeys(values) {
		v := values[k]
		cur, ok := existing[k]
		if !ok {
			return nil, fmt.Errorf("%s is not in this file", k)
		}
		f, curated := fields[k]
		if !curated {
			f = genericField(format, cur)
		}
		if f.Managed {
			return nil, fmt.Errorf("%s is managed by Craterium", k)
		}
		nv, err := validate(f, v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Label, err)
		}
		// keep numeric enums numeric in typed formats (e.g. engine-mode: 2)
		if s, ok := nv.(string); ok && format != "properties" {
			switch cur.Value.(type) {
			case int64:
				if n, err := strconv.ParseInt(s, 10, 64); err == nil {
					nv = float64(n)
				}
			case bool:
				nv = s == "true"
			}
		}
		clean[k] = nv
	}

	switch format {
	case "properties":
		set := map[string]string{}
		for k, v := range clean {
			switch x := v.(type) {
			case float64:
				set[k] = strconv.FormatFloat(x, 'f', -1, 64)
			default:
				set[k] = fmt.Sprint(x)
			}
		}
		return SetProperties(b, set), nil
	case "yaml":
		return SetYAML(b, clean)
	case "hocon":
		return SetHOCON(b, clean)
	default:
		return SetTOML(b, clean)
	}
}

// validate checks a JSON value from the browser against a field.
func validate(f Field, v any) (any, error) {
	switch f.Type {
	case "bool":
		b, ok := v.(bool)
		if !ok {
			return nil, errors.New("must be on or off")
		}
		return b, nil
	case "int", "float":
		n, ok := v.(float64)
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, errors.New("must be a number")
		}
		if f.Type == "int" && n != math.Trunc(n) {
			return nil, errors.New("must be a whole number")
		}
		if f.Min != nil && n < *f.Min {
			return nil, fmt.Errorf("must be at least %v", *f.Min)
		}
		if f.Max != nil && n > *f.Max {
			return nil, fmt.Errorf("must be at most %v", *f.Max)
		}
		return n, nil
	case "enum":
		s, ok := v.(string)
		if !ok {
			return nil, errors.New("pick one of the options")
		}
		for _, o := range f.Options {
			if o.Value == s {
				return s, nil
			}
		}
		return nil, errors.New("pick one of the options")
	default:
		s, ok := v.(string)
		if !ok {
			return nil, errors.New("must be text")
		}
		if len(s) > 64<<10 {
			return nil, errors.New("is too long")
		}
		return s, nil
	}
}

// Discover lists config files worth showing: curated server files first, then
// other files in the server folder and config/, then plugin configs (curated or
// not) by path.
func Discover(exists func(string) bool, glob func(dir string) []string) []Listed {
	var out, rest, plugins []Listed
	seen := map[string]bool{}
	for _, f := range CuratedFiles() {
		if !exists(f) {
			continue
		}
		s := schemas[f]
		l := Listed{Path: f, Title: s.titleFor(f), Curated: true, Enhanced: s.Enhanced, Format: s.Format, Plugin: isPluginFile(f)}
		if l.Plugin {
			plugins = append(plugins, l)
		} else {
			out = append(out, l)
		}
		seen[f] = true
	}
	for _, dir := range []string{".", "config"} {
		for _, f := range glob(dir) {
			if !seen[f] && FormatOf(f) != "" {
				rest = append(rest, Listed{Path: f, Title: path.Base(f), Format: FormatOf(f)})
				seen[f] = true
			}
		}
	}
	pluginConfigs := map[string]bool{"config.yml": true, "config.yaml": true, "config.toml": true}
	for _, f := range glob("plugins/*") {
		if !seen[f] && FormatOf(f) != "" && pluginConfigs[path.Base(f)] {
			plugins = append(plugins, Listed{Path: f, Title: path.Base(path.Dir(f)), Format: FormatOf(f), Plugin: true})
			seen[f] = true
		}
	}
	// BlueMap has one file per map; the default worlds' are curated above
	for _, f := range append(glob("plugins/BlueMap/maps"), glob("config/bluemap/maps")...) {
		if !seen[f] && FormatOf(f) == "hocon" {
			plugins = append(plugins, Listed{Path: f, Title: "BlueMap map (" + strings.TrimSuffix(path.Base(f), ".conf") + ")", Format: "hocon", Plugin: true})
			seen[f] = true
		}
	}
	sort.SliceStable(rest, func(a, b int) bool { return rest[a].Path < rest[b].Path })
	sort.SliceStable(plugins, func(a, b int) bool { return plugins[a].Path < plugins[b].Path })
	return append(append(out, rest...), plugins...)
}

// isPluginFile: plugins/<name>/... and a mod's own folder, config/<mod>/...
// (config/paper-global.yml is the server's).
func isPluginFile(p string) bool {
	return strings.HasPrefix(p, "plugins/") || strings.HasPrefix(p, "config/") && strings.Count(p, "/") >= 2
}

// Listed is one entry in the config file list.
type Listed struct {
	Path     string `json:"path"`
	Title    string `json:"title"`
	Format   string `json:"format"`
	Curated  bool   `json:"curated"`
	Enhanced bool   `json:"enhanced"`
	Plugin   bool   `json:"plugin"`
}
