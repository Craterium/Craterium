package httpapi

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/Craterium/Craterium/internal/tickwatch"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Prometheus metrics at /metrics: off unless [metrics] enabled, and then only
// with the bearer token (the output names servers and nodes). Besides the
// panel's own Go and process metrics, a collector reads the servers and
// nodes on each scrape.

var (
	promBuild   = prometheus.NewDesc("craterium_build_info", "The panel's version.", []string{"version"}, nil)
	promNode    = prometheus.NewDesc("craterium_node_online", "1 when the node's agent is connected (the local node always is).", []string{"node", "node_id"}, nil)
	serverLabel = []string{"server", "server_id"}
	promUp      = prometheus.NewDesc("craterium_server_up", "1 while the server is running (Done printed).", []string{"server", "server_id", "node", "software", "version"}, nil)
	promState   = prometheus.NewDesc("craterium_server_state", "The server's state as a label; always 1.", []string{"server", "server_id", "state"}, nil)
	promHeap    = prometheus.NewDesc("craterium_server_heap_bytes", "The configured Java heap.", serverLabel, nil)
	promPlayers = prometheus.NewDesc("craterium_server_players", "Players connected through the panel's proxy.", serverLabel, nil)
	promCPU     = prometheus.NewDesc("craterium_server_cpu_percent", "CPU use in percent of one core (running servers).", serverLabel, nil)
	promMem     = prometheus.NewDesc("craterium_server_memory_used_bytes", "Memory the server process or container uses.", serverLabel, nil)
	promLimit   = prometheus.NewDesc("craterium_server_memory_limit_bytes", "The container's memory limit (Docker servers).", serverLabel, nil)
	promDisk    = prometheus.NewDesc("craterium_server_disk_used_bytes", "Bytes in the server's folder as last measured, plus what the panel wrote since.", serverLabel, nil)
	promQuota   = prometheus.NewDesc("craterium_server_disk_quota_bytes", "The server's disk quota (only servers with one).", serverLabel, nil)
	promTPS     = prometheus.NewDesc("craterium_server_tps", "Ticks per second, only while someone has the server's page open (the panel does not probe otherwise).", serverLabel, nil)
	promMSPT    = prometheus.NewDesc("craterium_server_mspt", "Milliseconds per tick, like craterium_server_tps.", serverLabel, nil)
	promLag     = prometheus.NewDesc("craterium_server_lag_warnings_total", "\"Can't keep up!\" warnings the server printed since the panel started.", serverLabel, nil)
	promRefused = prometheus.NewDesc("craterium_proxy_refused_total", "Logins and status pings the built-in proxy refused since the panel started, by reason (bot protection).", []string{"reason"}, nil)
	promAttack  = prometheus.NewDesc("craterium_proxy_under_attack", "1 while the built-in proxy lets only known players in.", nil, nil)
)

type promCollector struct{ s *Server }

func (c promCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{promBuild, promNode, promUp, promState, promHeap, promPlayers, promCPU, promMem, promLimit, promDisk, promQuota, promTPS, promMSPT, promLag, promRefused, promAttack} {
		ch <- d
	}
}

func (c promCollector) Collect(ch chan<- prometheus.Metric) {
	s := c.s
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	gauge(promBuild, 1, s.version)
	if s.guard != nil {
		for reason, n := range s.guard.RefusedTotals() {
			ch <- prometheus.MustNewConstMetric(promRefused, prometheus.CounterValue, float64(n), reason)
		}
		gauge(promAttack, b2f(s.guard.State().On))
	}
	nodes, err := s.store.Nodes(ctx)
	if err != nil {
		ch <- prometheus.NewInvalidMetric(promNode, err)
		return
	}
	names := map[string]string{}
	for _, n := range nodes {
		names[n.ID] = n.Name
		on := n.Local
		if !on {
			on, _ = s.hub.Online(n.ID)
		}
		gauge(promNode, b2f(on), n.Name, n.ID)
	}
	list, err := s.store.Servers(ctx)
	if err != nil {
		ch <- prometheus.NewInvalidMetric(promUp, err)
		return
	}
	var live LiveMetrics
	if p := s.liveMetrics.Load(); p != nil {
		live = *p
	}
	tps := map[string]tickwatch.Sample{}
	var lags map[string]int64
	if s.ticks != nil {
		var samples []tickwatch.Sample
		samples, lags = s.ticks.Fresh(30 * time.Second)
		for _, x := range samples {
			tps[x.ServerID] = x
		}
	}
	for _, v := range list {
		if lags != nil {
			ch <- prometheus.MustNewConstMetric(promLag, prometheus.CounterValue, float64(lags[v.ID]), v.Name, v.ID)
		}
		if x, ok := tps[v.ID]; ok {
			gauge(promTPS, x.TPS, v.Name, v.ID)
			gauge(promMSPT, x.MSPT, v.Name, v.ID)
		}
		state := serverrt.StateUnknown
		if rt := s.nodes.For(v.NodeID); rt != nil {
			state, _ = rt.Status(v.ID)
		}
		gauge(promUp, b2f(state == serverrt.StateRunning), v.Name, v.ID, names[v.NodeID], v.Software, v.MCVersion)
		gauge(promState, 1, v.Name, v.ID, string(state))
		gauge(promHeap, float64(v.MemoryMB)*1024*1024, v.Name, v.ID)
		if n := s.PlayerCount(v.ID); n >= 0 {
			gauge(promPlayers, float64(n), v.Name, v.ID)
		}
		if d := s.quota.Status(v); d.UsedBytes >= 0 {
			gauge(promDisk, float64(d.UsedBytes), v.Name, v.ID)
		}
		if q := v.DiskQuotaBytes(); q > 0 {
			gauge(promQuota, float64(q), v.Name, v.ID)
		}
		if live == nil || (state != serverrt.StateRunning && state != serverrt.StateStarting) {
			continue
		}
		smp, ok := live.Latest(v.ID)
		if !ok {
			continue
		}
		if smp.CPU != nil {
			gauge(promCPU, *smp.CPU, v.Name, v.ID)
		}
		if smp.MemUsed != nil {
			gauge(promMem, float64(*smp.MemUsed), v.Name, v.ID)
		}
		if smp.MemLimit != nil && *smp.MemLimit > 0 {
			gauge(promLimit, float64(*smp.MemLimit), v.Name, v.ID)
		}
	}
}

func b2f(v bool) float64 {
	if v {
		return 1
	}
	return 0
}

func (s *Server) prometheus(w http.ResponseWriter, r *http.Request) {
	if !s.cfg.Metrics.Enabled {
		http.NotFound(w, r)
		return
	}
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || subtle.ConstantTimeCompare([]byte(tok), []byte(s.cfg.Metrics.Token)) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="craterium metrics"`)
		http.Error(w, "unauthorized\n", http.StatusUnauthorized)
		return
	}
	s.promOnce.Do(func() {
		reg := prometheus.NewRegistry()
		reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}), promCollector{s})
		s.promHandler = promhttp.HandlerFor(reg, promhttp.HandlerOpts{ErrorHandling: promhttp.ContinueOnError})
	})
	s.promHandler.ServeHTTP(w, r)
}
