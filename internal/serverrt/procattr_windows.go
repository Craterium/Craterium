package serverrt

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
)

const (
	createNoWindow        = 0x08000000
	createNewProcessGroup = 0x00000200
)

// setProcAttr detaches the server from the panel's console: no window, and a
// Ctrl+C in the panel's terminal does not reach it.
func setProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow | createNewProcessGroup}
}

// openStdin uses an anonymous pipe. Windows has no FIFO that survives the panel,
// so a reconnected server cannot receive commands (it can still be stopped).
func openStdin(string) (child *os.File, panel io.WriteCloser, closeChild bool, err error) {
	r, w, err := os.Pipe()
	return r, w, true, err
}

func reopenStdin(string) (io.WriteCloser, error) {
	return nil, errors.New("console commands are not available for reconnected servers on Windows")
}
