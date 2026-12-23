package geyser

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

func TestConfig(t *testing.T) {
	s := Defaults()
	s.Port = 19611
	raw := Config(s, 25612, `My "Panel"`)
	var c struct {
		Bedrock struct {
			Address    string
			Port       int
			WebRTCPort int `yaml:"webrtc-port"`
			Transport  string
		}
		Java struct {
			Address         string
			Port            int
			AuthType        string `yaml:"auth-type"`
			ForwardHostname bool   `yaml:"forward-hostname"`
		}
		Motd struct {
			Passthrough bool `yaml:"passthrough-motd"`
			Counts      bool `yaml:"passthrough-player-counts"`
		}
		Gameplay struct {
			ServerName string `yaml:"server-name"`
		}
		LogIPs   bool `yaml:"log-player-ip-addresses"`
		Metrics  bool `yaml:"enable-metrics"`
		Advanced struct {
			KeyFile string `yaml:"floodgate-key-file"`
			Java    struct {
				HAProxy bool `yaml:"use-haproxy-protocol"`
			}
			Bedrock map[string]any
		}
		Version int `yaml:"config-version"`
	}
	if err := yaml.Unmarshal(raw, &c); err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	switch {
	case c.Bedrock.Port != 19611 || c.Bedrock.WebRTCPort != 19612 || c.Bedrock.Transport != "both" || c.Bedrock.Address != "0.0.0.0":
		t.Errorf("bedrock %+v", c.Bedrock)
	case c.Java.Address != "127.0.0.1" || c.Java.Port != 25612 || c.Java.AuthType != "floodgate" || !c.Java.ForwardHostname:
		t.Errorf("java %+v", c.Java)
	case !c.Advanced.Java.HAProxy || c.Advanced.KeyFile != "key.pem":
		t.Errorf("advanced %+v", c.Advanced)
	case !c.Motd.Passthrough || !c.Motd.Counts:
		t.Errorf("motd %+v", c.Motd)
	case c.Gameplay.ServerName != `My "Panel"`:
		t.Errorf("server name %q", c.Gameplay.ServerName)
	case c.LogIPs || c.Metrics:
		t.Error("player IPs logged or bStats on")
	case c.Version != ConfigVersion:
		t.Errorf("config-version %d", c.Version)
	}
	// PROXY protocol on the Bedrock side stays off: direct clients and
	// players transferred in by BedrockConnect send none
	if bytes.Contains(raw, []byte("haproxy-protocol-whitelisted-ips")) || bytes.Contains(raw, []byte("webrtc-proxy-protocol-relays")) || c.Advanced.Bedrock != nil {
		t.Error("Bedrock-side PROXY protocol configured")
	}

	s.Transport = TransportNetherNet
	if raw := string(Config(s, 1, "x")); !strings.Contains(raw, "webrtc-port: 0") || !strings.Contains(raw, "transport: nethernet") {
		t.Errorf("nethernet only:\n%s", raw)
	}
}

