package importer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// systemDirs are never import sources: the OS, kernel interfaces and devices.
var systemDirs = []string{
	"/proc", "/sys", "/dev", "/etc", "/boot", "/run", "/var/run", "/bin", "/sbin", "/usr",
	"/lib", "/lib32", "/lib64", "/libx32", "/var/lib", "/var/log", "/var/cache", "/var/spool", "/snap",
	"/System", "/Library", "/private/etc", "/private/var/run",
}

// allowedUnderSystem are folders inside systemDirs that may hold servers:
// Docker named volumes (Crafty's compose volumes, for one).
var allowedUnderSystem = []string{"/var/lib/docker/volumes", "/var/lib/pterodactyl/volumes", "/var/lib/minecraft"}

// ErrRefused is wrapped by every refusal of CheckSource.
var ErrRefused = errors.New("refused")

// within reports whether p is base or inside it (both clean and absolute).
func within(p, base string) bool {
	if p == base {
		return true
	}
	return strings.HasPrefix(p, strings.TrimSuffix(base, string(filepath.Separator))+string(filepath.Separator))
}

// CheckSource resolves a folder the admin typed and refuses what must never be
// read: the root, system folders and anything overlapping the panel's own
// data (its database, other servers, backups). It returns the real path with
// symlinks resolved, so later checks and reads see what the kernel sees.
func CheckSource(p string, panelDirs []string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" || strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("%w: enter a folder", ErrRefused)
	}
	if strings.HasPrefix(p, "~/") || p == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[1:])
		}
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("%w: enter an absolute path, e.g. /crafty/servers/<id>", ErrRefused)
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(p))
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("%s does not exist on the panel host%s", p, containerHint())
	} else if err != nil {
		return "", err
	}
	real, err = filepath.Abs(real)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(real)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("%w: %s is not a folder", ErrRefused, p)
	}
	if err := refusePath(real, panelDirs); err != nil {
		return "", err
	}
	return real, nil
}

func refusePath(real string, panelDirs []string) error {
	if real == filepath.VolumeName(real)+string(filepath.Separator) {
		return fmt.Errorf("%w: not the whole disk; pick the server's own folder", ErrRefused)
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.Clean(home) == real {
		return fmt.Errorf("%w: not a whole home folder; pick the server's own folder", ErrRefused)
	}
	if runtime.GOOS != "windows" {
		allowed := false
		for _, a := range allowedUnderSystem {
			if within(real, a) && real != a {
				allowed = true
			}
		}
		for _, s := range systemDirs {
			if within(real, s) && !allowed {
				return fmt.Errorf("%w: %s is a system folder", ErrRefused, real)
			}
		}
	} else if win := os.Getenv("SystemRoot"); win != "" && within(strings.ToLower(real), strings.ToLower(filepath.Clean(win))) {
		return fmt.Errorf("%w: %s is a system folder", ErrRefused, real)
	}
	for _, d := range panelDirs {
		if d == "" {
			continue
		}
		d, err := filepath.Abs(d)
		if err != nil {
			continue
		}
		if r, err := filepath.EvalSymlinks(d); err == nil {
			d = r
		}
		if within(real, d) || within(d, real) {
			return fmt.Errorf("%w: %s holds the panel's own data", ErrRefused, real)
		}
	}
	return nil
}

// InContainer reports whether the panel runs in a container, where folders of
// the host are only visible when they are mounted in.
func InContainer() bool {
	for _, f := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(f); err == nil {
			return true
		}
	}
	return false
}

func containerHint() string {
	if InContainer() {
		return ". The panel runs in a container and only sees folders mounted into it: re-run install.sh with --import-dir <folder>, or add the folder as a read-only volume in docker-compose.yml"
	}
	return ""
}

// ImportDirs are the folders install.sh mounted for imports
// (CRATERIUM_IMPORT_DIRS, separated by the OS's list separator).
func ImportDirs() []string {
	var out []string
	for _, d := range filepath.SplitList(os.Getenv("CRATERIUM_IMPORT_DIRS")) {
		if d = strings.TrimSpace(d); filepath.IsAbs(d) {
			out = append(out, filepath.Clean(d))
		}
	}
	return out
}
