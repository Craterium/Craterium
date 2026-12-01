package agentlink

import (
	"encoding/json"
	"testing"

	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

func TestServerUsageFromMetrics(t *testing.T) {
	// an agent before per-server usage: the message still decodes, no servers
	var old nodeapi.Metrics
	if err := json.Unmarshal([]byte(`{"at":1,"cpu":3,"mem_used":1,"mem_total":2,"disk_used":1,"disk_total":2}`), &old); err != nil || old.Servers != nil {
		t.Fatalf("old message: %+v %v", old, err)
	}
	var m nodeapi.Metrics
	if err := json.Unmarshal([]byte(`{"at":1,"cpu":3,"servers":[{"id":"s1","cpu":150.5,"mem_used":100,"mem_limit":200}]}`), &m); err != nil {
		t.Fatal(err)
	}

	h := &Hub{}
	h.usage.put("n1", old.Servers)
	if _, ok := h.ServerUsage("n1", "s1"); ok {
		t.Fatal("usage from nothing")
	}
	h.usage.put("n1", m.Servers)
	u, ok := h.ServerUsage("n1", "s1")
	if !ok || u != (serverrt.Usage{ID: "s1", CPU: 150.5, MemUsed: 100, MemLimit: 200}) {
		t.Fatalf("got %+v %v", u, ok)
	}
	// another node's agent cannot speak for s1
	if _, ok := h.ServerUsage("n2", "s1"); ok {
		t.Fatal("usage accepted from the wrong node")
	}
}
