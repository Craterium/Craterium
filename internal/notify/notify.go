// Package notify is the panel's internal event bus for notifications. Event
// sources (server runtimes, backups, the scheduler, the agent hub, the
// updater, Geyser, sign-ins) publish small events here; internal/notifier
// enriches, coalesces and delivers them to the configured channels.
//
// This package only depends on the standard library, so any package can
// publish without pulling in the delivery code. A nil *Bus is valid and drops
// everything, so sources work unchanged when notifications are not wired up.
package notify

import (
	"sync"
	"sync/atomic"
	"time"
)

// Severity of an event: it picks colours (Discord), priorities (ntfy) and icons.
type Severity string

const (
	Info    Severity = "info"
	Success Severity = "success"
	Warning Severity = "warning"
	Error   Severity = "error"
)

// Event types. See internal/notifier's catalog for labels and defaults.
const (
	ServerCrashed             = "server.crashed"
	ServerStartFailed         = "server.start_failed"
	ServerStoppedUnexpectedly = "server.stopped_unexpectedly"
	ServerInstallFailed       = "server.install_failed"
	ServerStarted             = "server.started"
	ServerStopped             = "server.stopped"
	ServerDiskWarning         = "server.disk_warning"
	ServerDiskOver            = "server.disk_over"
	ServerLagging             = "server.lagging"
	ServerCrashLoop           = "server.crash_loop"
	BackupFailed              = "backup.failed"
	BackupDone                = "backup.done"
	ScheduleFailed            = "schedule.failed"
	CopyDone                  = "server.copy_done"   // a clone, refresh or move finished
	CopyFailed                = "server.copy_failed" // a clone, refresh or move failed
	NodeOffline               = "node.offline"
	NodeOnline                = "node.online"
	NodeDiskLow               = "node.disk_low"
	UpdateAvailable           = "update.available"
	GeyserFailed              = "geyser.failed"
	SecurityFailedLogins      = "security.failed_logins"
	SecurityNewLocation       = "security.new_location"
	PlayerJoined              = "player.joined"
	PlayerLeft                = "player.left"
	ProxyUnderAttack          = "proxy.under_attack"
	ProxyAttackOver           = "proxy.attack_over"
	Test                      = "test"

	// LoginFailed is raw input: the notifier counts these and publishes
	// SecurityFailedLogins once a threshold is reached. It is never delivered.
	LoginFailed = "auth.login_failed"
)

// Event is something that happened. Sources fill what they know; the notifier
// looks up server and node names and builds the title from the catalog.
type Event struct {
	Type     string
	Severity Severity // empty: the catalog's default for Type
	// Message is the detail line, e.g. the error of a failed backup.
	Message  string
	ServerID string
	NodeID   string
	// Subject names what the event is about when it is not a server or node:
	// a player name, a user name, a version.
	Subject string
	// Key separates events of one type and target that must not be coalesced
	// together (e.g. two different players), and names one-time events.
	Key string
	// Once: deliver at most once per Type and Key, ever (update available).
	Once bool
	At   time.Time
}

// Bus carries events from sources to the notifier. Publish never blocks: when
// the notifier falls behind, events are dropped and counted.
type Bus struct {
	ch      chan Event
	dropped atomic.Int64
}

// NewBus makes a bus that buffers size events.
func NewBus(size int) *Bus { return &Bus{ch: make(chan Event, size)} }

// Publish queues ev. It is safe on a nil bus (a no-op) and from any goroutine,
// including with locks held.
func (b *Bus) Publish(ev Event) {
	if b == nil {
		return
	}
	if ev.At.IsZero() {
		ev.At = time.Now()
	}
	select {
	case b.ch <- ev:
	default:
		b.dropped.Add(1)
	}
}

// Events is what the notifier reads.
func (b *Bus) Events() <-chan Event { return b.ch }

// Dropped counts events lost because the buffer was full.
func (b *Bus) Dropped() int64 { return b.dropped.Load() }

// ---- server state transitions ----

