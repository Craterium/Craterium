package serverrt

import "context"

// Server is what the runtime needs to know about a server. The panel keeps the
// full record in its database; an agent gets this from the panel.
type Server struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Runtime       string  `json:"runtime"`  // native, docker
	Software      string  `json:"software"` // paper, velocity, ...
	Kind          string  `json:"kind"`     // server, proxy
	MCVersion     string  `json:"mc_version"`
	Build         string  `json:"build"`
	MemoryMB      int     `json:"memory_mb"`
	Port          int     `json:"port"`
	JavaMajor     int     `json:"java_major"`
	Launch        string  `json:"launch"` // how to start it, from the install (JSON)
	InstallState  string  `json:"install_state"`
	CPULimit      float64 `json:"cpu_limit"`
	DockerImage   string  `json:"docker_image"`
	DockerRelaxed bool    `json:"docker_relaxed"`
	Autostart     bool    `json:"autostart"`
	// DockerNetwork overrides the network of a Docker container ("host", or
	// "container:<id>" to share another container's network namespace); no
	// port is published then. Used by the panel's Geyser; "" for servers.
	DockerNetwork string `json:"docker_network,omitempty"`
	// ExtraPorts are opened besides Port (a plugin's web map, voice chat):
	// Docker publishes each on the host under the same number.
	ExtraPorts []Port `json:"extra_ports,omitempty"`
	// NoPluginPorts turns off forwarding the ports a plugin opens in a Docker
	// container to the host (see forward.go); extra ports are still published.
	NoPluginPorts bool `json:"no_plugin_ports,omitempty"`
	// JVMArgs go after -Xmx: a flag preset and an admin's extra flags (see
	// jvmflags.go). With -XX:+AlwaysPreTouch the heap starts at full size.
	JVMArgs []string `json:"jvm_args,omitempty"`
	// IgnoreMemory starts it although the machine has too little free RAM (see
	// memguard.go): a person confirmed it, or it ran until a moment ago. Never
	// stored.
	IgnoreMemory bool `json:"ignore_memory,omitempty"`
	// AllowUnverified is set for one install: an admin confirmed downloading
	// a server jar the Craterium API publishes no sha256 for. Never stored.
	AllowUnverified bool `json:"allow_unverified,omitempty"`
}

// Port is one extra port of a server.
type Port struct {
	Port     int    `json:"port"`
	Protocol string `json:"protocol"` // tcp, udp
	Name     string `json:"name,omitempty"`
}

// KindGeyser is the panel's own Geyser standalone (Bedrock players): it runs
// like a server, without server.properties or PROXY protocol settings.
const KindGeyser = "geyser"

// Install states (the same strings as in the panel's database).
const (
	InstallInstalling = "installing"
	InstallInstalled  = "installed"
	InstallFailed     = "failed"
)

// Store records install results. The panel writes them to its database; an
// agent reports them to the panel.
type Store interface {
	SetInstallResult(ctx context.Context, id, state, errMsg, mcVersion, build string, javaMajor int, launch string) error
	SetInstallState(ctx context.Context, id, state string) error
}
