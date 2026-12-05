package migrate

import (
	"slices"
	"strings"
	"testing"
)

func TestCompareMC(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
		ok   bool
	}{
		{"1.21.10", "1.21.4", 1, true},
		{"1.21.4", "1.21.10", -1, true},
		{"1.21", "1.21.1", -1, true},
		{"1.21", "1.21.0", 0, true},
		{"1.20.6", "1.21", -1, true},
		{"1.9", "1.10", -1, true},
		// the new scheme comes after every 1.x
		{"26.1", "1.21.11", 1, true},
		{"1.21.11", "26.1", -1, true},
		{"26.1.2", "26.1", 1, true},
		{"26.2", "26.1.2", 1, true},
		{"27.1", "26.4", 1, true},
		// pre-releases and release candidates come before their release
		{"1.21.5-pre1", "1.21.5", -1, true},
		{"1.21.5-rc1", "1.21.5-pre3", 1, true},
		{"1.21.5-rc2", "1.21.5-rc1", 1, true},
		{"1.21.5-pre1", "1.21.4", 1, true},
		{"1.14 Pre-Release 1", "1.14", -1, true},
		{"26.4-pre-1", "26.4", -1, true},
		{"26.4-rc-1", "26.4-pre-3", 1, true},
		{"26.1-snapshot-1", "26.1-pre-1", -1, true},
		{"26.1-snapshot-2", "26.1-snapshot-10", -1, true},
		{"26.1-snapshot-1", "1.21.11", 1, true},
		// weekly snapshots order among themselves only
		{"25w14a", "25w10b", 1, true},
		{"25w14a", "25w14b", -1, true},
		{"25w14a", "1.21.5", 0, false},
		{"1.21.4", "24w45a", 0, false},
		// versions Craterium cannot order
		{"b1.7.3", "1.0", 0, false},
		{"3D Shareware v1.34", "1.14", 0, false},
		{"0.30", "1.0", 0, false},
		{"1.21.4", "1.21.4", 0, true},
	} {
		got, ok := CompareMC(c.a, c.b)
		if got != c.want || ok != c.ok {
			t.Errorf("CompareMC(%q, %q) = %d, %t; want %d, %t", c.a, c.b, got, ok, c.want, c.ok)
		}
	}
}

func TestStableMC(t *testing.T) {
	for v, want := range map[string]bool{"1.21.4": true, "26.1.2": true, "26.4-rc-1": false, "1.21.5-pre1": false, "25w14a": false, "26.1-snapshot-3": false} {
		if StableMC(v) != want {
			t.Errorf("StableMC(%q) = %t", v, !want)
		}
	}
}

func side(sw, kind, version string) Side {
	return Side{Software: sw, Kind: kind, Version: version, Stable: StableMC(version)}
}

func codes(v Verdict) []string {
	out := []string{}
	for _, c := range v.Consequences {
		out = append(out, c.Level+":"+c.Code)
	}
	return out
}

