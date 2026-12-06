package serverrt

import (
	"os"
	"strconv"
	"strings"
)

// netnsPorts are the sockets in the network namespace of pid (a container's
// init process: the namespace holds only the server's sockets).
func netnsPorts(pid int) ([]Listener, error) {
	dir := "/proc/" + strconv.Itoa(pid) + "/net/"
	var ls []Listener
	read := 0
	for _, f := range []string{"tcp", "tcp6", "udp", "udp6"} {
		b, err := os.ReadFile(dir + f)
		if err != nil {
			continue // no IPv6
		}
		read++
		ls = append(ls, parseProcNet(b, strings.TrimSuffix(f, "6"))...)
	}
	if read == 0 {
		return nil, os.ErrNotExist
	}
	return mergeListeners(ls), nil
}
