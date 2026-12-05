package selfupdate

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

// Runs against a real Docker daemon (skipped without one): a container is
// recreated on another image with its settings intact, and a failing update
// brings the old container back.
func TestRecreate(t *testing.T) {
	dc := dockerapi.New(dockerapi.SocketPath(""))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if _, err := dc.Version(ctx); err != nil {
		t.Skip("no Docker daemon:", err)
	}
	const imgA, imgB = "node:24-alpine", "eclipse-temurin:25-jre-alpine"
	for _, img := range []string{imgA, imgB} {
		if ok, _ := dc.ImageExists(ctx, img); !ok {
			t.Skip("test image missing:", img)
		}
	}
	stopTimeout, settleTime = 2*time.Second, 3*time.Second
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	name := "craterium-selfupdate-test"
	_ = dc.Remove(ctx, name, true)
	id, err := dc.Create(ctx, name, dockerapi.ContainerConfig{
		Image: imgA, Cmd: []string{"sleep", "3600"}, Env: []string{"MARK=kept"},
		Labels:     map[string]string{"test.label": "kept"},
		HostConfig: dockerapi.HostConfig{RestartPolicy: &dockerapi.RestartPolicy{Name: "unless-stopped"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dc.Remove(context.Background(), name, true) })
	if err := dc.Start(ctx, id); err != nil {
		t.Fatal(err)
	}

	// a failing update (unknown image) leaves the old container running under its name
	if err := Recreate(ctx, dc, id, "craterium-test/does-not-exist:1", log); err == nil {
		t.Fatal("update to a missing image succeeded")
	}
	c, err := dc.Inspect(ctx, name)
	if err != nil || c.ID != id || !c.State.Running {
		t.Fatalf("after rollback: %+v %v", c, err)
	}

	// a good update
	if err := Recreate(ctx, dc, id, imgB, log); err != nil {
		t.Fatal(err)
	}
	raw, err := dc.InspectRaw(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		ID     string `json:"Id"`
		Config struct {
			Image  string
			Env    []string
			Labels map[string]string
			Cmd    []string
		}
		HostConfig struct{ RestartPolicy struct{ Name string } }
		State      struct{ Running bool }
	}
	json.Unmarshal(raw, &info)
	if info.ID == id || info.Config.Image != imgB || !info.State.Running {
		t.Fatalf("not recreated: %+v", info)
	}
	if info.Config.Labels["test.label"] != "kept" || info.HostConfig.RestartPolicy.Name != "unless-stopped" || len(info.Config.Cmd) != 2 {
		t.Errorf("settings lost: %+v", info)
	}
	found := false
	for _, e := range info.Config.Env {
		found = found || e == "MARK=kept"
	}
	if !found {
		t.Errorf("env lost: %v", info.Config.Env)
	}
	if _, err := dc.Inspect(ctx, id); err == nil {
		t.Error("old container not removed")
	}
}

func TestHelperError(t *testing.T) {
	out := `time=2026-12-05T15:49:33Z level=INFO msg="update: stopping the old container" container=craterium
time=2026-12-05T15:52:40Z level=ERROR msg="update failed, restoring the old container" err="the new container exited"
craterium: the new container exited
`
	if got := helperError(out); got != "the new container exited" {
		t.Errorf("got %q", got)
	}
	logged := `time=2026-12-05T15:52:40Z level=ERROR msg="update failed, restoring the old container" err="the new container is unhealthy"`
	if got := helperError(logged); got != "the new container is unhealthy" {
		t.Errorf("logged only: got %q", got)
	}
	if got := helperError("time=x level=INFO msg=ok\n"); got != "" {
		t.Errorf("no error: got %q", got)
	}
}
