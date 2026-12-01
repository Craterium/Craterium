//go:build !linux

package serverrt

import "errors"

// readProc is not implemented outside Linux: native servers there have no
// usage samples (Docker servers do).
func readProc(int) (procSample, error) {
	return procSample{}, errors.ErrUnsupported
}
