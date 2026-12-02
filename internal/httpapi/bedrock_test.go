package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/geyser"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
)

// fakeGeyserMC serves the latest Floodgate build of GeyserMC's download API;
// the spigot jar's bytes are jar, its published sha256 is hash ("" = right).
func fakeGeyserMC(t *testing.T, jar []byte, hash string) *httptest.Server {
	if hash == "" {
		_, hash, _ = hexSums(jar)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/projects/floodgate/versions/latest/builds/latest", func(w http.ResponseWriter, r *http.Request) {
		writeAny(w, map[string]any{"project_id": "floodgate", "version": "2.2.5", "build": 141,
			"downloads": map[string]any{"spigot": map[string]string{"name": "floodgate-spigot.jar", "sha256": hash}}})
	})
	mux.HandleFunc("/v2/projects/floodgate/versions/2.2.5/builds/141/downloads/spigot", func(w http.ResponseWriter, r *http.Request) {
		w.Write(jar)
	})
	ts := httptest.NewTLSServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func bedrockPanel(t *testing.T, jar []byte, hash string) *filesPanel {
	fp := newFilesPanel(t)
	api := fakeGeyserMC(t, jar, hash)
	c := geyser.NewClient("test")
	c.Base, c.HTTP = api.URL, api.Client()
	fp.srv.SetGeyser(nil, c)
	oldHosts, oldClient := fileops.AddonHosts, fileops.AddonClient
	fileops.AddonHosts, fileops.AddonClient = []string{"127.0.0.1"}, api.Client()
	t.Cleanup(func() { fileops.AddonHosts, fileops.AddonClient = oldHosts, oldClient })
	return fp
}

type bedrockAnswer struct {
	bedrockServerView
	Detail string `json:"detail"`
}

func TestServerBedrockInstallsFloodgate(t *testing.T) {
	jar := []byte("PK floodgate spigot")
	fp := bedrockPanel(t, jar, "")
	base := "/api/v1/servers/" + fp.id + "/bedrock"
	ctx := context.Background()

	var a bedrockAnswer
	if c := fp.viewer.do("GET", base, nil, &a); c != 200 || a.Enabled || !a.Plan.Supported || a.Jar != "" || a.KeyOK {
		t.Fatalf("viewer GET: %d %+v", c, a)
	}
	if c := fp.viewer.do("PUT", base, map[string]bool{"enabled": true}, nil); c != 403 {
		t.Fatalf("viewer PUT: %d", c)
	}
	a = bedrockAnswer{}
	if c := fp.admin.do("PUT", base, map[string]bool{"enabled": true}, &a); c != 200 {
		t.Fatalf("enable: %d %s", c, a.Detail)
	}
	if !a.Enabled || a.Jar != "floodgate-spigot.jar" || !a.KeyOK || a.Update || a.Latest != "2.2.5 (build 141)" {
		t.Fatalf("after enable: %+v", a)
	}
	got, err := os.ReadFile(filepath.Join(fp.dir, "plugins", "floodgate-spigot.jar"))
	if err != nil || !bytes.Equal(got, jar) {
		t.Fatalf("jar: %v", err)
	}
	key, _ := geyser.FloodgateKey(ctx, fp.st)
	if got, _ := os.ReadFile(filepath.Join(fp.dir, "plugins", "floodgate", "key.pem")); !bytes.Equal(got, key) {
		t.Fatal("the server did not get the panel's key")
	}
	if v, _ := fp.st.Server(ctx, fp.id); !v.Bedrock {
		t.Fatal("bedrock flag not stored")
	}
	// the key never shows in an answer
	res := fp.viewer.raw("GET", base, "", nil)
	var raw bytes.Buffer
	raw.ReadFrom(res.Body)
	res.Body.Close()
	if bytes.Contains(raw.Bytes(), key) || strings.Contains(raw.String(), hexKey(key)) {
		t.Fatal("key in the answer")
	}
	var servers []map[string]any
	fp.viewer.do("GET", "/api/v1/servers", nil, &servers)
	for _, s := range servers {
		if s["id"] == fp.id && s["bedrock"] != true {
			t.Fatalf("server list without bedrock flag: %v", s)
		}
	}

	// a wrong key on disk is noticed and fixed by enabling again
	os.WriteFile(filepath.Join(fp.dir, "plugins", "floodgate", "key.pem"), []byte("0123456789abcdef"), 0o600)
	fp.viewer.do("GET", base, nil, &a)
	if a.KeyOK {
		t.Fatal("foreign key reported as ok")
	}
	if c := fp.admin.do("PUT", base, map[string]bool{"enabled": true}, &a); c != 200 || !a.KeyOK {
		t.Fatalf("re-enable: %d %+v", c, a)
	}

	// off: Bedrock refused at the proxy, Floodgate stays
	if c := fp.admin.do("PUT", base, map[string]bool{"enabled": false}, &a); c != 200 || a.Enabled || a.Jar == "" {
		t.Fatalf("disable: %d %+v", c, a)
	}
	acts, _ := fp.st.AuditActions(ctx, fp.id)
	if n := strings.Count(strings.Join(acts, ","), "server.bedrock"); n != 3 {
		t.Fatalf("audit: %v", acts)
	}
}

