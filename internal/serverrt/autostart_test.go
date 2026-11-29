package serverrt

import (
	"testing"

	"github.com/Craterium/Craterium/internal/store"
)

func TestAutostartOrder(t *testing.T) {
	srv := func(name, kind, state string, on bool) *store.Server {
		return &store.Server{ID: name, Name: name, Kind: kind, InstallState: state, Autostart: on}
	}
	in := []*store.Server{
		srv("survival", "game", store.InstallInstalled, true),
		srv("creative", "game", store.InstallInstalled, true),
		srv("off", "game", store.InstallInstalled, false),
		srv("broken", "game", store.InstallFailed, true),
		srv("velocity", "proxy", store.InstallInstalled, true),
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