func TestValidate(t *testing.T) {
	ok := Defaults()
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(*Settings){
		"port 0":        func(s *Settings) { s.Port = 0 },
		"port big":      func(s *Settings) { s.Port = 70000 },
		"transport":     func(s *Settings) { s.Transport = "raknet" },
		"same port":     func(s *Settings) { s.WebRTCPort = s.Port },
		"media 65536":   func(s *Settings) { s.Port = 65535 },
		"three lines":   func(s *Settings) { s.MOTD = "a\nb\nc" },
		"memory":        func(s *Settings) { s.MemoryMB = 100 },
		"negative rtc":  func(s *Settings) { s.WebRTCPort = -1 },
		"long motd":     func(s *Settings) { s.MOTD = strings.Repeat("x", 161) },
		"memory too lg": func(s *Settings) { s.MemoryMB = 1 << 20 },
	} {
		s := Defaults()
		f(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s := Defaults()
	s.Transport, s.WebRTCPort = TransportNetherNet, 0
	if err := s.Validate(); err != nil || s.MediaPort() != s.Port {
		t.Errorf("nethernet on one port: %v %d", err, s.MediaPort())
	}
}

func TestChooseRuntime(t *testing.T) {
	j17 := []protocol.JavaRuntime{{Path: "/j17", Major: 17}}
	j21 := []protocol.JavaRuntime{{Path: "/j17", Major: 17}, {Path: "/j25", Major: 25}}
	for _, c := range []struct {
		name   string
		javas  []protocol.JavaRuntime
		docker bool
		h      serverrt.DockerHost
		want   string // "" = error
	}{
		{"native with java 25", j21, true, serverrt.DockerHost{}, "native"},
		{"java 17 is too old, docker", j17, true, serverrt.DockerHost{}, "docker:host"},
		{"nothing", j17, false, serverrt.DockerHost{}, ""},
		{"panel container on host network", nil, true, serverrt.DockerHost{Container: "abc", Network: "craterium"}, "docker:host"},
		{"panel container on a bridge", j21, true, serverrt.DockerHost{Container: "abc", Network: "craterium-panel", Shared: true}, "docker:container:abc"},
		{"panel container without docker", j21, false, serverrt.DockerHost{Container: "abc"}, ""},
	} {
		r, err := ChooseRuntime(c.javas, c.docker, c.h)
		if (c.want == "") != (err != nil) || (err == nil && r.String() != c.want) {
			t.Errorf("%s: %v %v, want %q", c.name, r, err, c.want)
		}
	}
}

func TestBackoff(t *testing.T) {
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 5 * time.Minute, 5 * time.Minute}
	for i, w := range want {
		if got := Backoff(i + 1); got != w {
			t.Errorf("Backoff(%d) = %v, want %v", i+1, got, w)
		}
	}
}

func testStore(t *testing.T) *store.Store {
	st, err := store.OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestFloodgateKeyMadeOnce(t *testing.T) {
	st := testStore(t)
	ctx := context.Background()
	k1, err := FloodgateKey(ctx, st)
	if err != nil || len(k1) != KeySize {
		t.Fatalf("%x %v", k1, err)
	}
	k2, _ := FloodgateKey(ctx, st)
	if !bytes.Equal(k1, k2) {
		t.Fatal("the key changed")
	}
	if bytes.Equal(k1, make([]byte, KeySize)) {
		t.Fatal("zero key")
	}
}

// fakeAPI serves a GeyserMC download API with one build of "geyser" whose
// standalone jar is body.
func fakeAPI(t *testing.T, body []byte, hash string) *Client {
	if hash == "" {
		h := sha256.Sum256(body)
		hash = hex.EncodeToString(h[:])
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/projects/geyser/versions/latest/builds/latest", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"project_id": "geyser", "version": "2.12.1", "build": 1317,
			"downloads": map[string]any{
				"standalone": map[string]string{"name": "Geyser-Standalone.jar", "sha256": hash},
				"bad":        map[string]string{"name": "../x.jar", "sha256": hash},
			},
		})
	})
	mux.HandleFunc("/v2/projects/geyser/versions/2.12.1/builds/1317/downloads/standalone", func(w http.ResponseWriter, r *http.Request) {
		w.Write(body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := NewClient("test")
	c.Base = srv.URL
	return c
}

func TestFetchChecksSHA256(t *testing.T) {
	ctx := context.Background()
	c := fakeAPI(t, []byte("jar bytes"), "")
	b, err := c.Latest(ctx, "geyser")
	if err != nil || b.Label() != "2.12.1 (build 1317)" {
		t.Fatal(b, err)
	}
	if _, ok := b.Downloads["bad"]; ok {
		t.Fatal("a download with an unsafe name was kept")
	}
	dst := filepath.Join(t.TempDir(), "g", "Geyser-Standalone.jar")
	var last progress.Progress
	pctx := progress.With(ctx, func(p progress.Progress) { last = p })
	if err := c.Fetch(pctx, b, "standalone", dst); err != nil {
		t.Fatal(err)
	}
	if last.Done != int64(len("jar bytes")) || last.Unit != progress.Bytes {
		t.Fatalf("progress %+v", last)
	}
	if got, _ := os.ReadFile(dst); string(got) != "jar bytes" {
		t.Fatalf("%q", got)
	}

	bad := fakeAPI(t, []byte("tampered"), strings.Repeat("ab", 32))
	b, _ = bad.Latest(ctx, "geyser")
	dst2 := filepath.Join(t.TempDir(), "Geyser-Standalone.jar")
	if err := bad.Fetch(ctx, b, "standalone", dst2); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("tampered jar: %v", err)
	}
	if _, err := os.Stat(dst2); err == nil {
		t.Fatal("tampered jar left in place")
	}
	if _, err := os.Stat(dst2 + ".part"); err == nil {
		t.Fatal(".part left behind")
	}
	if u := NewClient("x").URL(b, "spigot"); u != "https://download.geysermc.org/v2/projects/geyser/versions/2.12.1/builds/1317/downloads/spigot" {
		t.Fatal(u)
	}
}

// fakeJava is a "java" that behaves like Geyser on its console: it prints
// Geyser's start line, then exits on "geyser stop", or crashes when the
// file crash exists in its folder.
const fakeJava = `#!/bin/sh
echo "args: $*"
test -f config.yml && test -f key.pem || { echo "missing config or key"; exit 3; }
if [ -f hang ]; then while read -r line; do :; done; exit 0; fi
if [ -f busy ]; then
  # what real Geyser 2.12 does when its port is taken: it logs it and stays up
  printf '[12:00:00 \033[31mERROR\033[m] Failed to start Geyser on 0.0.0.0:19660\n'
  while read -r line; do :; done
  exit 0
fi
if [ -f giveup ]; then
  # what real Geyser does when it cannot reach Microsoft at startup: it says
  # it shuts down, but the JVM keeps running
  printf '[12:00:00 \033[31mERROR\033[m] Unable to set up encryption!\n'
  echo "[12:00:00 INFO] Shutting down Geyser."
  while read -r line; do :; done
  exit 0
fi
echo "[12:00:00 INFO] Done (1.234s)! Run /geyser help for help!"
while read -r line; do
  if [ "$line" = "geyser stop" ]; then echo "[12:00:01 INFO] Shutting down Geyser."; echo "Geyser shutdown successfully."; exit 0; fi
done
`

func TestServiceRunsAndRestarts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script java")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := testStore(t)
	data := t.TempDir()
	java := filepath.Join(t.TempDir(), "java")
	if err := os.WriteFile(java, []byte(fakeJava), 0o755); err != nil {
		t.Fatal(err)
	}
	set := Defaults()
	set.Enabled, set.Port = true, 19650
	if err := SaveSettings(ctx, st, set); err != nil {
		t.Fatal(err)
	}
	svc := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)), data, []protocol.JavaRuntime{{Path: java, Major: 21}},
		fakeAPI(t, []byte("jar"), ""), func(context.Context) string { return "Test" })
	go svc.Run(ctx, 25650)

	waitState := func(want string) Status {
		t.Helper()
		var s Status
		for range 100 {
			s, _ = svc.Status(ctx)
			if s.State == want {
				return s
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("state %q (error %q), want %q; log:\n%s", s.State, s.Error, want, strings.Join(svc.Log(50), "\n"))
		return s
	}
	waitError := func(part string) Status {
		t.Helper()
		var s Status
		for range 100 {
			s, _ = svc.Status(ctx)
			if strings.Contains(s.Error, part) {
				return s
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("error %q (state %q), want %q; log:\n%s", s.Error, s.State, part, strings.Join(svc.Log(50), "\n"))
		return s
	}
	s := waitState("running")
	if s.Version != "2.12.1 (build 1317)" || s.Runtime != "native" || s.ProxyPort != 25650 {
		t.Fatalf("%+v", s)
	}
	cfg, _ := os.ReadFile(filepath.Join(svc.Dir(), "config.yml"))
	if !bytes.Contains(cfg, []byte("port: 25650")) || !bytes.Contains(cfg, []byte("port: 19650")) {
		t.Fatalf("config:\n%s", cfg)
	}
	key, _ := os.ReadFile(filepath.Join(svc.Dir(), "key.pem"))
	want, _ := FloodgateKey(ctx, st)
	if !bytes.Equal(key, want) {
		t.Fatal("Geyser has another key than the servers")
	}
	if fi, _ := os.Stat(filepath.Join(svc.Dir(), "key.pem")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("key mode %v", fi.Mode())
	}
	if log := strings.Join(svc.Log(50), "\n"); !strings.Contains(log, "-jar Geyser-Standalone.jar") || strings.Contains(log, "\x1b") {
		t.Fatalf("log:\n%s", log)
	}

	// a crash is restarted after the backoff
	if err := svc.rt.Kill(ID); err != nil {
		t.Fatal(err)
	}
	s = waitState("stopped")
	if s.NextRestart == nil || s.Restarts != 1 {
		t.Fatalf("no restart scheduled: %+v", s)
	}
	// the stop above was a kill the panel did not ask for through the
	// service; speed the test up instead of waiting 5 s
	svc.mu.Lock()
	svc.nextStart = time.Time{}
	svc.timer.Reset(0)
	svc.mu.Unlock()
	waitState("running")

	// new settings restart it with the new config
	set.Port = 19660
	SaveSettings(ctx, st, set)
	svc.Kick()
	for range 100 {
		cfg, _ = os.ReadFile(filepath.Join(svc.Dir(), "config.yml"))
		if bytes.Contains(cfg, []byte("port: 19660")) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	// the old run may still answer "running" right after the kick: wait for the new one
	for range 100 {
		if strings.Contains(strings.Join(svc.Log(200), "\n"), "Geyser shutdown successfully.") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	s = waitState("running")
	if log := strings.Join(svc.Log(200), "\n"); !strings.Contains(log, "Geyser shutdown successfully.") {
		t.Fatalf("not stopped with geyser stop:\n%s", log)
	}

	if s.Error != "" {
		t.Fatalf("a stop the panel asked for left an error: %q (%+v)\nlog:\n%s", s.Error, s, strings.Join(svc.Log(80), "\n"))
	}

	// Geyser gives up but its JVM stays: the panel ends that run, shows the
	// reason and restarts it later
	os.WriteFile(filepath.Join(svc.Dir(), "giveup"), nil, 0o644)
	svc.Restart(ctx)
	s = waitError("shut itself down")
	if s.State != "stopped" || !strings.Contains(s.Error, "Geyser shut itself down: Unable to set up encryption!") || s.NextRestart == nil {
		t.Fatalf("after giving up: %+v", s)
	}
	os.Remove(filepath.Join(svc.Dir(), "giveup"))
	svc.mu.Lock()
	svc.nextStart = time.Time{}
	svc.timer.Reset(0)
	svc.mu.Unlock()
	waitState("running")

	// Geyser cannot open its port: ended at once, not after startTimeout
	os.WriteFile(filepath.Join(svc.Dir(), "busy"), nil, 0o644)
	svc.Restart(ctx)
	waitError("could not open its port on 0.0.0.0:19660")
	os.Remove(filepath.Join(svc.Dir(), "busy"))

	// something else has the port: Geyser is not started, the holder is
	// named, and it starts once the port is free
	svc.rt.WaitStopped(ID, 5*time.Second)
	pc, err := net.ListenPacket("udp", ":19660")
	if err != nil {
		t.Fatal(err)
	}
	svc.Holder = func(_ context.Context, port int, proto string) serverrt.PortHolder {
		return serverrt.PortHolder{Kind: serverrt.HolderContainer, Name: fmt.Sprint("other-", port, proto)}
	}
	svc.Restart(ctx)
	s = waitState(StateBlocked)
	if len(s.Conflicts) != 1 || !strings.Contains(s.Conflicts[0].Text, "UDP port 19660 is in use by the Docker container other-19660udp") || s.SuggestedPort == 0 {
		t.Fatalf("blocked: %+v", s)
	}
	pc.Close()
	svc.Apply()
	if s = waitState("running"); len(s.Conflicts) != 0 {
		t.Fatalf("conflicts left: %+v", s.Conflicts)
	}

	// a start that never prints Done is ended after startTimeout
	old := startTimeout
	startTimeout = 300 * time.Millisecond
	defer func() { startTimeout = old }()
	os.WriteFile(filepath.Join(svc.Dir(), "hang"), nil, 0o644)
	svc.Restart(ctx)
	s = waitError("did not finish starting")
	if s.State != "stopped" {
		t.Fatalf("after a hanging start: %+v", s)
	}
	os.Remove(filepath.Join(svc.Dir(), "hang"))
	startTimeout = old

	// disabled: stopped, and stays so
	set.Enabled = false
	SaveSettings(ctx, st, set)
	svc.Kick()
	waitState("disabled")
	svc.Shutdown(false)
}
