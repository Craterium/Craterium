//go:build !linux && !windows

package hostinfo

import "errors"

var errUnsupported = errors.New("not supported on this OS yet")

func cpuTimes() (idle, total uint64, err error) { return 0, 0, errUnsupported }
func memory() (used, total uint64, err error)   { return 0, 0, errUnsupported }
func disk(string) (used, total uint64, err error) {
	return 0, 0, errUnsupported
}
