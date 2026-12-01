package httpapi

import (
	"context"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/store"
)

type fakeLive map[string]store.ServerSample

func (f fakeLive) Latest(id string) (store.ServerSample, bool) {
	s, ok := f[id]
	return s, ok
}

type metricsAnswer struct {
	Range, Resolution string
	Step              int64
	Points            []store.ServerMetric
	Latest            *store.ServerSample
}

func TestServerMetricsAPI(t *testing.T) {
	fp := newFilesPanel(t)
	ctx := context.Background()
	base := "/api/v1/servers/" + fp.id + "/metrics"

	// 3 minutes of samples ending now, players only in the last minute
	now := time.Now().Unix()
	var samples []store.ServerSample
	for n := range 18 {
		cpu, mem, lim := float64(n), int64(500<<20), int64(1024<<20)
		s := store.ServerSample{ServerID: fp.id, At: now - 170 + int64(n)*10, CPU: &cpu, MemUsed: &mem, MemLimit: &lim}
		if n >= 12 {
			p := int64(3)
			s.Players = &p
		}
		samples = append(samples, s)
	}
	if err := fp.st.AddServerSamples(ctx, samples); err != nil {
		t.Fatal(err)
	}
	if err := fp.st.RollupServerMetrics(ctx, time.Unix(now-3600, 0)); err != nil {
		t.Fatal(err)
	}

	// viewers read metrics like other server reads
	var a metricsAnswer
	if c := fp.viewer.do("GET", base+"?range=1h", nil, &a); c != 200 {
		t.Fatalf("1h: %d", c)
	}
	if a.Range != "1h" || a.Resolution != "raw" || a.Step != 10 || len(a.Points) != 18 || a.Latest != nil {
		t.Fatalf("1h: %+v", a)
	}
	if a.Points[0].Players != nil || *a.Points[17].Players != 3 || *a.Points[17].CPU != 17 || *a.Points[0].MemLimit != 1024<<20 {
		t.Fatalf("1h points: %+v %+v", a.Points[0], a.Points[17])
	}

	for rg, want := range map[string]struct {
		res  string
		step int64
	}{"24h": {"raw", 120}, "7d": {"1m", 900}, "30d": {"1h", 3600}, "1y": {"1h", 43200}, "bogus": {"raw", 10}} {
		a = metricsAnswer{}
		if c := fp.viewer.do("GET", base+"?range="+rg, nil, &a); c != 200 {
			t.Fatalf("%s: %d", rg, c)
		}
		if a.Resolution != want.res || a.Step != want.step || len(a.Points) == 0 {
			t.Errorf("%s: %s/%d with %d points", rg, a.Resolution, a.Step, len(a.Points))
		}
		if len(a.Points) > 0 && (a.Points[len(a.Points)-1].PlayersMax == nil || *a.Points[len(a.Points)-1].PlayersMax != 3) {
			t.Errorf("%s: no player peak in %+v", rg, a.Points[len(a.Points)-1])
		}
	}

	// the live sample comes from the collector
	cpu := 42.0
	fp.srv.SetServerMetrics(fakeLive{fp.id: {ServerID: fp.id, At: now, CPU: &cpu}})
	a = metricsAnswer{}
	if c := fp.viewer.do("GET", base+"?range=now", nil, &a); c != 200 || a.Latest == nil || *a.Latest.CPU != 42 || a.Points != nil {
		t.Fatalf("now: %d %+v", c, a)
	}

	if c := fp.viewer.do("GET", "/api/v1/servers/nope/metrics", nil, nil); c != 404 {
		t.Errorf("unknown server: %d", c)
	}
	anon := newClientLike(fp.viewer)
	if c := anon.do("GET", base, nil, nil); c != 401 {
		t.Errorf("signed out: %d", c)
	}
}
