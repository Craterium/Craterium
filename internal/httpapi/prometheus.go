package httpapi

import (
	"crypto/subtle"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Prometheus metrics at /metrics: off unless [metrics] enabled, and then only
// with the bearer token (the output names servers and nodes). The text format
// is written by hand; it is small and needs no client library.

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
	ctx := r.Context()
	list, err := s.store.Servers(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	nodes, err := s.store.Nodes(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	names := map[string]string{}
	for _, n := range nodes {
		names[n.ID] = n.Name
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })

	var b strings.Builder
	m := &promWriter{b: &b}
	m.family("craterium_build_info", "gauge", "The panel's version.")
	m.sample("craterium_build_info", 1, "version", s.version)

	m.family("craterium_node_online", "gauge", "1 when the node's agent is connected (the local node always is).")
	for _, n := range nodes {
		on := n.Local
		if !on {
			on, _ = s.hub.Online(n.ID)
		}
		m.sample("craterium_node_online", b2f(on), "node", n.Name, "node_id", n.ID)
	}

	type row struct {
		labels []string
		state  serverrt.State
		cpu    *float64
		mem    *int64
		limit  *int64
		heap   int
		play   int
	}
	rows := make([]row, 0, len(list))
	var live LiveMetrics
	if p := s.liveMetrics.Load(); p != nil {
		live = *p
	}
	for _, v := range list {
		x := row{
			labels: []string{"server", v.Name, "server_id", v.ID, "node", names[v.NodeID], "software", v.Software, "version", v.MCVersion},
			state:  serverrt.StateUnknown,
			heap:   v.MemoryMB,
			play:   s.PlayerCount(v.ID),
		}
		if rt := s.nodes.For(v.NodeID); rt != nil {
			x.state, _ = rt.Status(v.ID)
		}
		if live != nil && (x.state == serverrt.StateRunning || x.state == serverrt.StateStarting) {
			if smp, ok := live.Latest(v.ID); ok {
				x.cpu, x.mem, x.limit = smp.CPU, smp.MemUsed, smp.MemLimit
			}
		}
		rows = append(rows, x)
	}

	m.family("craterium_server_up", "gauge", "1 while the server is running (Done printed).")
	for _, x := range rows {
		m.sample("craterium_server_up", b2f(x.state == serverrt.StateRunning), x.labels...)
	}
	m.family("craterium_server_state", "gauge", "The server's state as a label; always 1.")
	for _, x := range rows {
		m.sample("craterium_server_state", 1, append(x.labels[:4:4], "state", string(x.state))...)
	}
	m.family("craterium_server_heap_bytes", "gauge", "The configured Java heap.")
	for _, x := range rows {
		m.sample("craterium_server_heap_bytes", float64(x.heap)*1024*1024, x.labels[:4]...)
	}
	m.family("craterium_server_players", "gauge", "Players connected through the panel's proxy.")
	for _, x := range rows {
		if x.play >= 0 {
			m.sample("craterium_server_players", float64(x.play), x.labels[:4]...)
		}
	}
	m.family("craterium_server_cpu_percent", "gauge", "CPU use in percent of one core (running servers).")
	for _, x := range rows {
		if x.cpu != nil {
			m.sample("craterium_server_cpu_percent", *x.cpu, x.labels[:4]...)
		}
	}
	m.family("craterium_server_memory_used_bytes", "gauge", "Memory the server process or container uses.")
	for _, x := range rows {
		if x.mem != nil {
			m.sample("craterium_server_memory_used_bytes", float64(*x.mem), x.labels[:4]...)
		}
	}
	m.family("craterium_server_memory_limit_bytes", "gauge", "The container's memory limit (Docker servers).")
	for _, x := range rows {
		if x.limit != nil && *x.limit > 0 {
			m.sample("craterium_server_memory_limit_bytes", float64(*x.limit), x.labels[:4]...)
		}
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(b.String()))
}

func b2f(v bool) float64 {
	if v {
		return 1
	}
	return 0
}

type promWriter struct{ b *strings.Builder }

func (m *promWriter) family(name, typ, help string) {
	fmt.Fprintf(m.b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, typ)
}

// sample writes name{k="v",...} value; labels are key, value pairs.
func (m *promWriter) sample(name string, v float64, labels ...string) {
	m.b.WriteString(name)
	if len(labels) > 0 {
		m.b.WriteByte('{')
		for i := 0; i+1 < len(labels); i += 2 {
			if i > 0 {
				m.b.WriteByte(',')
			}
			fmt.Fprintf(m.b, "%s=\"%s\"", labels[i], promEscape(labels[i+1]))
		}
		m.b.WriteByte('}')
	}
	fmt.Fprintf(m.b, " %g\n", v)
}

var promEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func promEscape(s string) string { return promEscaper.Replace(s) }
