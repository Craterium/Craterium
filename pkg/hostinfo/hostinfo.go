// Package hostinfo describes the machine the panel runs on, so the panel host can
// act as a node ("local") without a separate agent.
package hostinfo

import (
	"context"
	"os"
	"runtime"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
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
		AgentVersion: version,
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

// DockerSocket is the Docker Engine socket to probe ("" = DOCKER_HOST or the default).
var DockerSocket string

func dockerInfo(ctx context.Context) protocol.DockerInfo {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	v, err := dockerapi.New(dockerapi.SocketPath(DockerSocket)).Version(ctx)
	if err != nil {
		return protocol.DockerInfo{}
	}
	return protocol.DockerInfo{Available: true, Version: v.Version}
}

// FreeSpace returns the bytes available on the file system holding path, and
// its size.
func FreeSpace(path string) (free, total uint64, err error) {
	used, total, err := disk(path)
	if err != nil {
		return 0, 0, err
	}
	return total - used, total, nil
}

// FreeMemory is the RAM programs can still get without swapping, in bytes.
func FreeMemory() (uint64, error) {
	used, total, err := memory()
	if err != nil {
		return 0, err
	}
	return total - min(used, total), nil
}
