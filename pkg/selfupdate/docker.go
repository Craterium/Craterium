package selfupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

// Updating a program that runs in a container: it cannot replace its own
// image, so it pulls the new image (by the digest in the signed release.json)
// and starts a short-lived helper container from it, with the Docker socket.
// The helper stops the old container, creates a new one with exactly the old
// settings on the new image, waits until it is healthy, and removes the old
// one; if anything fails, the old container comes back.

// helperLabel marks update helper containers.
const helperLabel = "app.craterium.updater"

// HelperFlag is the command-line flag that runs a binary as the update helper:
// <binary> -update-helper <old container id>.
const HelperFlag = "-update-helper"

var (
	// stopTimeout is how long the old container gets to stop gracefully (the
	// panel stops or detaches from its servers first).
	stopTimeout    = 90 * time.Second
	healthyTimeout = 3 * time.Minute
	// settleTime: without a health check, the new container must keep running this long
	settleTime = 20 * time.Second
)

// StartDockerUpdate pulls image and starts the helper that replaces the
// container self with a new one on that image.
func StartDockerUpdate(ctx context.Context, dc *dockerapi.Client, self, image, socket string) error {
	if !strings.Contains(image, "@sha256:") {
		return errors.New("the release has no image digest; update the container by hand")
	}
	if err := dc.Pull(ctx, image, nil); err != nil {
		return fmt.Errorf("pull %s: %w", image, err)
	}
	raw, err := dc.InspectRaw(ctx, self)
	if err != nil {
		return err
	}
	var info struct {
		Name   string
		Mounts []struct{ Source, Destination string }
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return err
	}
	// the helper reaches Docker through the same socket, at the host path
	hostSocket := ""
	for _, m := range info.Mounts {
		if m.Destination == socket {
			hostSocket = m.Source
		}
	}
	if hostSocket == "" {
		return fmt.Errorf("the container does not mount the Docker socket at %s", socket)
	}
	init := true
	id, err := dc.Create(ctx, strings.TrimPrefix(info.Name, "/")+"-updater-"+time.Now().UTC().Format("20060102150405"), dockerapi.ContainerConfig{
		Image:  image,
		Cmd:    []string{HelperFlag, self},
		User:   "0",
		Labels: map[string]string{helperLabel: "1"},
		HostConfig: dockerapi.HostConfig{
			Binds: []string{hostSocket + ":/var/run/docker.sock"},
			// kept after it exits: the panel that runs next reads how it ended
			// (HelperResult) and removes it
			Init:        &init,
			NetworkMode: "none",
		},
	})
	if err != nil {
		return fmt.Errorf("create the update helper: %w", err)
	}
	return dc.Start(ctx, id)
}

// Helper is the whole program in helper mode: it replaces container old with
// a new container on the image the helper itself runs from.
func Helper(ctx context.Context, dc *dockerapi.Client, old string, log *slog.Logger) error {
	self, err := helperImage(ctx, dc)
	if err != nil {
		return err
	}
	return Recreate(ctx, dc, old, self, log)
}

// Recreate replaces container old with one on image, with the same settings,
// and brings the old one back if the new one does not become healthy.
func Recreate(ctx context.Context, dc *dockerapi.Client, old, self string, log *slog.Logger) error {
	raw, err := dc.InspectRaw(ctx, old)
	if err != nil {
		return err
	}
	var oldImage struct{ Image string } // the image id the container runs
	_ = json.Unmarshal(raw, &oldImage)
	imageRaw, err := dc.ImageInspectRaw(ctx, oldImage.Image)
	if err != nil {
		return fmt.Errorf("inspect the old image: %w", err)
	}
	body, name, err := recreateBody(raw, imageRaw, self)
	if err != nil {
		return err
	}
	log.Info("update: stopping the old container", "container", name)
	if err := dc.Stop(ctx, old, stopTimeout); err != nil {
		return fmt.Errorf("stop: %w", err)
	}
	backup := name + "-old-" + time.Now().UTC().Format("20060102150405")
	if err := dc.Rename(ctx, old, backup); err != nil {
		_ = dc.Start(ctx, old)
		return fmt.Errorf("rename: %w", err)
	}
	rollback := func(newID string, cause error) error {
		log.Error("update failed, restoring the old container", "err", cause)
		if newID != "" {
			_ = dc.Remove(context.WithoutCancel(ctx), newID, true)
		}
		_ = dc.Rename(context.WithoutCancel(ctx), old, name)
		if err := dc.Start(context.WithoutCancel(ctx), old); err != nil {
			return fmt.Errorf("%v; and the old container did not start again: %w", cause, err)
		}
		return cause
	}
	id, err := dc.CreateRaw(ctx, name, body)
	if err != nil {
		return rollback("", fmt.Errorf("create: %w", err))
	}
	if err := dc.Start(ctx, id); err != nil {
		return rollback(id, fmt.Errorf("start: %w", err))
	}
	if err := waitHealthy(ctx, dc, id); err != nil {
		return rollback(id, err)
	}
	log.Info("update: new container is up, removing the old one", "container", name)
	return dc.Remove(ctx, old, true)
}

// helperImage is the image the helper itself runs from (the new version).
func helperImage(ctx context.Context, dc *dockerapi.Client) (string, error) {
	host, err := hostnameContainer(ctx, dc)
	if err != nil {
		return "", err
	}
	var info struct{ Config struct{ Image string } }
	raw, err := dc.InspectRaw(ctx, host)
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(raw, &info); err != nil || info.Config.Image == "" {
		return "", errors.New("cannot find the helper's own image")
	}
	return info.Config.Image, nil
}

