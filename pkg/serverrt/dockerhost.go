package serverrt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

// Networking of server containers (see docs/decisions.md, "Panel in Docker"):
//
//   - Server containers join IsolatedNetwork, a bridge network without
//     inter-container traffic: they reach the internet (Mojang login, plugin
//     downloads) but not each other, so no server can send a forged PROXY
//     header to another one.
//   - Behind the built-in proxy the game port is published on the host's
//     127.0.0.1 only and the proxy dials it there. That needs the panel on the
//     host's network: natively, or as a container with network_mode: host
//     (the recommended compose setup).
//   - A panel container on a bridge network cannot reach the host's 127.0.0.1.
//     It falls back to SharedNetwork, a normal bridge it joins together with
//     its servers, and dials their container address; nothing is published.
//     That works anywhere, but servers on it can reach each other and the panel.
//
// Bind mounts are resolved on the host, so a panel container also maps its data
// dir to the host path through its own mounts (docker_data_dir overrides this).

const (
	// IsolatedNetwork is where server containers run when the panel shares the host's network.
	IsolatedNetwork = "craterium"
	// SharedNetwork is the fallback for a panel container on a bridge network.
	SharedNetwork = "craterium-panel"

	optICC = "com.docker.network.bridge.enable_icc"
)

// DockerHost is how the panel reaches servers through Docker.
type DockerHost struct {
	DataDir   string // the panel's data dir as the Docker host sees it ("" = the same path)
	Network   string // network server containers join ("" = Docker's default bridge)
	Shared    bool   // the panel is on Network too and dials container addresses
	Container string // the panel's own container id, if it runs in one
}

var containerIDRe = regexp.MustCompile(`/containers/([0-9a-f]{64})/`)

// selfContainerID finds the id of the Docker container this process runs in, or
// "". Docker bind-mounts /etc/hostname and friends from
// /var/lib/docker/containers/<id>/, which shows in mountinfo on cgroup v1 and
// v2 alike; the hostname (the short id unless overridden) is the fallback.
func selfContainerID(mountinfo []byte, hostname string) string {
	if m := containerIDRe.FindSubmatch(mountinfo); m != nil {
		return string(m[1])
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return hostname
	}
	return ""
}

// hostPath maps a path inside the container to the host through the
// container's mounts (the most specific mount wins). ok is false when no mount
// covers the path: it lives in the container's own filesystem then.
func hostPath(mounts []dockerapi.Mount, p string) (string, bool) {
	p = filepath.Clean(p)
	best := -1
	for i, m := range mounts {
		d := filepath.Clean(m.Destination)
		if m.Source == "" || (p != d && !strings.HasPrefix(p, strings.TrimSuffix(d, "/")+"/")) {
			continue
		}
		if best < 0 || len(d) > len(filepath.Clean(mounts[best].Destination)) {
			best = i
		}
	}
	if best < 0 {
		return "", false
	}
	rel, _ := filepath.Rel(filepath.Clean(mounts[best].Destination), p)
	return filepath.Join(mounts[best].Source, rel), true
}

// DetectDockerHost works out how servers are reached through Docker. dataDir
// is the panel's data dir; configured is local_node.docker_data_dir. In a
// container it maps the data dir to the host and fails when the data dir is
// not on a mount (server containers would get an empty folder from the host).
func DetectDockerHost(ctx context.Context, dc *dockerapi.Client, dataDir, configured string, log *slog.Logger) (DockerHost, error) {
	h := DockerHost{DataDir: configured}
	mi, _ := os.ReadFile("/proc/self/mountinfo")
	host, _ := os.Hostname()
	var self dockerapi.Container
	if id := selfContainerID(mi, host); id != "" {
		var err error
		self, err = dc.Inspect(ctx, id)
		if err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			return h, fmt.Errorf("inspecting the panel's own container: %w", err)
		}
		// not found: a container, but not one of this Docker host (Podman, LXC, another daemon)
	}
	h.Container = self.ID

	if h.Container != "" && h.DataDir == "" {
		abs, err := filepath.Abs(dataDir)
		if err != nil {
			return h, err
		}
		p, ok := hostPath(self.Mounts, abs)
		if !ok {
			return h, fmt.Errorf("the data dir %s is not on a volume or bind mount, so server containers cannot use it: mount it (e.g. ./data:%s) or set local_node.docker_data_dir", abs, abs)
		}
		if p != abs {
			h.DataDir = p
		}
	}

	if h.Container != "" && self.HostConfig.NetworkMode != "host" {
		log.Warn("the panel container is not on the host network, so its game servers share a network with it and with each other; use network_mode: host for isolated servers", "network", SharedNetwork)
		if err := ensureNetwork(ctx, dc, SharedNetwork, nil); err != nil {
			return h, err
		}
		if _, ok := self.NetworkSettings.Networks[SharedNetwork]; !ok {
			if err := dc.ConnectNetwork(ctx, SharedNetwork, self.ID); err != nil {
				return h, fmt.Errorf("joining the network %q: %w", SharedNetwork, err)
			}
		}
		h.Network, h.Shared = SharedNetwork, true
		return h, nil
	}

	if err := ensureNetwork(ctx, dc, IsolatedNetwork, map[string]string{optICC: "false"}); err != nil {
		// still usable on the default bridge
		log.Warn("server containers use Docker's default bridge", "err", err)
		return h, nil
	}
	if n, err := dc.Network(ctx, IsolatedNetwork); err == nil && n.Options[optICC] != "false" {
		log.Warn("the Docker network was not created by Craterium and lets containers reach each other; remove it while no server runs and restart the panel", "network", IsolatedNetwork)
	}
	h.Network = IsolatedNetwork
	return h, nil
}

func ensureNetwork(ctx context.Context, dc *dockerapi.Client, name string, options map[string]string) error {
	if _, err := dc.Network(ctx, name); err == nil {
		return nil
	} else if !errors.Is(err, dockerapi.ErrNotFound) {
		return err
	}
	if err := dc.CreateNetwork(ctx, name, map[string]string{labelServer + ".network": "1"}, options); err != nil {
		return fmt.Errorf("creating the network %q: %w", name, err)
	}
	return nil
}

// SelfContainer is the id of the Docker container this process runs in, or ""
// (used by the self-updater).
func SelfContainer() string {
	mi, _ := os.ReadFile("/proc/self/mountinfo")
	host, _ := os.Hostname()
	return selfContainerID(mi, host)
}
