// Package hostinfo describes the machine the panel runs on, so the panel host can
// act as a node ("local") without a separate agent.
package hostinfo

import (
	"context"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/protocol"
)

// Usage is one resource sample.
type Usage struct {
	CPU       float64 // percent of all cores, 0-100
	MemUsed   uint64
	MemTotal  uint64
	DiskUsed  uint64
	DiskTotal uint64
}

// Describe returns static facts about this machine. dataDir is used for disk size.
func Describe(ctx context.Context, version, dataDir string) protocol.AgentHello {
	host, _ := os.Hostname()
	h := protocol.AgentHello{
		Protocol:     protocol.Version,
		AgentVersion: version + " (built-in)",
		Hostname:     host,
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		CPUs:         runtime.NumCPU(),
		Docker:       dockerInfo(ctx),
		Java:         javaRuntimes(ctx),
	}
	if _, total, err := memory(); err == nil {
		h.MemoryBytes = total
	}
	if _, total, err := disk(dataDir); err == nil {
		h.DiskBytes = total
	}
	return h
}

// Sampler measures CPU between calls, so the first Sample after New reports 0 CPU.
type Sampler struct {
	dataDir        string
	lastIdle, last uint64
}

func NewSampler(dataDir string) *Sampler {
	s := &Sampler{dataDir: dataDir}
	s.lastIdle, s.last, _ = cpuTimes()
	return s
}

func (s *Sampler) Sample() Usage {
	var u Usage
	if idle, total, err := cpuTimes(); err == nil && total > s.last {
		dIdle, dTotal := float64(idle-s.lastIdle), float64(total-s.last)
		u.CPU = max(0, min(100, 100*(1-dIdle/dTotal)))
		s.lastIdle, s.last = idle, total
	}
	u.MemUsed, u.MemTotal, _ = memory()
	u.DiskUsed, u.DiskTotal, _ = disk(s.dataDir)
	return u
}

func dockerInfo(ctx context.Context) protocol.DockerInfo {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}").Output()
	if err != nil {
		return protocol.DockerInfo{}
	}
	return protocol.DockerInfo{Available: true, Version: strings.TrimSpace(string(out))}
}

var javaVersionRe = regexp.MustCompile(`version "([^"]+)"`)

func javaRuntimes(ctx context.Context) []protocol.JavaRuntime {
	path, err := exec.LookPath("java")
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// java -version writes to stderr
	out, err := exec.CommandContext(ctx, path, "-version").CombinedOutput()
	if err != nil {
		return nil
	}
	m := javaVersionRe.FindSubmatch(out)
	if m == nil {
		return nil
	}
	v := string(m[1])
	major := v
	if strings.HasPrefix(v, "1.") {
		major = strings.SplitN(v, ".", 3)[1] // 1.8.0_402 -> 8
	} else if i := strings.IndexAny(v, ".+-"); i > 0 {
		major = v[:i]
	}
	n, _ := strconv.Atoi(major)
	vendor := ""
	if line, _, ok := strings.Cut(string(out), "\n"); ok {
		vendor = strings.TrimSpace(line)
	}
	return []protocol.JavaRuntime{{Path: path, Version: v, Major: n, Vendor: vendor}}
}
