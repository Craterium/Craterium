//go:build !linux

package serverrt

import "errors"

// Sockets are read from /proc, which only Linux has.
func netnsPorts(int) ([]Listener, error) { return nil, errors.ErrUnsupported }