func hexKey(k []byte) string {
	const digits = "0123456789abcdef"
	var b strings.Builder
	for _, c := range k {
		b.WriteByte(digits[c>>4])
		b.WriteByte(digits[c&15])
	}
	return b.String()
}

func TestServerBedrockRefusesTamperedFloodgate(t *testing.T) {
	fp := bedrockPanel(t, []byte("PK tampered"), strings.Repeat("ab", 32))
	var a bedrockAnswer
	if c := fp.admin.do("PUT", "/api/v1/servers/"+fp.id+"/bedrock", map[string]bool{"enabled": true}, &a); c != 422 || !strings.Contains(a.Detail, "checksum") {
		t.Fatalf("tampered: %d %+v", c, a)
	}
	if _, err := os.Stat(filepath.Join(fp.dir, "plugins", "floodgate-spigot.jar")); err == nil {
		t.Fatal("tampered jar installed")
	}
	if _, err := os.Stat(filepath.Join(fp.dir, "plugins", "floodgate", "key.pem")); err == nil {
		t.Fatal("key written although the install failed")
	}
	if v, _ := fp.st.Server(context.Background(), fp.id); v.Bedrock {
		t.Fatal("bedrock turned on although the install failed")
	}
}

func TestServerBedrockVanilla(t *testing.T) {
	fp := bedrockPanel(t, []byte("x"), "")
	ctx := context.Background()
	own, _ := fp.st.Server(ctx, fp.id)
	v := &store.Server{NodeID: own.NodeID, Name: "Plain", Runtime: "native", Software: "vanilla", Kind: "server",
		MCVersion: "26.3", MemoryMB: 1024, Port: 30011, InstallState: store.InstallInstalled}
	fp.st.CreateServer(ctx, v, "")
	os.MkdirAll(fp.srv.rt.Dir(v.ID), 0o755)
	var a bedrockAnswer
	if c := fp.viewer.do("GET", "/api/v1/servers/"+v.ID+"/bedrock", nil, &a); c != 200 || a.Plan.Supported || !strings.Contains(a.Plan.Reason, "Vanilla") {
		t.Fatalf("vanilla GET: %d %+v", c, a)
	}
	if c := fp.admin.do("PUT", "/api/v1/servers/"+v.ID+"/bedrock", map[string]bool{"enabled": true}, &a); c != 409 {
		t.Fatalf("vanilla PUT: %d", c)
	}
}

func TestFloodgatePlans(t *testing.T) {
	for sw, want := range map[string]string{
		"paper": "plugins/floodgate/key.pem", "purpur": "plugins/floodgate/key.pem", "velocity": "plugins/floodgate/key.pem",
		"fabric": "config/floodgate/key.pem", "neoforge": "config/floodgate/key.pem", "vanilla": "", "forge": "",
	} {
		p := floodgateFor(sw)
		if p.KeyPath != want || p.Supported != (want != "") {
			t.Errorf("%s: %+v", sw, p)
		}
	}
	if floodgateFor("velocity").Platform != "velocity" || floodgateFor("folia").Platform != "spigot" || floodgateFor("fabric").Source != "modrinth" {
		t.Error("platforms")
	}
}

