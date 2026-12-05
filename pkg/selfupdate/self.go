package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

// How a program is updated.
const (
	ModeBinary = "binary" // swap the binary and re-exec
	ModeDocker = "docker" // a helper container recreates the program's container
	ModeNone   = "none"   // it cannot update itself (see Blocked)
)

// Self updates the running program (the panel or the agent).
type Self struct {
	Src     *Source
	Version string
	Mode    string
	Blocked string // why it cannot update itself, for people

	docker    *dockerapi.Client
	socket    string
	container string
}

// NewSelf works out how the running program can be updated. container is the
// id of the container it runs in ("" natively); socket is the Docker socket
// path inside that container.
func NewSelf(src *Source, version, container, socket string) *Self {
	s := &Self{Src: src, Version: version, socket: socket}
	switch {
	case version == "dev" || !validVersion(trimV(version)):
		s.Mode, s.Blocked = ModeNone, "This is a development build; it does not update itself."
		return s
	case len(TrustedKeys) == 0 && src.Keys == nil:
		s.Mode, s.Blocked = ModeNone, ErrNoKeys.Error()+"."
		return s
	}
	if container != "" {
		dc := dockerapi.New(socket)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		c, err := dc.Inspect(ctx, container)
		if err != nil {
			s.Mode, s.Blocked = ModeNone, "It runs in a container without access to the Docker socket, so it cannot replace itself. Mount /var/run/docker.sock or update the container by hand."
			return s
		}
		s.Mode, s.docker, s.container = ModeDocker, dc, c.ID
		return s
	}
	exe, err := Executable()
	if err != nil {
		s.Mode, s.Blocked = ModeNone, "Cannot find its own binary: "+err.Error()
		return s
	}
	if why := CanReplace(exe); why != "" {
		s.Mode, s.Blocked = ModeNone, "The binary cannot be replaced: "+why+". Give its user write access to that folder, or update by hand."
		return s
	}
	s.Mode = ModeBinary
	return s
}

func trimV(v string) string {
	if len(v) > 0 && v[0] == 'v' {
		return v[1:]
	}
	return v
}

// Install verifies rel and installs it. In binary mode it returns the binary
// to re-exec once the caller has shut down cleanly; in Docker mode it returns
// "" and the helper container stops and replaces the program.
func (s *Self) Install(ctx context.Context, rel *Release) (string, error) {
	if s.Mode == ModeNone {
		return "", errors.New(s.Blocked)
	}
	v, err := s.Src.Verify(ctx, rel)
	if err != nil {
		return "", fmt.Errorf("the release did not verify: %w", err)
	}
	if s.Mode == ModeDocker {
		return "", StartDockerUpdate(ctx, s.docker, s.container, v.Manifest.Image, s.socket)
	}
	exe, err := Executable()
	if err != nil {
		return "", err
	}
	next, err := s.Src.FetchBinary(ctx, v, filepath.Dir(exe))
	if err != nil {
		return "", err
	}
	if err := Replace(exe, next); err != nil {
		return "", fmt.Errorf("swap the binary: %w", err)
	}
	return exe, nil
}

// FailedUpdate reports why the last update of this container failed, once:
// the helper's container is removed. "" when there was none (or outside
// Docker, where a failed update never leaves the running binary).
func (s *Self) FailedUpdate(ctx context.Context) string {
	if s.Mode != ModeDocker {
		return ""
	}
	return HelperResult(ctx, s.docker)
}
