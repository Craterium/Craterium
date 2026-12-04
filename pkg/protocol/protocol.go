// Package protocol defines the messages between the Craterium panel and its node
// agents. It is imported by github.com/Craterium/Agent, so changes must stay
// backwards compatible within a protocol Version.
//
// Transport: the agent opens a WebSocket to {panel}/api/agent/v1/connect with
// "Authorization: Bearer <node token>" and the subprotocol SubProtocol. Every
// frame is one JSON Envelope.
package protocol

import (
	"encoding/json"
	"fmt"
)

// Version is bumped on breaking changes. The panel refuses agents with a different major.
const Version = 1

// SubProtocol is the WebSocket subprotocol both sides must agree on.
const SubProtocol = "craterium.agent.v1"

// ConnectPath is where agents dial in, relative to the panel's public URL.
const ConnectPath = "/api/agent/v1/connect"

// Message types.
const (
	TypeHello   = "hello"   // agent → panel, first frame: AgentHello
	TypeWelcome = "welcome" // panel → agent, reply to hello: Welcome
	TypeError   = "error"   // either way: Error, connection is closed afterwards if fatal
)

// Envelope wraps every message. ID correlates requests and replies when set.
type Envelope struct {
	Type string          `json:"type"`
	ID   string          `json:"id,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

// New builds an envelope with data encoded as JSON.
func New(typ, id string, data any) (Envelope, error) {
	env := Envelope{Type: typ, ID: id}
	if data != nil {
		b, err := json.Marshal(data)
		if err != nil {
			return env, fmt.Errorf("encode %s: %w", typ, err)
		}
		env.Data = b
	}
	return env, nil
}

// Decode unmarshals the envelope data into v.
func (e Envelope) Decode(v any) error {
	if len(e.Data) == 0 {
		return fmt.Errorf("%s: empty data", e.Type)
	}
	return json.Unmarshal(e.Data, v)
}

// AgentHello describes the node. Sent once after connecting.
type AgentHello struct {
	Protocol     int           `json:"protocol"`
	AgentVersion string        `json:"agent_version"`
	Hostname     string        `json:"hostname"`
	OS           string        `json:"os"`
	Arch         string        `json:"arch"`
	CPUs         int           `json:"cpus"`
	MemoryBytes  uint64        `json:"memory_bytes"`
	DiskBytes    uint64        `json:"disk_bytes,omitempty"`
	Docker       DockerInfo    `json:"docker"`
	Java         []JavaRuntime `json:"java"`
	// Features names what this agent supports beyond the first release
	// (nodeapi.Feature*), so the panel can tell users to update it.
	Features []string `json:"features,omitempty"`
}

// DockerInfo tells the panel whether the docker runtime can be used on this node.
type DockerInfo struct {
	Available bool   `json:"available"`
	Version   string `json:"version,omitempty"`
}

// JavaRuntime is a Java installation the native runtime can use.
type JavaRuntime struct {
	Path    string `json:"path"`
	Version string `json:"version"`
	Major   int    `json:"major"`
	Vendor  string `json:"vendor,omitempty"`
}

// Welcome confirms the connection.
type Welcome struct {
	Protocol     int    `json:"protocol"`
	NodeID       string `json:"node_id"`
	NodeName     string `json:"node_name"`
	PanelVersion string `json:"panel_version"`
}

// Error reports a problem. Fatal errors are followed by a close.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Fatal   bool   `json:"fatal,omitempty"`
}
