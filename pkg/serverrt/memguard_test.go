package serverrt

import (
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestClaimMemory(t *testing.T) {
	m := New(nil, nil, slog.New(slog.DiscardHandler), t.TempDir(), nil, nil)
	free := uint64(6656) << 20 // 6.5 GB
	m.memFree = func() (uint64, error) { return free, nil }
	big := &Server{ID: "big", Name: "Friends", MemoryMB: 7168} // 8.75 GB with overhead

	_, err := m.claimMemory(big)
	if !errors.Is(err, ErrMemory) || !strings.Contains(err.Error(), "Friends can use up to 8.8 GB, but this machine has 6.5 GB free") {
		t.Fatalf("%v", err)
	}
	forced := *big
	forced.IgnoreMemory = true
	release, err := m.claimMemory(&forced)
	if err != nil {
		t.Fatal(err)
	}
	// the other start is counted until it is up
	small := &Server{ID: "small", Name: "Small", MemoryMB: 1024}
	if _, err := m.claimMemory(small); !errors.Is(err, ErrMemory) || !strings.Contains(err.Error(), "starting right now") {
		t.Fatalf("a second start at the same time: %v", err)
	}
	release()
	if _, err := m.claimMemory(small); err != nil {
		t.Fatal(err)
	}
	// a claim ends once its server is no longer starting
	m.memClaims["old"] = memClaim{100000, time.Now().Add(-time.Minute)}
	if _, err := m.claimMemory(small); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.memClaims["old"]; ok {
		t.Error("an old claim was kept")
	}

	free = 0
	if _, err := m.claimMemory(&Server{ID: "g", Kind: KindGeyser, MemoryMB: 1024}); err != nil {
		t.Errorf("Geyser: %v", err)
	}
	m.SetMemoryReserve(-1)
	if _, err := m.claimMemory(big); err != nil {
		t.Errorf("turned off: %v", err)
	}
}
