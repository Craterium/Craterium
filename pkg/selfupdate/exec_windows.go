package selfupdate

import (
	"os"
	"os/exec"
)

// Reexec starts exe with the same arguments and exits. (Windows has no exec;
// a Windows service manager would restart the panel instead.)
func Reexec(exe string) error {
	cmd := exec.Command(exe, os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	os.Exit(0)
	return nil
}
