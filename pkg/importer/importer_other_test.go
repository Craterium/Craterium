//go:build !(linux || darwin || freebsd)

package importer

import "testing"

func mkfifo(t *testing.T, p string) {}
