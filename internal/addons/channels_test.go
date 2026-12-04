package addons

import "testing"

func TestUpdateAllowed(t *testing.T) {
	for _, c := range []struct {
		installed, channel string
		pre, want          bool
	}{
		{"release", "release", false, true},
		{"release", "beta", false, false},
		{"release", "alpha", false, false},
		{"", "beta", false, false}, // unknown installed: a release
		{"beta", "release", false, true},
		{"beta", "beta", false, true},
		{"beta", "alpha", false, false},
		{"alpha", "alpha", false, true},
		{"release", "alpha", true, true},
		{"Release", "Snapshot", false, false}, // Hangar channels
		{"Snapshot", "Release", false, true},
	} {
		if got := UpdateAllowed(c.installed, c.channel, c.pre); got != c.want {
			t.Errorf("UpdateAllowed(%q, %q, %v) = %v", c.installed, c.channel, c.pre, got)
		}
	}
}

func TestLatestUpdate(t *testing.T) {
	f := &File{Name: "x.jar"}
	list := []Version{ // newest first
		{ID: "a3", Channel: "alpha", Compatible: true, File: f},
		{ID: "b2", Channel: "beta", Compatible: true, File: f},
		{ID: "r2", Channel: "release", Compatible: false, File: f},
		{ID: "r1", Channel: "release", Compatible: true, File: f},
	}
	for installed, want := range map[string]string{"release": "r1", "beta": "b2", "alpha": "a3"} {
		if got := LatestUpdate(list, installed, false); got == nil || got.ID != want {
			t.Errorf("installed %s: %+v", installed, got)
		}
	}
	if got := LatestUpdate(list, "release", true); got == nil || got.ID != "a3" {
		t.Errorf("with pre-releases: %+v", got)
	}
	if got := LatestUpdate(list[:2], "release", false); got != nil {
		t.Errorf("only pre-releases: %+v", got)
	}
}