func TestGeyserSettingsRoles(t *testing.T) {
	fp := bedrockPanel(t, []byte("x"), "")
	if c := fp.admin.do("POST", "/api/v1/users", map[string]string{
		"username": "olga", "display_name": "Olga", "role": "operator", "password": "a third good password",
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create operator: %d", c)
	}
	op := newClientLike(fp.admin)
	if c := op.do("POST", "/api/v1/auth/login", map[string]string{"username": "olga", "password": "a third good password"}, nil); c != 200 {
		t.Fatal("operator login")
	}
	for _, c := range []struct {
		who    *testPanel
		method string
		path   string
		want   int
	}{
		{fp.viewer, "GET", "/api/v1/settings/geyser", 403},
		{op, "GET", "/api/v1/settings/geyser", 403},
		{op, "PUT", "/api/v1/settings/geyser", 403},
		{op, "POST", "/api/v1/settings/geyser/update", 403},
		{op, "POST", "/api/v1/settings/geyser/restart", 403},
		{op, "GET", "/api/v1/settings/geyser/log", 403},
		{op, "PUT", "/api/v1/servers/" + fp.id + "/bedrock", 403},
		{fp.viewer, "GET", "/api/v1/bedrock/bedrockconnect.json", 403},
		{op, "GET", "/api/v1/bedrock/bedrockconnect.json", 200},
		{fp.viewer, "GET", "/api/v1/bedrock", 200},
		// no Geyser in this panel (no local node service)
		{fp.admin, "GET", "/api/v1/settings/geyser", 404},
	} {
		if got := c.who.do(c.method, c.path, map[string]any{}, nil); got != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, got, c.want)
		}
	}
}

func TestBedrockConnectList(t *testing.T) {
	fp := bedrockPanel(t, []byte("PK floodgate"), "")
	ctx := context.Background()
	if err := fp.st.UpdateServerSettings(ctx, fp.id, "Survival", "survival.example.com", 1024); err != nil {
		t.Fatal(err)
	}
	if c := fp.admin.do("PUT", "/api/v1/servers/"+fp.id+"/bedrock", map[string]bool{"enabled": true}, nil); c != 200 {
		t.Fatal(c)
	}
	own, _ := fp.st.Server(ctx, fp.id)
	other := &store.Server{NodeID: own.NodeID, Name: "Java only", Runtime: "native", Software: "paper", Kind: "server",
		MCVersion: "26.3", MemoryMB: 1024, Port: 30012, Hostname: "java.example.com", InstallState: store.InstallInstalled}
	fp.st.CreateServer(ctx, other, "")
	set := geyser.Defaults()
	set.Port = 19500
	geyser.SaveSettings(ctx, fp.st, set)

	res := fp.admin.raw("GET", "/api/v1/bedrock/bedrockconnect.json", "", nil)
	defer res.Body.Close()
	var list []map[string]any
	if err := json.NewDecoder(res.Body).Decode(&list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0]["name"] != "Survival" || list[0]["address"] != "survival.example.com" || list[0]["port"] != float64(19500) {
		t.Fatalf("list %v", list)
	}
	// the test panel's URL is http on loopback: no icon a console could load
	if _, ok := list[0]["iconUrl"]; ok {
		t.Fatalf("icon for a local panel: %v", list[0])
	}
	if !strings.Contains(res.Header.Get("Content-Disposition"), "attachment") {
		t.Fatal("not a download")
	}
	for in, want := range map[string]string{
		"https://panel.example.com":       "https://panel.example.com/icon-192.png",
		"https://panel.example.com/":      "https://panel.example.com/icon-192.png",
		"http://panel.example.com":        "",
		"https://localhost:8420":          "",
		"https://192.168.1.5":             "",
		"https://user:pw@panel.example.c": "",
	} {
		if got := publicIconURL(in); got != want {
			t.Errorf("publicIconURL(%q) = %q", in, got)
		}
	}
}

func TestBedrockStatus(t *testing.T) {
	fp := bedrockPanel(t, []byte("x"), "")
	ctx := context.Background()
	set := geyser.Defaults()
	set.MOTD = "&aHello\n&7Bedrock"
	geyser.SaveSettings(ctx, fp.st, set)
	fp.srv.SetProxy(nil, func(string) int { return 2 })
	fp.st.SetBedrock(ctx, fp.id, true)
	motd, online, max := fp.srv.BedrockStatus()
	if motd != "§aHello\n§7Bedrock" || online != 2 || max < 2 {
		t.Fatalf("%q %d %d", motd, online, max)
	}
}
