package serverrt

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

// Waiting for Docker. When a machine boots, Docker starts the containers with a
// restart policy, a panel container among them, before its API answers. With
// many containers that takes longer than any sensible wait at startup, so the
// panel comes up without Docker and keeps trying.

var errDockerWait = errors.New("Docker does not answer on this node yet. Craterium keeps trying and starts servers with autostart once it does")

var (
	dockerRetryMin = 2 * time.Second
	dockerRetryMax = 30 * time.Second
)

// SetDockerPending says that WaitDocker will run: until ConnectDocker has
// reconnected the servers that run in Docker, none of them can be started (a
// start would replace the container of one that still runs).
func (m *Manager) SetDockerPending() {
	m.mu.Lock()
	m.dockerPending = true
	m.mu.Unlock()
}

// DockerPending reports whether Docker has not answered yet.
func (m *Manager) DockerPending() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dockerPending
}

// WaitDocker asks Docker until it answers and detect succeeds, or ctx ends
// (ok false then).
func WaitDocker(ctx context.Context, dc *dockerapi.Client, detect func(context.Context) (DockerHost, error), log *slog.Logger) (h DockerHost, ok bool) {
	last, wait := "", dockerRetryMin
	for {
		select {
		case <-ctx.Done():
			return DockerHost{}, false
		case <-time.After(wait):
		}
		wait = min(wait*2, dockerRetryMax)
		actx, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := dc.Version(actx)
		if err == nil {
			h, err = detect(actx)
		}
		cancel()
		if err == nil {
			return h, true
		}
		if ctx.Err() == nil && err.Error() != last {
			last = err.Error()
			log.Warn("Docker is not usable yet, trying again", "err", err)
		}
	}
}

// ConnectDocker enables the Docker runtime after a wait and reconnects to the
// given servers that kept running in Docker.
func (m *Manager) ConnectDocker(dc *dockerapi.Client, h DockerHost, servers []*Server) {
	m.SetDocker(dc, h)
	for _, s := range servers {
		if s.Runtime != "docker" || s.InstallState != InstallInstalled {
			continue
		}
		if st, _ := m.Status(s.ID); st == StateStopped || st == StateCrashed {
			m.adopt(s, m.inst(s.ID))
		}
	}
	m.mu.Lock()
	m.dockerPending = false
	m.mu.Unlock()
}
