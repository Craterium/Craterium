package hostinfo

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/pkg/protocol"
)

var javaVersionRe = regexp.MustCompile(`version "([^"]+)"`)

// javaCandidates lists java binaries in the usual install locations. Hosts often
// have several JDKs (old Minecraft versions need 8, new ones 21 or 25), so the
// one on PATH is not enough.
func javaCandidates() []string {
	exe := "java"
	if runtime.GOOS == "windows" {
		exe = "java.exe"
	}
	var out []string
	if p, err := exec.LookPath("java"); err == nil {
		out = append(out, p)
	}
	if h := os.Getenv("JAVA_HOME"); h != "" {
		out = append(out, filepath.Join(h, "bin", exe))
	}
	var globs []string
	switch runtime.GOOS {
	case "windows":
		for _, env := range []string{"ProgramFiles", "ProgramW6432"} {
			if pf := os.Getenv(env); pf != "" {
				for _, vendor := range []string{"Eclipse Adoptium", "Java", "Microsoft", "Zulu", "Amazon Corretto", "BellSoft"} {
					globs = append(globs, filepath.Join(pf, vendor, "*", "bin", exe))
				}
			}
		}
	case "darwin":
		globs = append(globs, "/Library/Java/JavaVirtualMachines/*/Contents/Home/bin/java")
	default:
		globs = append(globs, "/usr/lib/jvm/*/bin/java", "/usr/java/*/bin/java", "/opt/*/bin/java", "/opt/java/*/bin/java")
	}
	if home, err := os.UserHomeDir(); err == nil {
		globs = append(globs, filepath.Join(home, ".sdkman", "candidates", "java", "*", "bin", exe),
			filepath.Join(home, ".jdks", "*", "bin", exe))
	}
	for _, g := range globs {
		m, _ := filepath.Glob(g)
		out = append(out, m...)
	}
	return out
}

func javaRuntimes(ctx context.Context) []protocol.JavaRuntime {
	seen := map[string]bool{}
	var paths []string
	for _, p := range javaCandidates() {
		real, err := filepath.EvalSymlinks(p)
		if err != nil || seen[real] {
			continue
		}
		if fi, err := os.Stat(real); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		seen[real] = true
		paths = append(paths, p)
	}

	out := make([]protocol.JavaRuntime, len(paths))
	ok := make([]bool, len(paths))
	var wg sync.WaitGroup
	for i, p := range paths {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i], ok[i] = probeJava(ctx, p)
		}()
	}
	wg.Wait()

	var res []protocol.JavaRuntime
	for i := range out {
		if ok[i] {
			res = append(res, out[i])
		}
	}
	sort.SliceStable(res, func(a, b int) bool { return res[a].Major > res[b].Major })
	return res
}

func probeJava(ctx context.Context, path string) (protocol.JavaRuntime, bool) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-version")
	// JAVA_TOOL_OPTIONS makes java print "Picked up ..." first; keep the output clean
	cmd.Env = append(os.Environ(), "JAVA_TOOL_OPTIONS=", "_JAVA_OPTIONS=", "JDK_JAVA_OPTIONS=")
	b, err := cmd.CombinedOutput() // java -version writes to stderr
	if err != nil {
		return protocol.JavaRuntime{}, false
	}
	return parseJavaVersion(path, string(b))
}

func parseJavaVersion(path, out string) (protocol.JavaRuntime, bool) {
	var vendor, v string
	for _, line := range strings.Split(out, "\n") {
		if m := javaVersionRe.FindStringSubmatch(line); m != nil {
			v, vendor = m[1], strings.TrimSpace(line)
			break
		}
	}
	if v == "" {
		return protocol.JavaRuntime{}, false
	}
	major := v
	if strings.HasPrefix(v, "1.") {
		major = strings.SplitN(v, ".", 3)[1] // 1.8.0_402 -> 8
	} else if i := strings.IndexAny(v, ".+-"); i > 0 {
		major = v[:i]
	}
	n, err := strconv.Atoi(major)
	if err != nil || n <= 0 {
		return protocol.JavaRuntime{}, false
	}
	return protocol.JavaRuntime{Path: path, Version: v, Major: n, Vendor: vendor}, true
}
