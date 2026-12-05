package configedit

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// realDefaults loads the default files a real server or plugin generated for
// path p: testdata/defaults/<p>, plus variants from other versions named
// <p>@<version> (e.g. velocity.toml@3.5.1).
func realDefaults(t *testing.T, p string) map[string][]byte {
	t.Helper()
	base := filepath.Join("testdata", "defaults", filepath.FromSlash(p))
	names, _ := filepath.Glob(base + "@*")
	if _, err := os.Stat(base); err == nil {
		names = append(names, base)
	}
	out := map[string][]byte{}
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(n)] = b
	}
	return out
}

// scalarType names the field type a file value has.
func scalarType(format string, v any) string {
	switch x := v.(type) {
	case bool:
		return "bool"
	case int64:
		return "int"
	case float64:
		return "float"
	case string:
		if format == "properties" {
			return genericField(format, Scalar{Value: x}).Type
		}
		return "string"
	}
	return fmt.Sprintf("%T", v)
}

// jsonValue is v as the browser would send it back.
func jsonValue(f Field) any {
	switch x := f.Value.(type) {
	case int64:
		return float64(x)
	case bool, float64, string:
		return x
	}
	return f.Value
}

// Every curated field must exist in a real default file with the type the file
// has, its default must be valid for the field, and saving it must work. This
// catches wrong keys and types, and fields whose value can be a word or a
// number (Paper's "default"): those must stay generic.
func TestSchemasMatchRealDefaults(t *testing.T) {
	done := map[*Schema]bool{}
	for _, p := range CuratedFiles() {
		s := schemas[p]
		if done[s] {
			continue
		}
		done[s] = true
		t.Run(s.ID, func(t *testing.T) {
			files := realDefaults(t, s.File)
			if len(files) == 0 {
				t.Fatalf("no real default file for %s in testdata/defaults", s.File)
			}
			found := map[string]bool{}
			for name, b := range files {
				vals, err := scalars(s.Format, b)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				byKey := map[string]Scalar{}
				for _, v := range vals {
					byKey[v.Key] = v
				}
				for _, sec := range s.Sections {
					for _, f := range sec.Fields {
						v, ok := byKey[f.Key]
						if !ok {
							continue
						}
						found[f.Key] = true
						checkFieldAgainst(t, name, s.Format, f, v)
					}
				}
				// every path of the schema builds and saves the file
				for _, path := range s.Paths() {
					doc, err := Build(path, b)
					if err != nil {
						t.Fatalf("%s as %s: %v", name, path, err)
					}
					for _, sec := range doc.Sections {
						for _, f := range sec.Fields {
							if _, err := Apply(path, b, map[string]any{f.Key: jsonValue(f)}); err != nil && !f.Managed {
								t.Errorf("%s as %s: saving %s unchanged: %v", name, path, f.Key, err)
							}
						}
					}
				}
			}
			for _, sec := range s.Sections {
				for _, f := range sec.Fields {
					if !found[f.Key] {
						t.Errorf("%s is in no real default file of %s", f.Key, s.File)
					}
				}
			}
		})
	}
}

func checkFieldAgainst(t *testing.T, file, format string, f Field, v Scalar) {
	t.Helper()
	got := scalarType(format, v.Value)
	if format == "properties" && f.Type == "string" {
		got = "string" // properties are untyped; text that looks like a number is fine
	}
	if f.Type == "enum" {
		// the options must have the file's scalar type, and the default must be one of them
		for _, o := range f.Options {
			if !parsesAs(o.Value, got) {
				t.Errorf("%s: %s: option %q is not a %s like the file's value %v", file, f.Key, o.Value, got, v.Value)
			}
		}
		cur := fmt.Sprint(v.Value)
		if !slices.ContainsFunc(f.Options, func(o Option) bool { return o.Value == cur }) {
			t.Errorf("%s: %s: the default %q is not an option", file, f.Key, cur)
		}
		return
	}
	if f.Type == "float" && got == "int" && format == "hocon" {
		got = "float" // HOCON reads 1 as a float where one is expected
	}
	if got != f.Type {
		t.Errorf("%s: %s is a %s in the schema but %s (%v) in the real file", file, f.Key, f.Type, got, v.Value)
		return
	}
	f.Value = coerce(format, f.Type, v.Value)
	if _, err := validate(f, jsonValue(f)); err != nil {
		t.Errorf("%s: %s: the default %v is not valid: %v", file, f.Key, v.Value, err)
	}
}

func parsesAs(s, typ string) bool {
	switch typ {
	case "bool":
		return s == "true" || s == "false"
	case "int":
		_, err := strconv.ParseInt(s, 10, 64)
		return err == nil
	case "float":
		_, err := strconv.ParseFloat(s, 64)
		return err == nil
	}
	return true
}

// Every testdata default file belongs to a schema, so none is forgotten.
func TestRealDefaultsHaveSchemas(t *testing.T) {
	err := filepath.WalkDir(filepath.Join("testdata", "defaults"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(filepath.Join("testdata", "defaults"), p)
		rel = filepath.ToSlash(rel)
		if at := strings.LastIndex(rel, "@"); at > 0 {
			rel = rel[:at] // a variant from another version
		}
		if SchemaFor(rel) == nil {
			t.Errorf("testdata/defaults/%s has no schema", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
