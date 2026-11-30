package hostinfo

import "testing"

func TestParseJavaVersion(t *testing.T) {
	cases := []struct {
		out   string
		major int
	}{
		{"Picked up JAVA_TOOL_OPTIONS: -Dx=1\nopenjdk version \"21.0.13.1\" 2025-10-21\nOpenJDK Runtime Environment", 21},
		{"java version \"1.8.0_402\"\nJava(TM) SE Runtime", 8},
		{"openjdk version \"25\" 2025-09-16", 25},
		{"openjdk version \"17-ea\" 2021", 17},
	}
	for _, c := range cases {
		j, ok := parseJavaVersion("/x/java", c.out)
		if !ok || j.Major != c.major {
			t.Errorf("%q: got %+v %v, want major %d", c.out, j, ok, c.major)
		}
	}
	if j, _ := parseJavaVersion("/x/java", "Picked up X\nopenjdk version \"21\""); j.Vendor != `openjdk version "21"` {
		t.Errorf("vendor = %q", j.Vendor)
	}
	if _, ok := parseJavaVersion("/x/java", "Error: could not create the VM"); ok {
		t.Error("parsed garbage")
	}
}
