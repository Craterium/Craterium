package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func testStoreWithServer(t *testing.T) (*Store, string) {
	t.Helper()
	ctx := context.Background()
	st, err := OpenSQLite(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	node, err := st.EnsureLocalNode(ctx, "local", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	v := &Server{NodeID: node.ID, Name: "Survival", Runtime: "native", Software: "vanilla", Kind: "server", MCVersion: "1.21.10", MemoryMB: 1024, Port: 30001}
	if err := st.CreateServer(ctx, v, ""); err != nil {
		t.Fatal(err)
	}
	return st, v.ID
}

func ptr[T any](v T) *T { return &v }

func TestServerMetricsRollupAndRetention(t *testing.T) {
	ctx := context.Background()
	st, id := testStoreWithServer(t)

	// 3 minutes of 10 s samples starting at a round hour; cpu rises by 1 per
	// sample, players by one per minute; the first minute has no usage
	// (an old agent), so only players are known there
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC).Unix()
	var samples []ServerSample
	for n := range 18 {
		s := ServerSample{ServerID: id, At: base + int64(n)*10, Players: ptr(int64(n / 6))}
		if n >= 6 {
			s.CPU, s.MemUsed, s.MemLimit = ptr(float64(n)), ptr(int64(1000+n)), ptr(int64(4096))
		}
		samples = append(samples, s)
	}
	// unknown servers (deleted meanwhile) are skipped, not fatal
	samples = append(samples, ServerSample{ServerID: "gone", At: base})
	if err := st.AddServerSamples(ctx, samples); err != nil {
		t.Fatal(err)
	}
	// a second write of the same instant is ignored
	if err := st.AddServerSamples(ctx, samples[:1]); err != nil {
		t.Fatal(err)
	}

	raw, err := st.ServerMetrics(ctx, id, ResRaw, time.Unix(base, 0), 10)
	if err != nil || len(raw) != 18 {
		t.Fatalf("raw: %d %v", len(raw), err)
	}
	if raw[0].CPU != nil || raw[0].Players == nil || *raw[0].Players != 0 || *raw[17].CPU != 17 {
		t.Fatalf("raw values: %+v %+v", raw[0], raw[17])
	}

	if err := st.RollupServerMetrics(ctx, time.Unix(base+5*60, 0).Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	m, err := st.ServerMetrics(ctx, id, Res1m, time.Unix(base, 0), 60)
	if err != nil || len(m) != 3 {
		t.Fatalf("1m: %d %v", len(m), err)
	}
	if m[0].CPU != nil || m[0].MemUsed != nil || *m[0].PlayersMax != 0 {
		t.Fatalf("first minute: %+v", m[0])
	}
	// minute 2: cpu 6..11 -> avg 8.5, max 11; mem 1006..1011
	if *m[1].CPU != 8.5 || *m[1].CPUMax != 11 || *m[1].MemUsed != 1008 || *m[1].MemMax != 1011 || *m[1].MemLimit != 4096 || *m[1].Players != 1 {
		t.Fatalf("second minute: cpu %v max %v mem %v/%v limit %v players %v", *m[1].CPU, *m[1].CPUMax, *m[1].MemUsed, *m[1].MemMax, *m[1].MemLimit, *m[1].Players)
	}

	h, err := st.ServerMetrics(ctx, id, Res1h, time.Unix(base, 0), 3600)
	if err != nil || len(h) != 1 {
		t.Fatalf("1h: %d %v", len(h), err)
	}
	// average of the two measured minutes (8.5 and 14.5), peaks over all
	if *h[0].CPU != 11.5 || *h[0].CPUMax != 17 || *h[0].PlayersMax != 2 || *h[0].Players != 1 {
		t.Fatalf("hour: cpu %v max %v players %v max %v", *h[0].CPU, *h[0].CPUMax, *h[0].Players, *h[0].PlayersMax)
	}

	// more samples in the same minute: a later rollup updates the bucket
	if err := st.AddServerSamples(ctx, []ServerSample{{ServerID: id, At: base + 175, CPU: ptr(100.0), Players: ptr(int64(9))}}); err != nil {
		t.Fatal(err)
	}
	if err := st.RollupServerMetrics(ctx, time.Unix(base+175, 0)); err != nil {
		t.Fatal(err)
	}
	m, _ = st.ServerMetrics(ctx, id, Res1m, time.Unix(base, 0), 60)
	h, _ = st.ServerMetrics(ctx, id, Res1h, time.Unix(base, 0), 3600)
	if *m[2].CPUMax != 100 || *m[2].PlayersMax != 9 || *h[0].PlayersMax != 9 || *h[0].CPUMax != 100 {
		t.Fatalf("after update: %v %v %v %v", *m[2].CPUMax, *m[2].PlayersMax, *h[0].PlayersMax, *h[0].CPUMax)
	}

	// coarser steps merge buckets
	if two, _ := st.ServerMetrics(ctx, id, ResRaw, time.Unix(base, 0), 120); len(two) != 2 {
		t.Fatalf("2 min buckets: %d", len(two))
	}
	if _, err := st.ServerMetrics(ctx, id, "5m", time.Unix(base, 0), 60); err == nil {
		t.Fatal("unknown resolution accepted")
	}

	// retention: raw after 24 h, 1 min after 7 d, 1 h after a year
	count := func(res string) int {
		l, err := st.ServerMetrics(ctx, id, res, time.Unix(0, 0), 1)
		if err != nil {
			t.Fatal(err)
		}
		return len(l)
	}
	start := time.Unix(base, 0)
	if err := st.PurgeServerMetrics(ctx, start.Add(23*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if count(ResRaw) != 19 || count(Res1m) != 3 || count(Res1h) != 1 {
		t.Fatalf("purged too early: %d %d %d", count(ResRaw), count(Res1m), count(Res1h))
	}
	st.PurgeServerMetrics(ctx, start.Add(25*time.Hour))
	if count(ResRaw) != 0 || count(Res1m) != 3 {
		t.Fatalf("after a day: %d %d", count(ResRaw), count(Res1m))
	}
	st.PurgeServerMetrics(ctx, start.Add(8*24*time.Hour))
	if count(Res1m) != 0 || count(Res1h) != 1 {
		t.Fatalf("after a week: %d %d", count(Res1m), count(Res1h))
	}
	st.PurgeServerMetrics(ctx, start.Add(366*24*time.Hour))
	if count(Res1h) != 0 {
		t.Fatalf("after a year: %d", count(Res1h))
	}

	// deleting the server deletes its metrics
	st.AddServerSamples(ctx, samples[:3])
	st.RollupServerMetrics(ctx, start)
	if err := st.DeleteServer(ctx, id); err != nil {
		t.Fatal(err)
	}
	if count(ResRaw) != 0 || count(Res1m) != 0 || count(Res1h) != 0 {
		t.Fatal("metrics outlived the server")
	}
}
