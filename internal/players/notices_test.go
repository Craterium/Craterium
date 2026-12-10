package players

import (
	"slices"
	"testing"
)

func TestNotices(t *testing.T) {
	ids := func(content, mode string) []string {
		var out []string
		for _, n := range notices(parseProperties(content), mode, content) {
			out = append(out, n.ID)
		}
		return out
	}
	for _, c := range []struct {
		content, mode string
		want          []string
	}{
		{"white-list=true\nonline-mode=true\n", ModeOnline, nil},
		{"white-list=false\n", ModeOnline, []string{"whitelist-off"}},
		{"", ModeOnline, []string{"whitelist-off"}},
		{"white-list=true\nonline-mode=false\n", ModeOffline, []string{"offline-mode"}},
		{"white-list=false\nonline-mode=false\n", ModeProxy, nil},
		{"white-list=true\nenable-rcon=true\nrcon.password=\n", ModeOnline, []string{"rcon-weak"}},
		{"white-list=true\nenable-rcon=true\nrcon.password=short\n", ModeOnline, []string{"rcon-weak"}},
		{"white-list=true\nenable-rcon=true\nrcon.password=a-long-random-password\n", ModeOnline, nil},
		{"white-list=true\nenable-rcon=false\nrcon.password=\n", ModeOnline, nil},
	} {
		if got := ids(c.content, c.mode); !slices.Equal(got, c.want) {
			t.Errorf("%q %s: %v, want %v", c.content, c.mode, got, c.want)
		}
	}
}
