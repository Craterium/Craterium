package serverrt

import (
	"os"
	"strconv"
	"strings"
)

// procToken identifies a process instance: its start time in clock ticks since boot.
// A recycled PID gets a different token, so we never adopt a stranger.
func procToken(pid int) (token string, alive bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", false
	}
	s := string(b)
	// comm may contain spaces; fields after the last ')' are fixed
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return "", false
	}
	f := strings.Fields(s[i+1:])
	// f[0] is state (field 3); starttime is field 22 -> f[19]
	if len(f) < 20 || f[0] == "Z" {
		return "", false
	}
	return f[19], true
}
