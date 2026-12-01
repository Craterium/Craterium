package configedit

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSchemaHints(t *testing.T) {
	const full = props + "view-distance=10\nplayer-idle-timeout=0\ndifficulty=easy\nmax-tick-time=60000\n"
	doc, err := Build("server.properties", []byte(full))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Field{}
	previews := map[string]string{}
	for _, sec := range doc.Sections {
		previews[sec.Title] = sec.Preview
		for _, f := range sec.Fields {
			got[f.Key] = f
		}
	}
	if f := got["view-distance"]; f.Widget != "slider" || f.Unit != "chunks" || *f.Min != 3 || *f.Max != 32 {
		t.Errorf("view-distance hints: %+v", f)
	}
	if f := got["player-idle-timeout"]; f.Widget != "duration" || f.Unit != "min" || len(f.Options) != 1 || f.Options[0].Label != "Never" {
		t.Errorf("player-idle-timeout hints: %+v", f)
	}
	if f := got["difficulty"]; f.Widget != "segmented" || f.Options[0].Icon == "" {
		t.Errorf("difficulty hints: %+v", f)
	}
	if !got["motd"].Wide {
		t.Error("motd should span both columns")
	}
	if previews["Look and feel"] != "server-list" || previews["Performance"] != "chunks" {
		t.Errorf("previews: %v", previews)
	}
	// the hints reach the browser under their JSON names
	b, _ := json.Marshal(got["max-players"])
	for _, want := range []string{`"widget":"slider"`, `"slider_max":200`, `"unit":"players"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("max-players JSON %s lacks %s", b, want)
		}
	}

	// ranges from the hints are enforced on save
	for _, bad := range []map[string]any{
		{"view-distance": float64(64)},
		{"view-distance": float64(2)},
		{"view-distance": 10.5},
		{"player-idle-timeout": float64(-1)},
		{"max-tick-time": float64(-2)},
		{"difficulty": "nightmare"},
	} {
		if _, err := Apply("server.properties", []byte(full), bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	// slider_max only limits the track: larger values up to max are fine
	out, err := Apply("server.properties", []byte(full), map[string]any{
		"view-distance": float64(32), "max-tick-time": float64(-1), "player-idle-timeout": float64(0), "max-players": float64(500),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"view-distance=32", "max-tick-time=-1", "player-idle-timeout=0", "max-players=500"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestCheckSchema(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	// a schema from before the hints existed is still valid
	var old Schema
	if err := json.Unmarshal([]byte(`{"id":"x","file":"x.yml","format":"yaml","title":"X","sections":[{"title":"A","fields":[
		{"key":"a","label":"A","type":"int","min":0,"max":5},
		{"key":"b","label":"B","type":"enum","options":[{"value":"1","label":"One"}]},
		{"key":"c","label":"C","type":"string","widget":"secret"}]}]}`), &old); err != nil {
		t.Fatal(err)
	}
	if err := checkSchema(&old); err != nil {
		t.Fatalf("old schema rejected: %v", err)
	}
	for name, bad := range map[string]Field{
		"unknown widget":      {Key: "k", Type: "int", Widget: "dial"},
		"widget for type":     {Key: "k", Type: "string", Widget: "slider"},
		"slider without max":  {Key: "k", Type: "int", Widget: "slider", Min: f(0)},
		"duration no unit":    {Key: "k", Type: "int", Widget: "duration"},
		"port range":          {Key: "k", Type: "int", Widget: "port", Min: f(0), Max: f(70000)},
		"min above max":       {Key: "k", Type: "int", Min: f(5), Max: f(1)},
		"range on string":     {Key: "k", Type: "string", Max: f(1)},
		"option out of range": {Key: "k", Type: "int", Min: f(0), Max: f(5), Options: []Option{{Value: "9", Label: "Nine"}}},
		"option not a number": {Key: "k", Type: "int", Options: []Option{{Value: "x", Label: "X"}}},
		"slider_max too big":  {Key: "k", Type: "int", Widget: "slider", Min: f(0), Max: f(5), SliderMax: f(9)},
		"slider_max no range": {Key: "k", Type: "int", SliderMax: f(9)},
		"enum without opts":   {Key: "k", Type: "enum"},
		"options on a bool":   {Key: "k", Type: "bool", Options: []Option{{Value: "1", Label: "One"}}},
		"unknown type":        {Key: "k", Type: "date"},
	} {
		if err := checkField(bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := checkSchema(&Schema{Sections: []Section{{Title: "A", Preview: "hologram"}}}); err == nil {
		t.Error("unknown preview accepted")
	}
	dup := Field{Key: "k", Label: "K", Type: "bool"}
	if err := checkSchema(&Schema{Sections: []Section{{Title: "A", Fields: []Field{dup}}, {Title: "B", Fields: []Field{dup}}}}); err == nil {
		t.Error("duplicate key accepted")
	}
	// the embedded schemas all passed checkSchema when the package loaded
	if len(schemas) < 6 {
		t.Errorf("only %d schemas loaded", len(schemas))
	}
}
