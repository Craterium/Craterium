//go:build unix

package serverrt

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// setProcAttr puts the server in its own process group so a Ctrl+C or signal to
// the panel does not reach it; it keeps running and is reconnected on restart.
func setProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// openStdin creates a FIFO the server reads commands from. The FIFO outlives the
// panel, so a restarted panel can reopen it and keep sending commands.
func openStdin(meta string) (child *os.File, panel io.WriteCloser, closeChild bool, err error) {
	p := filepath.Join(meta, "stdin")
	_ = os.Remove(p)
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		return nil, nil, false, err
	}
	// O_RDWR never blocks and never sees EOF while either side is alive
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return nil, nil, false, err
	}
	return f, f, false, nil
}

// reopenStdin connects to the FIFO of a server started by an earlier panel process.
func reopenStdin(meta string) (io.WriteCloser, error) {
	return os.OpenFile(filepath.Join(meta, "stdin"), os.O_WRONLY|syscall.O_NONBLOCK, 0)
}
