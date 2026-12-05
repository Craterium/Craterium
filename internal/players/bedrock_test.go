package players

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Craterium/Craterium/pkg/serverrt"
)

func TestFloodgateUUID(t *testing.T) {
	if got := FloodgateUUID(2535432196048835); got != "00000000-0000-0000-0009-01f64f65c7c3" {
		// 2535432196048835 = 0x9_01f6_4f65_c7c3
		t.Fatalf("got %s", got)
	}
}

func fakeXbox(t *testing.T, known map[string]string) (*XboxAPI, *atomic.Int32) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		tag := strings.TrimPrefix(r.URL.Path, "/v2/xbox/xuid/")
		if x, ok := known[tag]; ok {
			w.Write([]byte(`{"xuid":` + x + `}`))
			return
		}
		// GeyserMC's real answer for a gamertag it has not seen
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"message":"Unable to find user in our cache. Please try specifying their Floodgate UUID instead"}`))
	}))
	t.Cleanup(srv.Close)
	x := NewXboxAPI()
	x.Base = srv.URL + "/v2/xbox/xuid/"
	return x, &calls
}

func TestBedrockWhitelist(t *testing.T) {
	ctx := context.Background()
	s, f, v, _ := newService(t, "online-mode=true\nwhite-list=true\n")
	x, _ := fakeXbox(t, map[string]string{"Steve Builder": "2535432196048835"})
	s.Xbox = x

	// Bedrock off: refused with a hint
	if _, err := s.Apply(ctx, v, Change{Action: "whitelist.add", Name: ".Steve_Builder"}); err == nil || !strings.Contains(err.Error(), "Turn on Bedrock") {
		t.Fatalf("bedrock off: %v", err)
	}
	v.Software, v.Bedrock = "paper", true

	// stopped: written to whitelist.json with Floodgate's UUID, gamertag looked up with spaces
	res, err := s.Apply(ctx, v, Change{Action: "whitelist.add", Name: ".Steve_Builder"})
	if err != nil || res.UUID != "00000000-0000-0000-0009-01f64f65c7c3" || res.Name != ".Steve_Builder" {
		t.Fatalf("add: %+v %v", res, err)
	}
	if wl := f.file(t, "whitelist.json"); !strings.Contains(wl, `"00000000-0000-0000-0009-01f64f65c7c3"`) || !strings.Contains(wl, `".Steve_Builder"`) {
		t.Fatalf("whitelist.json: %s", wl)
	}
	// unknown gamertag: explains how GeyserMC learns it
	if _, err := s.Apply(ctx, v, Change{Action: "whitelist.add", Name: ".Nobody"}); err == nil || !strings.Contains(err.Error(), "join") {
		t.Fatalf("unknown: %v", err)
	}

	// a custom prefix from Floodgate's config
	os.MkdirAll(filepath.Join(f.root, "plugins", "floodgate"), 0o755)
	os.WriteFile(filepath.Join(f.root, "plugins", "floodgate", "config.yml"), []byte("key-file-name: key.pem\nusername-prefix: \"*\" # Bedrock\n"), 0o644)
	if _, err := s.Apply(ctx, v, Change{Action: "whitelist.add", Name: ".Steve_Builder"}); err == nil || !strings.Contains(err.Error(), `"*"`) {
		t.Fatalf("old prefix after change: %v", err)
	}

	// running: file, then "whitelist reload"; the name never goes into a command
	f.state = serverrt.StateRunning
	if res, err := s.Apply(ctx, v, Change{Action: "whitelist.remove", Name: "*Steve_Builder"}); err == nil {
		t.Fatalf("removed a name that is not listed: %+v", res)
	}
	os.WriteFile(filepath.Join(f.root, "plugins", "floodgate", "config.yml"), []byte("username-prefix: .\n"), 0o644)
	res, err = s.Apply(ctx, v, Change{Action: "whitelist.remove", Name: ".Steve_Builder"})
	if err != nil || res.Via != "console" {
		t.Fatalf("remove running: %+v %v", res, err)
	}
	if strings.Join(f.cmds, "|") != "whitelist reload" {
		t.Fatalf("commands: %q", f.cmds)
	}
	if strings.Contains(f.file(t, "whitelist.json"), "Steve") {
		t.Fatal("still listed")
	}

	// Java names are untouched by all this
	f.replies["whitelist add"] = "Added Alex to the whitelist"
	if res, err := s.Apply(ctx, v, Change{Action: "whitelist.add", Name: "Alex"}); err != nil || res.Via != "console" {
		t.Fatalf("java add: %+v %v", res, err)
	}
	// injection attempts never pass validation
	for _, n := range []string{".a b", ".x;op Evil", ".\nop Evil", "..", ".Steve "} {
		if _, err := s.Apply(ctx, v, Change{Action: "whitelist.add", Name: n}); err == nil {
			t.Errorf("%q accepted", n)
		}
	}
	for _, c := range f.cmds {
		if c != "whitelist reload" && c != "whitelist add Alex" {
			t.Errorf("unexpected command %q", c)
		}
	}
}