func TestJudgeFamilies(t *testing.T) {
	for _, c := range []struct {
		name     string
		from, to Side
		want     []string // level:code that must be there
		not      []string // codes that must not be there
		carry    bool
		risky    bool
	}{
		{"paper version bump", side("paper", "server", "1.21.4"), side("paper", "server", "1.21.10"),
			[]string{"info:upgrade"}, []string{"plugins_dropped"}, true, false},
		{"paper to purpur", side("paper", "server", "1.21.10"), side("purpur", "server", "1.21.10"),
			[]string{"info:paper_to_purpur"}, []string{"upgrade", "downgrade"}, true, false},
		{"purpur to paper", side("purpur", "server", "1.21.10"), side("paper", "server", "1.21.10"),
			[]string{"warning:purpur_to_paper"}, nil, true, false},
		{"paper to spigot", side("paper", "server", "1.21.10"), side("spigot", "server", "1.21.10"),
			[]string{"warning:paper_api"}, nil, true, false},
		{"paper to folia", side("paper", "server", "1.21.10"), side("folia", "server", "1.21.10"),
			[]string{"danger:folia_plugins"}, nil, true, true},
		{"purpur to folia", side("purpur", "server", "1.21.10"), side("folia", "server", "1.21.11"),
			[]string{"danger:folia_plugins", "info:upgrade"}, nil, true, true},
		{"folia to paper", side("folia", "server", "1.21.10"), side("paper", "server", "1.21.10"),
			[]string{"info:folia_to_paper"}, nil, true, false},
		{"paper to vanilla", side("paper", "server", "1.21.10"), side("vanilla", "server", "1.21.10"),
			[]string{"danger:plugins_dropped", "danger:nether_end_layout"}, nil, false, true},
		{"vanilla to paper", side("vanilla", "server", "1.21.10"), side("paper", "server", "1.21.10"),
			[]string{"warning:world_converted"}, []string{"plugins_dropped"}, false, false},
		{"paper to fabric", side("paper", "server", "1.21.10"), side("fabric", "loader", "1.21.10"),
			[]string{"danger:plugins_dropped", "danger:nether_end_layout"}, nil, false, true},
		{"fabric to paper", side("fabric", "loader", "1.21.10"), side("paper", "server", "1.21.10"),
			[]string{"danger:mods_dropped", "warning:world_converted"}, nil, false, true},
		{"fabric to vanilla", side("fabric", "loader", "1.21.10"), side("vanilla", "server", "1.21.10"),
			[]string{"danger:mods_dropped"}, nil, false, true},
		{"vanilla to fabric", side("vanilla", "server", "1.21.10"), side("fabric", "loader", "1.21.10"),
			[]string{"info:vanilla_to_mods"}, nil, false, false},
		{"fabric to forge", side("fabric", "loader", "1.21.10"), side("forge", "loader", "1.21.10"),
			[]string{"danger:mods_incompatible"}, nil, false, true},
		{"neoforge to fabric", side("neoforge", "loader", "1.21.10"), side("fabric", "loader", "1.21.10"),
			[]string{"danger:mods_incompatible"}, nil, false, true},
		{"forge to neoforge", side("forge", "loader", "1.21.1"), side("neoforge", "loader", "1.21.1"),
			[]string{"danger:mods_incompatible"}, nil, false, true},
		{"fabric to quilt", side("fabric", "loader", "1.21.10"), side("quilt", "loader", "1.21.10"),
			[]string{"info:fabric_to_quilt"}, nil, true, false},
		{"fabric bump", side("fabric", "loader", "1.21.4"), side("fabric", "loader", "26.1"),
			[]string{"info:upgrade"}, nil, true, false},
		{"hybrid", side("arclight", "hybrid", "1.21.1"), side("paper", "server", "1.21.1"),
			[]string{"warning:unpredictable"}, nil, false, false},
		{"velocity to waterfall", side("velocity", "proxy", "3.4.0"), side("waterfall", "proxy", "1.21"),
			[]string{"danger:proxy_plugins"}, []string{"downgrade", "upgrade", "unstable"}, false, true},
		{"velocity bump", side("velocity", "proxy", "3.4.0"), side("velocity", "proxy", "3.5.0-SNAPSHOT"),
			nil, []string{"downgrade", "unstable"}, true, false},
		{"snapshot target", side("paper", "server", "1.21.10"), side("vanilla", "server", "26.4-rc-1"),
			[]string{"warning:unstable", "info:upgrade"}, nil, false, true},
		{"build only", side("paper", "server", "1.21.10"), Side{Software: "paper", Kind: "server", Version: "1.21.10", Build: "130", Stable: true},
			[]string{"info:build"}, nil, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.from.Build == "" {
				c.from.Build = "100"
			}
			v := Judge(c.from, c.to)
			if len(v.Blockers) > 0 {
				t.Fatalf("blocked: %v", v.Blockers)
			}
			got := codes(v)
			for _, w := range c.want {
				if !slices.Contains(got, w) {
					t.Errorf("missing %s in %v", w, got)
				}
			}
			for _, n := range c.not {
				for _, g := range got {
					if strings.HasSuffix(g, ":"+n) {
						t.Errorf("unexpected %s in %v", n, got)
					}
				}
			}
			if v.AddonsCarry != c.carry {
				t.Errorf("addons carry = %t", v.AddonsCarry)
			}
			if v.Risky != c.risky {
				t.Errorf("risky = %t (%v)", v.Risky, got)
			}
		})
	}
}

func TestJudgeDowngrade(t *testing.T) {
	v := Judge(side("paper", "server", "1.21.10"), side("paper", "server", "1.21.4"))
	if !v.Downgrade || v.Direction != DirDowngrade || v.Risky {
		t.Fatalf("downgrade: %+v", v)
	}
	if !slices.Contains(codes(v), "danger:downgrade") {
		t.Fatal(codes(v))
	}
	// from the new scheme back to 1.x
	if v := Judge(side("paper", "server", "26.1.2"), side("purpur", "server", "1.21.11")); !v.Downgrade {
		t.Fatalf("26.1.2 to 1.21.11: %+v", v)
	}
	// a release to its own pre-release is a downgrade too
	if v := Judge(side("vanilla", "server", "1.21.5"), side("vanilla", "server", "1.21.5-rc1")); !v.Downgrade {
		t.Fatal("release to rc")
	}
	// up is not
	if v := Judge(side("paper", "server", "1.21.11"), side("paper", "server", "26.1")); v.Downgrade || v.Direction != DirUpgrade {
		t.Fatalf("upgrade: %+v", v)
	}
	// unknown: a warning, no downgrade flag
	v = Judge(side("vanilla", "server", "1.21.4"), side("vanilla", "server", "24w45a"))
	if v.Downgrade || v.Direction != DirUnknown || !slices.Contains(codes(v), "warning:direction_unknown") {
		t.Fatalf("unknown: %+v", v)
	}
}

func TestJudgeBlockers(t *testing.T) {
	for name, c := range map[string][2]Side{
		"same":            {Side{Software: "paper", Kind: "server", Version: "1.21.4", Build: "232"}, Side{Software: "paper", Kind: "server", Version: "1.21.4", Build: "232"}},
		"proxy to server": {side("velocity", "proxy", "3.4.0"), side("paper", "server", "1.21.4")},
		"server to proxy": {side("paper", "server", "1.21.4"), side("velocity", "proxy", "3.4.0")},
		"bedrock":         {side("paper", "server", "1.21.4"), side("bedrock", "server", "1.21.4")},
	} {
		if v := Judge(c[0], c[1]); len(v.Blockers) == 0 {
			t.Errorf("%s: not blocked", name)
		}
	}
}
