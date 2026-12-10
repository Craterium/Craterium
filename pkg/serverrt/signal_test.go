//go:build !windows

package serverrt

import (
	"os/exec"
	"testing"
)

func TestKilledBySignal(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	_ = cmd.Process.Kill()
	err := cmd.Wait()
	if got := killedBySignal(err); got != "9 (killed)" {
		t.Errorf("killedBySignal = %q", got)
	}
	ok := exec.Command("true")
	if got := killedBySignal(ok.Run()); got != "" {
		t.Errorf("clean exit: %q", got)
	}
	if got := killedBySignal(exec.Command("false").Run()); got != "" {
		t.Errorf("exit code 1: %q", got)
	}
}
