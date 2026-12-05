package serverrt

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

// Lines as real servers print them (Purpur 26.3, Paper 1.21.4, vanilla 1.21.4).
const (
	paper26TPS   = "[17:20:20 INFO]: \x1b[33mTPS from last 5s, 1m, 5m, 15m: \x1b[0m\x1b[92m20.1\x1b[0m, \x1b[92m20.1\x1b[0m, \x1b[92m19.8\x1b[0m, \x1b[92m20.0\x1b[0m"
	paper26Head  = "[17:20:23 INFO]: \x1b[33mServer tick times \x1b[93m(\x1b[37mavg\x1b[93m/\x1b[37mmin\x1b[93m/\x1b[37mmax\x1b[93m)\x1b[33m from last 5s\x1b[37m,\x1b[33m 10s\x1b[37m,\x1b[33m 1m\x1b[93m:\x1b[0m"
	paper26Vals  = "[17:20:23 INFO]: \x1b[33m\u25f4 \x1b[37m\x1b[92m1.9\x1b[37m/\x1b[92m0.8\x1b[37m/\x1b[92m19.4\x1b[93m, \x1b[92m2.1\x1b[37m/\x1b[92m0.8\x1b[37m/\x1b[92m19.4\x1b[93m, \x1b[92m1.7\x1b[37m/\x1b[92m0.7\x1b[37m/\x1b[92m25.0\x1b[0m"
	paperOldTPS  = "[12:00:00 INFO]: TPS from last 1m, 5m, 15m: *20.0, 19.5, 18.25"
	tick26Status = "[17:20:26 INFO]: System chat: The game is running normally"
	tick26Rate   = "[17:20:26 INFO]: System chat: Target tick rate: 20.0 per second."
	tickAvg      = "Average time per tick: 1.0ms (Target: 50.0ms)"
	tick26Pct    = "[17:20:26 INFO]: System chat: Percentiles: P50: 0.8ms P95: 2.1ms P99: 5.4ms. Sample: 100"
	vanillaLag   = "[12:00:00] [Server thread/INFO]: The game is running, but can't keep up with the current tick rate"
	vanillaRate  = "[12:00:00] [Server thread/INFO]: Target tick rate: 20.0 per second."
	vanillaAvg   = "Average time per tick: 80.5ms (Target: 50.0ms)"
	vanillaPct   = "[12:00:00] [Server thread/INFO]: Percentiles: P50: 70.1ms P95: 120.0ms P99: 200.3ms. Sample: 100"
)

func feed(t *testing.T, p *tickProbe, lines ...string) (taken []bool, done bool) {
	t.Helper()
	for _, l := range lines {
		mine, d := p.take(l)
		taken = append(taken, mine)
		done = done || d
	}
	return taken, done
}

func TestPaperProbe(t *testing.T) {
	p := newTickProbe(ProbePaper)
	taken, done := feed(t, p, "[17:20:20 INFO]: <Steve> TPS from last week was great", paper26TPS, "[17:20:21 INFO]: Steve joined the game", paper26Head, paper26Vals)
	if got := fmtBools(taken); got != "f,t,f,t,t" {
		t.Errorf("taken %s", got)
	}
	if !done {
		t.Fatal("probe not done")
	}
	st := p.st
	if len(st.TPS) != 4 || st.TPS[0] != (TPSWindow{"5s", 20.1}) || st.TPS[2] != (TPSWindow{"5m", 19.8}) {
		t.Errorf("tps %+v", st.TPS)
	}
	if len(st.MSPT) != 3 || st.MSPT[0] != (MSPTWindow{"5s", 1.9, 0.8, 19.4}) || st.MSPT[2] != (MSPTWindow{"1m", 1.7, 0.7, 25}) {
		t.Errorf("mspt %+v", st.MSPT)
	}
	if tps, mspt, ok := st.Now(); !ok || tps != 20.1 || mspt != 1.9 {
		t.Errorf("now %v %v %v", tps, mspt, ok)
	}

	// older Paper: no 5s window, a star above 20
	p = newTickProbe(ProbePaper)
	feed(t, p, paperOldTPS)
	if len(p.st.TPS) != 3 || p.st.TPS[0] != (TPSWindow{"1m", 20}) || p.st.TPS[2] != (TPSWindow{"15m", 18.25}) {
		t.Errorf("old tps %+v", p.st.TPS)
	}
}

func fmtBools(b []bool) string {
	var s []string
	for _, v := range b {
		if v {
			s = append(s, "t")
		} else {
			s = append(s, "f")
		}
	}
	return strings.Join(s, ",")
}

