package serverrt

import (
	"errors"
	"io/fs"
)

var errNoOwners = errors.New("the Docker runtime needs a Linux or macOS node")

func owner(string) (int, int, error)   { return 0, 0, errNoOwners }
func chownTree(string, int, int) error { return errNoOwners }

func singleLink(fs.FileInfo) bool { return true }