// recreateBody turns an inspect document into a create body with the same
// settings on another image. Settings that only repeat the old image's
// defaults (entrypoint, command, environment, labels, health check, ...) are
// left out, so the new image's defaults apply; what the user set is kept.
// It returns the container's name.
func recreateBody(raw, imageRaw json.RawMessage, image string) (json.RawMessage, string, error) {
	var info struct {
		Name            string
		Config          map[string]any
		HostConfig      map[string]any
		NetworkSettings struct {
			Networks map[string]map[string]any
		}
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil, "", err
	}
	if info.Config == nil {
		return nil, "", errors.New("the container has no config")
	}
	var img struct{ Config map[string]any }
	if err := json.Unmarshal(imageRaw, &img); err != nil {
		return nil, "", err
	}
	body := info.Config
	body["Image"] = image
	for _, k := range []string{"Entrypoint", "Cmd", "WorkingDir", "User", "Healthcheck", "StopSignal", "Shell", "ExposedPorts", "Volumes", "OnBuild"} {
		if same(body[k], img.Config[k]) {
			delete(body, k)
		}
	}
	if env, ok := body["Env"].([]any); ok {
		def := map[string]bool{}
		if ie, ok := img.Config["Env"].([]any); ok {
			for _, e := range ie {
				def[fmt.Sprint(e)] = true
			}
		}
		var keep []any
		for _, e := range env {
			if !def[fmt.Sprint(e)] {
				keep = append(keep, e)
			}
		}
		body["Env"] = keep
	}
	if labels, ok := body["Labels"].(map[string]any); ok {
		il, _ := img.Config["Labels"].(map[string]any)
		for k, v := range labels {
			if iv, ok := il[k]; ok && same(iv, v) {
				delete(labels, k)
			}
		}
	}
	body["HostConfig"] = info.HostConfig
	endpoints := map[string]any{}
	for net, ep := range info.NetworkSettings.Networks {
		keep := map[string]any{}
		for _, k := range []string{"Aliases", "IPAMConfig", "Links", "DriverOpts", "MacAddress"} {
			if v, ok := ep[k]; ok && v != nil {
				keep[k] = v
			}
		}
		endpoints[net] = keep
	}
	body["NetworkingConfig"] = map[string]any{"EndpointsConfig": endpoints}
	b, err := json.Marshal(body)
	return b, strings.TrimPrefix(info.Name, "/"), err
}

// waitHealthy waits for the health check to pass (or, without one, for the
// container to keep running for a while).
func waitHealthy(ctx context.Context, dc *dockerapi.Client, id string) error {
	deadline := time.Now().Add(healthyTimeout)
	runningSince := time.Time{}
	for time.Now().Before(deadline) {
		raw, err := dc.InspectRaw(ctx, id)
		if err != nil {
			return err
		}
		var info struct {
			State struct {
				Running bool
				Health  *struct{ Status string }
			}
		}
		_ = json.Unmarshal(raw, &info)
		switch {
		case !info.State.Running:
			return errors.New("the new container exited")
		case info.State.Health != nil && info.State.Health.Status == "healthy":
			return nil
		case info.State.Health != nil && info.State.Health.Status == "unhealthy":
			return errors.New("the new container is unhealthy")
		case info.State.Health == nil:
			if runningSince.IsZero() {
				runningSince = time.Now()
			} else if time.Since(runningSince) > settleTime {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	return errors.New("the new container did not become healthy in time")
}

// hostnameContainer is the helper's own container: Docker sets the hostname
// to the short container id (the helper is created without a hostname).
func hostnameContainer(ctx context.Context, dc *dockerapi.Client) (string, error) {
	h, err := os.Hostname()
	if err != nil {
		return "", err
	}
	if _, err := dc.Inspect(ctx, h); err != nil {
		return "", fmt.Errorf("cannot find the helper's own container (%s): %w", h, err)
	}
	return h, nil
}

func same(a, b any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

// HelperResult looks at the update helpers that have finished, removes them
// and returns why the last failed one failed ("" when none failed). The panel
// calls it when it starts: after a failed update the helper brought the old
// container back, which would otherwise not know the update failed.
func HelperResult(ctx context.Context, dc *dockerapi.Client) string {
	list, err := dc.ListByLabel(ctx, helperLabel+"=1")
	if err != nil {
		return ""
	}
	var lastAt time.Time
	why := ""
	for _, c := range list {
		if c.State == "running" || c.State == "created" || c.State == "restarting" {
			continue // still at work
		}
		info, err := dc.Inspect(ctx, c.ID)
		if err == nil && info.State.ExitCode != 0 && info.State.FinishedAt.After(lastAt) {
			lastAt = info.State.FinishedAt
			var logs strings.Builder
			_ = dc.LogsTail(ctx, c.ID, 30, &logs)
			why = helperError(logs.String())
			if why == "" {
				why = fmt.Sprintf("the update helper exited with code %d", info.State.ExitCode)
			}
		}
		_ = dc.Remove(ctx, c.ID, true)
	}
	return why
}

// helperError picks the cause out of a helper's output: the program's last
// line ("craterium: ...") or the last error it logged.
func helperError(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if rest, ok := strings.CutPrefix(l, "craterium: "); ok {
			return rest
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		l := lines[i]
		if !strings.Contains(l, "level=ERROR") {
			continue
		}
		if _, e, ok := strings.Cut(l, " err="); ok {
			return strings.Trim(e, `"`)
		}
	}
	return ""
}
