package serverrt

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Live tick stats: the panel asks a running server how fast it ticks by
// sending a console command and reading the answer. The answer lines are kept
// out of the console (history and subscribers), so a page that shows TPS does
// not flood the console. The server's own log file still has them.

const (
	// ProbePaper sends "tps" and "mspt" (Paper, Purpur and forks).
	ProbePaper = "paper"
	// ProbeTick sends "tick query" (Minecraft 1.20.3 and newer).
	ProbeTick = "tick"
)

// probeTimeout bounds how long a probe waits for its answer. A server that is
// badly lagging answers late; the probe then returns what it has.
const probeTimeout = 3 * time.Second

var (
	// ErrProbeUnsupported: this server has no command that reports tick times.
	ErrProbeUnsupported = errors.New("this server cannot report its tick rate")
	// ErrProbeBusy: another probe of the same server is still waiting.
	ErrProbeBusy = errors.New("a tick probe is already running")
	// ErrNoAnswer: the server did not answer the probe in time.
	ErrNoAnswer = errors.New("the server did not answer in time")
)

// TPSWindow is Paper's TPS over one window ("5s", "1m", "5m", "15m").
type TPSWindow struct {
	Window string  `json:"window"`
	TPS    float64 `json:"tps"`
}

// MSPTWindow is Paper's milliseconds per tick over one window.
type MSPTWindow struct {
	Window string  `json:"window"`
	Avg    float64 `json:"avg"`
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
}

// TickStats is the answer to a probe. Paper fills TPS and MSPT; "tick query"
// fills Status, Target, AvgMS and the percentiles.
type TickStats struct {
	Kind   string       `json:"kind"`
	TPS    []TPSWindow  `json:"tps,omitempty"`
	MSPT   []MSPTWindow `json:"mspt,omitempty"`
	Status string       `json:"status,omitempty"` // normal, lagging, frozen, sprinting, stepping
	Target float64      `json:"target_tps,omitempty"`
	AvgMS  float64      `json:"avg_ms,omitempty"`
	P50    float64      `json:"p50_ms,omitempty"`
	P95    float64      `json:"p95_ms,omitempty"`
	P99    float64      `json:"p99_ms,omitempty"`
}

// Now returns the current TPS and milliseconds per tick: Paper's shortest
// windows, or for "tick query" the average tick time (TPS cannot exceed the
// target rate). ok is false when the answer had neither.
func (s TickStats) Now() (tps, mspt float64, ok bool) {
	switch {
	case len(s.TPS) > 0 && len(s.MSPT) > 0:
		return s.TPS[0].TPS, s.MSPT[0].Avg, true
	case len(s.TPS) > 0:
		return s.TPS[0].TPS, 0, true
	case s.AvgMS > 0:
		target := s.Target
		if target <= 0 {
			target = 20
		}
		tps = min(target, 1000/s.AvgMS)
		if s.Status == "frozen" {
			tps = 0
		}
		return tps, s.AvgMS, true
	}
	return 0, 0, false
}

// ProbeKindFor picks the probe for a server, or "" when there is none (proxies,
// Folia, whose tps is per region, and releases before 1.20.3).
func ProbeKindFor(software, kind, mcVersion string) string {
	if kind == "proxy" || software == "folia" {
		return ""
	}
	if paperFamily[software] {
		return ProbePaper
	}
	if versionAtLeast(mcVersion, 1, 20, 3) {
		return ProbeTick
	}
	return ""
}

// versionAtLeast compares "1.20.4" or "26.1" with major.minor.patch.
// Snapshots and unknown formats count as older.
func versionAtLeast(v string, major, minor, patch int) bool {
	var p [3]int
	parts := strings.SplitN(v, ".", 3)
	for i, s := range parts {
		n, err := strconv.Atoi(s)
		if err != nil {
			return false
		}
		p[i] = n
	}
	if p[0] != major {
		return p[0] > major
	}
	if p[1] != minor {
		return p[1] > minor
	}
	return p[2] >= patch
}

func probeCommands(kind string) []string {
	switch kind {
	case ProbePaper:
		return []string{"tps", "mspt"}
	case ProbeTick:
		return []string{"tick query"}
	}
	return nil
}

// tickProbe collects the answer lines of one probe. take runs with the
// instance's lock held and must stay quick.
type tickProbe struct {
	st       TickStats
	msptHead []string // windows named by the mspt header, waiting for the values line
	done     chan struct{}
	closed   bool
}

func newTickProbe(kind string) *tickProbe {
	return &tickProbe{st: TickStats{Kind: kind}, done: make(chan struct{})}
}

var (
	ansiRe      = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	logPrefixRe = regexp.MustCompile(`^(?:\[[^\]]*\]\s*)+(?:\([^)]*\)\s*)?:?\s*`)
	numRe       = regexp.MustCompile(`\d+(?:\.\d+)?`)
	triRe       = regexp.MustCompile(`(\d+(?:\.\d+)?)/(\d+(?:\.\d+)?)/(\d+(?:\.\d+)?)`)
	pctRe       = regexp.MustCompile(`P50: ([\d.]+)ms P95: ([\d.]+)ms P99: ([\d.]+)ms`)
)

// cleanProbeLine strips colors, the log prefix and 26.x's "System chat: ".
func cleanProbeLine(s string) string {
	s = ansiRe.ReplaceAllString(s, "")
	s = logPrefixRe.ReplaceAllString(strings.TrimSpace(s), "")
	s = strings.TrimPrefix(s, "System chat: ")
	return strings.TrimSpace(s)
}

