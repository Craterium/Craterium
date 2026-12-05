package quota

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// FSInfo describes the file system that holds the servers' folders, for the
// note on hard enforcement in the settings. Craterium does not set up
// project quotas itself (that needs root, a file system that supports them
// and a mount option); it only reports whether they could be used.
type FSInfo struct {
	// Type is the file system ("xfs", "ext4", ...), "" when unknown.
	Type string `json:"type"`
	// Mount is the mount point that holds the folder.
	Mount string `json:"mount,omitempty"`
	// ProjectQuota: mounted with project quotas on (prjquota/pquota), so
	// hard per-folder limits could be set up with xfs_quota or setquota.
	ProjectQuota bool `json:"project_quota"`
	// Capable: the file system type supports project quotas at all.
	Capable bool `json:"capable"`
}

// DetectFS reads /proc/self/mountinfo (Linux) for the mount holding dir.
// Elsewhere, or when it cannot tell, Type is "".
func DetectFS(dir string) FSInfo {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return FSInfo{}
	}
	defer f.Close()
	abs, err := filepath.Abs(dir)
	if err != nil {
		return FSInfo{}
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	return parseMountinfo(f, abs)
}

// parseMountinfo picks the longest mount point that contains path. Format
// (proc(5)): id parent major:minor root mountpoint options [optional...] -
// fstype source superoptions.
func parseMountinfo(r io.Reader, path string) FSInfo {
	var best FSInfo
	bestLen := -1
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		left, right, ok := strings.Cut(sc.Text(), " - ")
		if !ok {
			continue
		}
		lf, rf := strings.Fields(left), strings.Fields(right)
		if len(lf) < 6 || len(rf) < 1 {
			continue
		}
		mount := unescapeMount(lf[4])
		if !within(path, mount) || len(mount) <= bestLen {
			continue
		}
		bestLen = len(mount)
		opts := lf[5]
		if len(rf) >= 3 {
			opts += "," + rf[2]
		}
		best = FSInfo{Type: rf[0], Mount: mount}
		best.Capable = best.Type == "xfs" || best.Type == "ext4"
		for _, o := range strings.Split(opts, ",") {
			switch o {
			case "prjquota", "pquota", "pqnoenforce", "prjjquota":
				best.ProjectQuota = best.Capable
			}
		}
	}
	return best
}

func within(path, mount string) bool {
	if mount == "/" {
		return strings.HasPrefix(path, "/")
	}
	return path == mount || strings.HasPrefix(path, mount+"/")
}

// unescapeMount undoes the octal escapes of mountinfo (\040 for a space).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && isOctal(s[i+1]) && isOctal(s[i+2]) && isOctal(s[i+3]) {
			b.WriteByte((s[i+1]-'0')<<6 | (s[i+2]-'0')<<3 | (s[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOctal(c byte) bool { return c >= '0' && c <= '7' }
