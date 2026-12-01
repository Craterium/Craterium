package serverrt

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Usage is one resource sample of a running server, taken on its node.
type Usage struct {
	ID string `json:"id"`
	// CPU is the average since the previous sample in percent of one core,
	// like top: 250 means two and a half cores were busy.
	CPU float64 `json:"cpu"`
	// MemUsed is in bytes: the process's resident memory (native) or the
	// container's memory without the page cache it could drop (Docker).
	MemUsed uint64 `json:"mem_used"`
	// MemLimit is in bytes: the container's limit (Docker) or the Java heap
	// size, -Xmx (native, which has no hard limit). 0 when unknown.
	MemLimit uint64 `json:"mem_limit"`
}

// cpuMark is the previous CPU reading of a server, for the next average.
type cpuMark struct {
	key string        // the process (pid and start time) or container it belongs to
	cpu time.Duration // CPU time used so far
	at  time.Time
}

// usageTarget is what SampleUsage measures for one running server.
type usageTarget struct {
	id, container string
	pid, heapMB   int
}

// statsConcurrency bounds the Docker stats requests in flight.
const statsConcurrency = 4

// SampleUsage measures CPU and memory of every running server on this node.
// CPU is averaged since the previous call, so a server is listed from the
// second call after it started on; call it at a steady interval (the panel
// uses 10 seconds). Native servers are read from /proc (Linux only; on other
// systems they are left out), Docker servers with one one-shot stats request
// per container, a few at a time. Servers that cannot be measured right now
// are left out; the result is never nil.
func (m *Manager) SampleUsage(ctx context.Context) []Usage {
	var targets []usageTarget
	m.mu.Lock()
	for _, i := range m.insts {
		i.mu.Lock()
		if i.kill != nil && (i.pid > 0 || i.container != "") {
			targets = append(targets, usageTarget{id: i.id, container: i.container, pid: i.pid, heapMB: i.heapMB})
		}
		i.mu.Unlock()
	}
	dc := m.docker
	m.mu.Unlock()

	type reading struct {
		t        usageTarget
		key      string
		cpu      time.Duration
		at       time.Time
		mem, lim uint64
		ok       bool
	}
	out := make([]reading, len(targets))
	var wg sync.WaitGroup
	sem := make(chan struct{}, statsConcurrency)
	for n, t := range targets {
		r := &out[n]
		r.t = t
		if t.container == "" {
			p, err := readProc(t.pid)
			if err != nil {
				continue
			}
			r.key = "pid:" + strconv.Itoa(t.pid) + ":" + strconv.FormatUint(p.start, 10)
			r.cpu, r.mem, r.at, r.ok = p.cpu, p.rss, time.Now(), true
			r.lim = uint64(t.heapMB) << 20
			continue
		}
		if dc == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			st, err := dc.Stats(sctx, t.container)
			if err != nil {
				return
			}
			r.key = "ctr:" + t.container
			r.cpu = time.Duration(st.CPUStats.CPUUsage.TotalUsage)
			r.mem, r.lim = st.MemUsed(), st.MemoryStats.Limit
			r.at = st.Read
			if r.at.IsZero() {
				r.at = time.Now()
			}
			r.ok = true
		}()
	}
	wg.Wait()

	m.usageMu.Lock()
	defer m.usageMu.Unlock()
	prev := m.usagePrev
	m.usagePrev = make(map[string]cpuMark, len(out))
	res := []Usage{}
	for _, r := range out {
		if !r.ok {
			continue
		}
		m.usagePrev[r.t.id] = cpuMark{key: r.key, cpu: r.cpu, at: r.at}
		p, seen := prev[r.t.id]
		if !seen || p.key != r.key {
			continue
		}
		res = append(res, Usage{ID: r.t.id, CPU: cpuPercent(p, r.cpu, r.at), MemUsed: r.mem, MemLimit: r.lim})
	}
	return res
}

// cpuPercent is the CPU used between two readings, in percent of one core.
func cpuPercent(prev cpuMark, cpu time.Duration, at time.Time) float64 {
	wall := at.Sub(prev.at)
	if wall <= 0 || cpu < prev.cpu {
		return 0
	}
	return float64(cpu-prev.cpu) / float64(wall) * 100
}

// procSample is what /proc tells about a process.
type procSample struct {
	cpu   time.Duration // user + system time
	start uint64        // start time in clock ticks since boot: tells a recycled pid apart
	rss   uint64        // resident memory in bytes
}

var errProcFormat = errors.New("unexpected /proc format")

// userHZ is the unit of the times in /proc/<pid>/stat. The kernel reports
// them in USER_HZ, which is 100 on every Linux architecture Go supports.
const userHZ = 100

// parseProcStat reads utime, stime and starttime from /proc/<pid>/stat.
func parseProcStat(s string) (cpu time.Duration, start uint64, err error) {
	// comm (field 2) may hold spaces and parentheses; the fields after the
	// last ')' are fixed: state is field 3, utime 14, stime 15, starttime 22
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, 0, errProcFormat
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return 0, 0, errProcFormat
	}
	ut, err1 := strconv.ParseUint(f[11], 10, 64)
	st, err2 := strconv.ParseUint(f[12], 10, 64)
	start, err3 := strconv.ParseUint(f[19], 10, 64)
	if err := errors.Join(err1, err2, err3); err != nil {
		return 0, 0, errProcFormat
	}
	return time.Duration(ut+st) * time.Second / userHZ, start, nil
}

// parseProcStatm reads the resident set size in pages from /proc/<pid>/statm.
func parseProcStatm(s string) (pages uint64, err error) {
	f := strings.Fields(s)
	if len(f) < 2 {
		return 0, errProcFormat
	}
	pages, err = strconv.ParseUint(f[1], 10, 64)
	if err != nil {
		return 0, errProcFormat
	}
	return pages, nil
}
