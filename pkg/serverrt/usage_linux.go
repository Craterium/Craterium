package serverrt

import (
	"os"
	"strconv"
)

var pageSize = uint64(os.Getpagesize())

// readProc measures a native server's process from /proc.
func readProc(pid int) (procSample, error) {
	dir := "/proc/" + strconv.Itoa(pid)
	b, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return procSample{}, err
	}
	cpu, start, err := parseProcStat(string(b))
	if err != nil {
		return procSample{}, err
	}
	b, err = os.ReadFile(dir + "/statm")
	if err != nil {
		return procSample{}, err
	}
	pages, err := parseProcStatm(string(b))
	if err != nil {
		return procSample{}, err
	}
	return procSample{cpu: cpu, start: start, rss: pages * pageSize}, nil
}
