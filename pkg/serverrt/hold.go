package serverrt

import (
	"errors"
	"fmt"
	"time"
)

// ErrHeld is returned by Start and Restart while another task (a restore) owns
// the server folder.
var ErrHeld = errors.New("the server is busy")

// Hold keeps the server from being started or reinstalled until release is called,
// so a task such as a restore can replace its folder. It fails while the server
// installs or is already held. The reason is shown to whoever tries to start it.
func (m *Manager) Hold(id, reason string) (release func(), err error) {
	i := m.inst(id)
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.state == StateInstalling {
		return nil, ErrBusy
	}
	if i.held != "" {
		return nil, fmt.Errorf("%w: %s", ErrHeld, i.held)
	}
	i.held = reason
	return func() {
		i.mu.Lock()
		i.held = ""
		i.mu.Unlock()
	}, nil
}

// Held returns why the server is held, or "".
func (m *Manager) Held(id string) string {
	i := m.inst(id)
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.held
}

func (i *instance) heldErr() error {
	if i.held == "" {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrHeld, i.held)
}

// Note prints a panel message into the server console.
func (m *Manager) Note(id, format string, a ...any) { m.inst(id).note(format, a...) }

// WaitStopped blocks until the server process has exited and its state settled,
// or the timeout passes. Returns true when it is stopped.
func (m *Manager) WaitStopped(id string, d time.Duration) bool { return m.wait(id, d) }

// Stopped reports whether no process runs for the server and none is being
// started, stopped or installed, so its folder may be replaced (a restore).
func (m *Manager) Stopped(id string) bool {
	switch st, _ := m.Status(id); st {
	case StateStopped, StateCrashed, StateFailed:
		return true
	}
	return false
}
