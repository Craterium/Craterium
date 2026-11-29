package dockerapi

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// needs a Docker daemon; skipped without one
func testClient(t *testing.T) *Client {
	sock := SocketPath("")
	if _, err := os.Stat(sock); err != nil {
		t.Skip("no Docker socket")
	}
	c := New(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Version(ctx); err != nil {
		t.Skip("Docker not answering:", err)
	}
	return c
}

func TestDemux(t *testing.T) {
	var in bytes.Buffer
	for _, f := range []struct {
		stream byte
		s      string
	}{{1, "out "}, {2, "err "}, {1, "done\n"}} {
		in.Write([]byte{f.stream, 0, 0, 0, 0, 0, 0, byte(len(f.s))})
		in.WriteString(f.s)
	}
	var out bytes.Buffer
	if err := Demux(&in, &out); err != nil || out.String() != "out err done\n" {
		t.Fatalf("%q %v", out.String(), err)
	}
}

func TestContainerLifecycle(t *testing.T) {
	c := testClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	const img = "busybox:latest"
	if ok, _ := c.ImageExists(ctx, img); !ok {
		if err := c.Pull(ctx, img, func(s string) { t.Log("pull:", s) }); err != nil {
			t.Skip("cannot pull busybox:", err)
		}
	}
	name := "craterium-test-" + time.Now().Format("150405.000000")
	name = strings.ReplaceAll(name, ".", "")
	id, err := c.Create(ctx, name, ContainerConfig{
		Image: img, Cmd: []string{"sh", "-c", "read line; echo got:$line; echo oops >&2; exit 3"},
		OpenStdin: true, AttachStdin: true, AttachStdout: true, AttachStderr: true,
		HostConfig: HostConfig{ReadonlyRootfs: true, CapDrop: []string{"ALL"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Remove(context.Background(), id, true)

	a, err := c.Attach(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	var out bytes.Buffer
	copied := make(chan error, 1)
	go func() { copied <- a.CopyOutput(&out) }()
	if err := c.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	code, err := c.Wait(ctx, id)
	if err != nil || code != 3 {
		t.Fatalf("exit %d, %v", code, err)
	}
	select {
	case <-copied:
	case <-time.After(5 * time.Second):
		t.Fatal("output stream did not end")
	}
	if got := out.String(); !strings.Contains(got, "got:hello") || !strings.Contains(got, "oops") {
		t.Fatalf("output %q", got)
	}
	var logs bytes.Buffer
	if err := c.Logs(ctx, id, time.Time{}, &logs); err != nil || !strings.Contains(logs.String(), "got:hello") {
		t.Fatalf("logs %q %v", logs.String(), err)
	}
	ins, err := c.Inspect(ctx, id)
	if err != nil || ins.State.Running || ins.State.ExitCode != 3 {
		t.Fatalf("inspect %+v %v", ins.State, err)
	}
	if err := c.Remove(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Inspect(ctx, id); err == nil {
		t.Fatal("still there after remove")
	}
}

func TestNetworks(t *testing.T) {
	c := testClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	const img = "busybox:latest"
	if ok, _ := c.ImageExists(ctx, img); !ok {
		t.Skip("no busybox image")
	}
	suffix := strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	netName := "craterium-test-net-" + suffix
	if _, err := c.Network(ctx, netName); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	const icc = "com.docker.network.bridge.enable_icc"
	if err := c.CreateNetwork(ctx, netName, map[string]string{"test": "1"}, map[string]string{icc: "false"}); err != nil {
		t.Fatal(err)
	}
	defer c.do(context.Background(), "DELETE", "/networks/"+netName, nil, nil, nil)
	if err := c.CreateNetwork(ctx, netName, nil, nil); err != nil {
		t.Fatal("second create:", err)
	}
	if n, err := c.Network(ctx, netName); err != nil || n.Options[icc] != "false" || n.Labels["test"] != "1" {
		t.Fatalf("%+v %v", n, err)
	}

	// created on the network
	id, err := c.Create(ctx, "craterium-test-a-"+suffix, ContainerConfig{Image: img, Cmd: []string{"sleep", "30"}, HostConfig: HostConfig{NetworkMode: netName}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Remove(context.Background(), id, true)
	if err := c.Start(ctx, id); err != nil {
		t.Fatal(err)
	}
	ins, err := c.Inspect(ctx, id)
	if err != nil || ins.HostConfig.NetworkMode != netName || ins.NetworkSettings.Networks[netName].IPAddress == "" {
		t.Fatalf("%+v %+v %v", ins.HostConfig, ins.NetworkSettings, err)
	}

	// connected later, with a bind mount
	dir := t.TempDir()
	id2, err := c.Create(ctx, "craterium-test-b-"+suffix, ContainerConfig{Image: img, Cmd: []string{"sleep", "30"}, HostConfig: HostConfig{Binds: []string{dir + ":/data"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Remove(context.Background(), id2, true)
	if err := c.Start(ctx, id2); err != nil {
		t.Fatal(err)
	}
	if err := c.ConnectNetwork(ctx, netName, id2); err != nil {
		t.Fatal(err)
	}
	ins, err = c.Inspect(ctx, id2)
	if err != nil || ins.NetworkSettings.Networks[netName].IPAddress == "" {
		t.Fatalf("%+v %v", ins.NetworkSettings, err)
	}
	if len(ins.Mounts) != 1 || ins.Mounts[0].Source != dir || ins.Mounts[0].Destination != "/data" {
		t.Fatalf("mounts %+v", ins.Mounts)
	}
}