// windows splits "5s, 1m, 5m, 15m" from a header like "TPS from last 5s, 1m, 5m, 15m:".
func windows(header string) []string {
	_, after, ok := strings.Cut(header, "from last ")
	if !ok {
		return nil
	}
	list, _, _ := strings.Cut(after, ":")
	var out []string
	for _, w := range strings.Split(list, ",") {
		if w = strings.TrimSpace(w); w != "" {
			out = append(out, w)
		}
	}
	return out
}

func atof(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// take reports whether line answers the probe (and is kept from the console)
// and whether the answer is complete.
func (p *tickProbe) take(raw string) (mine, done bool) {
	l := cleanProbeLine(raw)
	switch p.st.Kind {
	case ProbePaper:
		switch {
		case strings.HasPrefix(l, "TPS from last "):
			head, vals, _ := strings.Cut(l, ": ")
			names := windows(head + ":")
			for i, n := range numRe.FindAllString(vals, -1) {
				w := ""
				if i < len(names) {
					w = names[i]
				}
				p.st.TPS = append(p.st.TPS, TPSWindow{Window: w, TPS: atof(n)})
			}
			return true, p.st.MSPT != nil
		case strings.HasPrefix(l, "Server tick times"):
			p.msptHead = windows(l)
			if p.msptHead == nil {
				p.msptHead = []string{}
			}
			return true, false
		case p.msptHead != nil && p.st.MSPT == nil && triRe.MatchString(l):
			for i, m := range triRe.FindAllStringSubmatch(l, -1) {
				w := ""
				if i < len(p.msptHead) {
					w = p.msptHead[i]
				}
				p.st.MSPT = append(p.st.MSPT, MSPTWindow{Window: w, Avg: atof(m[1]), Min: atof(m[2]), Max: atof(m[3])})
			}
			return true, p.st.TPS != nil
		}
	case ProbeTick:
		switch {
		case strings.HasPrefix(l, "The game is "):
			switch {
			case strings.Contains(l, "normally"):
				p.st.Status = "normal"
			case strings.Contains(l, "can't keep up"):
				p.st.Status = "lagging"
			case strings.Contains(l, "frozen"):
				p.st.Status = "frozen"
			case strings.Contains(l, "sprinting"):
				p.st.Status = "sprinting"
			case strings.Contains(l, "stepping"):
				p.st.Status = "stepping"
			}
			return true, false
		case strings.HasPrefix(l, "Target tick rate:"):
			if n := numRe.FindString(l); n != "" {
				p.st.Target = atof(n)
			}
			return true, false
		case strings.HasPrefix(l, "Average time per tick:"):
			if n := numRe.FindString(l); n != "" {
				p.st.AvgMS = atof(n)
			}
			return true, false
		case strings.HasPrefix(l, "Percentiles:"):
			if m := pctRe.FindStringSubmatch(l); m != nil {
				p.st.P50, p.st.P95, p.st.P99 = atof(m[1]), atof(m[2]), atof(m[3])
			}
			return true, true
		}
	}
	return false, false
}

func (p *tickProbe) finish() {
	if !p.closed {
		p.closed = true
		close(p.done)
	}
}

// Probe asks a running server for its tick stats (see ProbeKindFor). The
// command and its answer do not show in the console.
func (m *Manager) Probe(ctx context.Context, id, kind string) (TickStats, error) {
	cmds := probeCommands(kind)
	if cmds == nil {
		return TickStats{}, ErrProbeUnsupported
	}
	i := m.inst(id)
	i.mu.Lock()
	switch {
	case i.kill == nil:
		i.mu.Unlock()
		return TickStats{}, ErrNotRunning
	case i.stdin == nil:
		i.mu.Unlock()
		return TickStats{}, errors.New("this server cannot receive commands until it is restarted")
	case i.probe != nil:
		i.mu.Unlock()
		return TickStats{}, ErrProbeBusy
	}
	p := newTickProbe(kind)
	i.probe = p
	stdin := i.stdin
	i.mu.Unlock()
	defer func() {
		i.mu.Lock()
		if i.probe == p {
			i.probe = nil
		}
		i.mu.Unlock()
	}()
	for _, c := range cmds {
		if _, err := fmt.Fprint(stdin, c+"\n"); err != nil {
			return TickStats{}, err
		}
	}
	t := time.NewTimer(probeTimeout)
	defer t.Stop()
	select {
	case <-p.done:
	case <-t.C:
	case <-ctx.Done():
	}
	i.mu.Lock()
	st := p.st
	i.mu.Unlock()
	if _, _, ok := st.Now(); !ok {
		return st, ErrNoAnswer
	}
	return st, nil
}

// ---- lag lines ----

var lagRe = regexp.MustCompile(`Can't keep up! Is the server overloaded\? Running (\d+)ms or (\d+) ticks behind`)

// LagLine reports a server's "Can't keep up!" warning: how far behind it
// fell. Vanilla and its forks print it when a tick run is over 2 s late, at
// most every 15 s.
func LagLine(line string) (behindMS, ticks int, ok bool) {
	m := lagRe.FindStringSubmatch(ansiRe.ReplaceAllString(line, ""))
	if m == nil {
		return 0, 0, false
	}
	behindMS, _ = strconv.Atoi(m[1])
	ticks, _ = strconv.Atoi(m[2])
	return behindMS, ticks, true
}
