package notify

import (
	"testing"
	"time"
)

func drain(b *Bus) []Event {
	var out []Event
	for {
		select {
		case ev := <-b.Events():
			out = append(out, ev)
		default:
			return out
		}
	}
}

func TestBusNeverBlocks(t *testing.T) {
	var nilBus *Bus
	nilBus.Publish(Event{Type: ServerCrashed}) // no panic

	b := NewBus(2)
	for range 5 {
		b.Publish(Event{Type: ServerCrashed})
	}
	if got := len(drain(b)); got != 2 {
		t.Fatalf("buffered %d, want 2", got)
	}
	if b.Dropped() != 3 {
		t.Fatalf("dropped %d, want 3", b.Dropped())
	}
	b.Publish(Event{Type: ServerCrashed})
	if ev := drain(b); len(ev) != 1 || ev[0].At.IsZero() {
		t.Fatalf("time not set: %+v", ev)
	}
}

func TestServerWatch(t *testing.T) {
	b := NewBus(64)
	w := NewServerWatch(b)
	steps := []struct {
		state string
		want  string // "" = no event
	}{
		{"running", ""}, // baseline after a panel start
		{"crashed", ServerCrashed},
		{"starting", ""},
		{"crashed", ServerStartFailed},
		{"starting", ""},
		{"running", ServerStarted},
		{"stopping", ""},
		{"stopped", ServerStopped},
		{"starting", ""},
		{"stopped", ServerStartFailed},
		{"starting", ""},
		{"running", ServerStarted},
		{"stopped", ServerStoppedUnexpectedly}, // no "stopping" first
		{"installing", ""},
		{"install_failed", ServerInstallFailed},
		{"stopped", ""},
		{"starting", ""},
		{"running", ServerStarted},
		{"unknown", ""}, // node went away
		{"running", ""}, // and came back, nothing changed
		{"unknown", ""},
		{"crashed", ServerCrashed}, // crashed while the node was away
	}
	for i, s := range steps {
		w.Observe("s1", s.state)
		got := drain(b)
		switch {
		case s.want == "" && len(got) > 0:
			t.Fatalf("step %d (%s): unexpected %+v", i, s.state, got)
		case s.want != "" && (len(got) != 1 || got[0].Type != s.want || got[0].ServerID != "s1"):
			t.Fatalf("step %d (%s): got %+v, want %s", i, s.state, got, s.want)
		}
	}
	// a second server starts with its own baseline
	w.Observe("s2", "crashed")
	if got := drain(b); len(got) != 0 {
		t.Fatalf("baseline of s2: %+v", got)
	}
}

func TestNodeWatchGrace(t *testing.T) {
	b := NewBus(64)
	w := NewNodeWatch(b, 50*time.Millisecond)
	// a blip shorter than the grace period stays quiet
	w.Changed("n1", false)
	time.Sleep(10 * time.Millisecond)
	w.Changed("n1", true)
	time.Sleep(80 * time.Millisecond)
	if got := drain(b); len(got) != 0 {
		t.Fatalf("blip reported: %+v", got)
	}
	// a real outage: offline once, then back once
	w.Changed("n1", false)
	w.Changed("n1", false)
	time.Sleep(100 * time.Millisecond)
	got := drain(b)
	if len(got) != 1 || got[0].Type != NodeOffline || got[0].NodeID != "n1" {
		t.Fatalf("offline: %+v", got)
	}
	w.Changed("n1", true)
	w.Changed("n1", true)
	got = drain(b)
	if len(got) != 1 || got[0].Type != NodeOnline {
		t.Fatalf("online: %+v", got)
	}
}
