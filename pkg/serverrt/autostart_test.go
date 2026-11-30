package serverrt

import (
	"testing"
)

func TestAutostartOrder(t *testing.T) {
	srv := func(name, kind, state string, on bool) *Server {
		return &Server{ID: name, Name: name, Kind: kind, InstallState: state, Autostart: on}
	}
	in := []*Server{
		srv("survival", "game", InstallInstalled, true),
		srv("creative", "game", InstallInstalled, true),
		srv("off", "game", InstallInstalled, false),
		srv("broken", "game", InstallFailed, true),
		srv("velocity", "proxy", InstallInstalled, true),
	}
	var got []string
	for _, s := range autostartOrder(in) {
		got = append(got, s.Name)
	}
	want := []string{"velocity", "creative", "survival"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for k := range want {
		if got[k] != want[k] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
