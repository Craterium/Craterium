package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/craterapi"
)

// fakeCrateriumAPI serves one proxy software whose jar has no sha256.
func fakeCrateriumAPI(t *testing.T) *httptest.Server {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/software":
			json.NewEncoder(w).Encode(map[string]any{"items": []craterapi.Software{{ID: "velocity", Name: "Velocity", Category: "proxy", DownloadsAvailable: true}}})
		case strings.HasSuffix(r.URL.Path, "/dl"):
			w.Write([]byte("proxy jar"))
		case strings.Contains(r.URL.Path, "/builds/"):
			json.NewEncoder(w).Encode(craterapi.Build{Software: "velocity", Version: "3.4.0", ID: "500", JavaMin: 21,
				DefaultArtifact: "server", Artifacts: []craterapi.Artifact{{Name: "server", FileName: "velocity.jar", DownloadURL: "/dl"}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

// Security review L8: a jar without a sha256 is installed only after an
// admin confirmed it, per install (create, reinstall).
func TestUnverifiedDownloadNeedsConfirmation(t *testing.T) {
	ip := newImportPanel(t)
	api := fakeCrateriumAPI(t)
	if err := ip.st.SetSettings(t.Context(), map[string]string{store.SettingCrateriumAPI: api.URL}); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"name": "Proxy", "node_id": ip.nodeID, "runtime": "native", "software": "velocity", "version": "3.4.0", "memory_mb": 512}
	var refused struct{ Code, Detail string }
	if c := ip.admin.do("POST", "/api/v1/servers", body, &refused); c != 409 || refused.Code != codeUnverified || !strings.Contains(refused.Detail, "velocity.jar") {
		t.Fatalf("unconfirmed create: %d %+v", c, refused)
	}
	if list, _ := ip.st.Servers(t.Context()); len(list) != 0 {
		t.Fatalf("a server was created: %+v", list)
	}
	body["allow_unverified"] = true
	var v struct{ ID string }
	if c := ip.admin.do("POST", "/api/v1/servers", body, &v); c != 201 {
		t.Fatalf("confirmed create: %d", c)
	}
	srv := ip.waitInstalled(t, v.ID)
	if srv.InstallState != store.InstallInstalled {
		t.Fatalf("install: %+v", srv)
	}
	if acts, _ := ip.st.AuditFor(t.Context(), v.ID, 5); len(acts) == 0 || !strings.Contains(acts[len(acts)-1].Detail, "unverified download confirmed") {
		t.Errorf("audit: %+v", acts)
	}

	// reinstall asks again
	if c := ip.admin.do("POST", "/api/v1/servers/"+v.ID+"/reinstall", map[string]any{}, &refused); c != 409 || refused.Code != codeUnverified {
		t.Fatalf("unconfirmed reinstall: %d %+v", c, refused)
	}
	if c := ip.admin.do("POST", "/api/v1/servers/"+v.ID+"/reinstall", map[string]any{"allow_unverified": true}, nil); c != 202 {
		t.Fatalf("confirmed reinstall: %d", c)
	}
	ip.waitInstalled(t, v.ID)
}
