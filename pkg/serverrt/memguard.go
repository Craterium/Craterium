package serverrt

import (
	"errors"
	"fmt"
	"time"

	"github.com/Craterium/Craterium/pkg/hostinfo"
)

// Memory guard. A server that grows past the machine's free RAM does not fail
// alone: the host swaps until nothing on it answers, the panel included. So a
// start is refused unless all the server may use, plus a reserve for the
// host, is free now. A person can start it anyway (Server.IgnoreMemory); what
// starts on its own (a joining player, a schedule, autostart, a crash
// restart, the MCP tools) cannot.

// DefaultMemoryReserveMB stays free for the host (local_node.memory_reserve_mb).
const DefaultMemoryReserveMB = 512

// ErrMemory is why a start was refused; the full error has the numbers.
var ErrMemory = errors.New("not enough free RAM")

// startGrace is how long a start counts before its state says "starting".
const startGrace = 10 * time.Second

type memClaim struct {
	needMB int
	at     time.Time
}

// SetMemoryReserve sets how much RAM a start leaves free, in MB; a negative
// value turns the check off.
func (m *Manager) SetMemoryReserve(mb int) {
	m.memMu.Lock()
	m.memReserve = mb
	m.memMu.Unlock()
}

// claimMemory refuses s when the machine has too little RAM left for it. Two
// servers starting at once count each other: neither has grown yet. release
// takes the claim back when the start fails.
func (m *Manager) claimMemory(s *Server) (release func(), err error) {
	release = func() {
		m.memMu.Lock()
		delete(m.memClaims, s.ID)
		m.memMu.Unlock()
	}
	need := containerMemoryMB(max(s.MemoryMB, 256)) // heap and what the JVM needs besides it
	m.memMu.Lock()
	defer m.memMu.Unlock()
	if m.memReserve < 0 || s.Kind == KindGeyser {
		return release, nil
	}
	free, err := m.memFree()
	if err != nil {
		return release, nil // not measurable on this system
	}
	freeMB, claimed := int(free>>20), 0
	for id, c := range m.memClaims {
		if id == s.ID {
			continue
		}
		if st, _ := m.Status(id); st != StateStarting && time.Since(c.at) > startGrace {
			delete(m.memClaims, id) // up (what it uses is measured) or gone
			continue
		}
		claimed += c.needMB
	}
	if left := max(freeMB-claimed, 0); !s.IgnoreMemory && left < need+m.memReserve {
		why := ""
		if claimed > 0 {
			why = ", counting servers that are starting right now"
		}
		return nil, fmt.Errorf("%w: %s can use up to %s, but this machine has %s free%s (%s stay free for the system). Stop another server or give this one less RAM",
			ErrMemory, s.Name, gb(need), gb(left), why, gb(m.memReserve))
	}
	m.memClaims[s.ID] = memClaim{need, time.Now()}
	return release, nil
}

func gb(mb int) string { return fmt.Sprintf("%.1f GB", float64(mb)/1024) }

// memoryLow reports whether the host is too short of RAM for optional work.
func (m *Manager) memoryLow() bool {
	free, err := m.memFree()
	return err == nil && free < 1<<30
}

func hostMemFree() (uint64, error) { return hostinfo.FreeMemory() }