func TestTickQueryProbe(t *testing.T) {
	p := newTickProbe(ProbeTick)
	taken, done := feed(t, p, tick26Status, tick26Rate, tickAvg, "[17:20:26 INFO]: Steve left the game", tick26Pct)
	if fmtBools(taken) != "t,t,t,f,t" || !done {
		t.Fatalf("taken %v done %v", taken, done)
	}
	st := p.st
	if st.Status != "normal" || st.Target != 20 || st.AvgMS != 1 || st.P50 != 0.8 || st.P95 != 2.1 || st.P99 != 5.4 {
		t.Errorf("stats %+v", st)
	}
	if tps, mspt, _ := st.Now(); tps != 20 || mspt != 1 {
		t.Errorf("now %v %v", tps, mspt)
	}

	p = newTickProbe(ProbeTick)
	feed(t, p, vanillaLag, vanillaRate, vanillaAvg, vanillaPct)
	if p.st.Status != "lagging" || p.st.AvgMS != 80.5 || p.st.P99 != 200.3 {
		t.Errorf("vanilla %+v", p.st)
	}
	if tps, _, _ := p.st.Now(); tps < 12.4 || tps > 12.5 {
		t.Errorf("tps from 80.5 ms: %v", tps)
	}
}

func TestProbeKindFor(t *testing.T) {
	for _, c := range []struct{ sw, kind, v, want string }{
		{"paper", "server", "1.21.4", ProbePaper},
		{"purpur", "server", "26.3", ProbePaper},
		{"paper", "server", "1.16.5", ProbePaper},
		{"folia", "server", "1.21.4", ""},
		{"vanilla", "server", "1.20.3", ProbeTick},
		{"vanilla", "server", "1.20.2", ""},
		{"fabric", "server", "26.1", ProbeTick},
		{"forge", "server", "1.21.1", ProbeTick},
		{"vanilla", "server", "24w14a", ""},
		{"velocity", "proxy", "3.4.0", ""},
	} {
		if got := ProbeKindFor(c.sw, c.kind, c.v); got != c.want {
			t.Errorf("%s %s %s: %q, want %q", c.sw, c.kind, c.v, got, c.want)
		}
	}
}

func TestLagLine(t *testing.T) {
	for _, l := range []string{
		"[12:00:00 WARN]: Can't keep up! Is the server overloaded? Running 2034ms or 40 ticks behind",
		"[12:00:00] [Server thread/WARN]: Can't keep up! Is the server overloaded? Running 2034ms or 40 ticks behind",
		"\x1b[33m[12:00:00 WARN]: Can't keep up! Is the server overloaded? Running 2034ms or 40 ticks behind\x1b[0m",
	} {
		if ms, ticks, ok := LagLine(l); !ok || ms != 2034 || ticks != 40 {
			t.Errorf("%q: %d %d %v", l, ms, ticks, ok)
		}
	}
	if _, _, ok := LagLine("[12:00:00 INFO]: <Steve> Can't keep up! lol"); ok {
		t.Error("chat counted as lag")
	}
}

// TestProbeHidesAnswer runs Probe against a fake server process: the answer
// is returned and kept out of the console, other lines still show.
func TestProbeHidesAnswer(t *testing.T) {
	m := &Manager{insts: map[string]*instance{}}
	i := m.inst("s1")
	pr, pw := io.Pipe()
	i.mu.Lock()
	i.stdin = pw
	i.kill = func() error { return nil }
	i.mu.Unlock()
	_, events, cancel := m.Subscribe("s1")
	defer cancel()

	go func() {
		sc := bufio.NewScanner(pr)
		for sc.Scan() {
			switch sc.Text() {
			case "tps":
				i.line(paper26TPS)
				i.line("[17:20:21 INFO]: Steve joined the game")
			case "mspt":
				i.line(paper26Head)
				i.line(paper26Vals)
			}
		}
	}()
	st, err := m.Probe(context.Background(), "s1", ProbePaper)
	if err != nil {
		t.Fatal(err)
	}
	if tps, mspt, _ := st.Now(); tps != 20.1 || mspt != 1.9 {
		t.Errorf("stats %+v", st)
	}
	timeout := time.After(time.Second)
	select {
	case ev := <-events:
		if ev.Type != "line" || !strings.Contains(ev.Line, "joined the game") {
			t.Errorf("console got %+v", ev)
		}
	case <-timeout:
		t.Fatal("the unrelated line did not reach the console")
	}
	select {
	case ev := <-events:
		t.Errorf("console got the probe's answer: %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}
	snap, _, c2 := m.Subscribe("s1")
	c2()
	if strings.Contains(strings.Join(snap.History, "\n"), "TPS from last") {
		t.Error("probe answer in the console history")
	}

	// a server that does not answer
	if _, err := m.Probe(context.Background(), "s1", ProbeTick); err != ErrNoAnswer {
		t.Errorf("silent server: %v", err)
	}
	if _, err := m.Probe(context.Background(), "s1", "nope"); err != ErrProbeUnsupported {
		t.Errorf("unknown kind: %v", err)
	}
}