// ServerWatch turns the state changes of server runtimes (local or mirrored
// from agents) into events. States are pkg/serverrt's State values; this
// package does not import serverrt to stay dependency free.
type ServerWatch struct {
	bus  *Bus
	mu   sync.Mutex
	last map[string]string // server id → last known state ("unknown" is skipped)

	// OnCrash, when set, gets the events of a server that crashed or ended on
	// its own (ServerCrashed, ServerStartFailed after a crash, and
	// ServerStoppedUnexpectedly) instead of the bus, with the states before
	// and after. It must publish them itself (after adding what it found)
	// and must not block. Set it before the first Observe.
	OnCrash func(ev Event, prev, state string)
}

// NewServerWatch publishes to bus.
func NewServerWatch(bus *Bus) *ServerWatch {
	return &ServerWatch{bus: bus, last: map[string]string{}}
}

// Observe records a state of a server and publishes what the change means.
// The first state seen for a server (after a panel start or a node
// reconnect) only sets the baseline. "unknown" (node offline) keeps the last
// known state, so running → unknown → crashed is still a crash.
func (w *ServerWatch) Observe(serverID, state string) {
	if w == nil || serverID == "" || state == "unknown" {
		return
	}
	w.mu.Lock()
	prev, seen := w.last[serverID]
	w.last[serverID] = state
	w.mu.Unlock()
	if !seen || prev == state {
		return
	}
	ev := Event{ServerID: serverID}
	switch state {
	case "crashed":
		if prev == "starting" {
			ev.Type, ev.Message = ServerStartFailed, "The server crashed while starting."
		} else {
			ev.Type, ev.Message = ServerCrashed, "The server process exited with an error."
		}
	case "stopped":
		switch prev {
		case "stopping":
			ev.Type = ServerStopped
		case "starting":
			ev.Type, ev.Message = ServerStartFailed, "The server exited before it finished starting."
		case "running":
			ev.Type, ev.Message = ServerStoppedUnexpectedly, "The server stopped without a stop from the panel (for example /stop in game, or the process was killed)."
		default:
			return
		}
	case "running":
		if prev != "starting" {
			return
		}
		ev.Type = ServerStarted
	case "install_failed":
		ev.Type = ServerInstallFailed
	default:
		return
	}
	if w.OnCrash != nil && (state == "crashed" || ev.Type == ServerStoppedUnexpectedly) {
		w.OnCrash(ev, prev, state)
		return
	}
	w.bus.Publish(ev)
}

// Forget drops a deleted server.
func (w *ServerWatch) Forget(serverID string) {
	if w == nil {
		return
	}
	w.mu.Lock()
	delete(w.last, serverID)
	w.mu.Unlock()
}

// ---- nodes ----

// NodeWatch turns agent connects and disconnects into events. A node is only
// reported offline after grace, so an agent restart or a short network blip
// stays quiet; "back online" is only sent after an "offline".
type NodeWatch struct {
	bus   *Bus
	grace time.Duration

	mu      sync.Mutex
	pending map[string]*time.Timer // offline, not reported yet
	down    map[string]bool        // reported offline
}

// NewNodeWatch publishes to bus after grace.
func NewNodeWatch(bus *Bus, grace time.Duration) *NodeWatch {
	return &NodeWatch{bus: bus, grace: grace, pending: map[string]*time.Timer{}, down: map[string]bool{}}
}

// Changed is called with online = false when a node's agent disconnects and
// with true when it connects.
func (w *NodeWatch) Changed(nodeID string, online bool) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if online {
		if t := w.pending[nodeID]; t != nil {
			t.Stop()
			delete(w.pending, nodeID)
		}
		if w.down[nodeID] {
			delete(w.down, nodeID)
			w.bus.Publish(Event{Type: NodeOnline, NodeID: nodeID})
		}
		return
	}
	if w.pending[nodeID] != nil || w.down[nodeID] {
		return
	}
	since := time.Now()
	w.pending[nodeID] = time.AfterFunc(w.grace, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.pending[nodeID] == nil {
			return
		}
		delete(w.pending, nodeID)
		w.down[nodeID] = true
		w.bus.Publish(Event{Type: NodeOffline, NodeID: nodeID, At: since,
			Message: "Its agent disconnected at " + since.UTC().Format("15:04 MST") + " and has not come back."})
	})
}
