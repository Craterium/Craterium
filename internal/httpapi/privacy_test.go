package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/privacy"
	"github.com/Craterium/Craterium/internal/store"
)

func TestPrivacyAPI(t *testing.T) {
	ap := newAccessPanel(t)
	ap.srv.SetPrivacy(privacy.New(ap.st, func(id string) privacy.Runtime {
		if rt := ap.srv.nodes.For(id); rt != nil {
			return rt
		}
		return nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil))))
	viewer := ap.clients[store.RoleViewer]
	ctx := context.Background()

	// settings: admins only
	if c := viewer.do("GET", "/api/v1/settings/privacy", nil, nil); c != 403 {
		t.Fatalf("viewer reads privacy settings: %d", c)
	}
	var set privacy.Settings
	if c := ap.admin.do("GET", "/api/v1/settings/privacy", nil, &set); c != 200 || set != privacy.Defaults {
		t.Fatalf("defaults: %d %+v", c, set)
	}
	if c := ap.admin.do("PUT", "/api/v1/settings/privacy", map[string]int{"signin_days": 30, "log_days": 99999}, nil); c != 422 {
		t.Fatalf("too long: %d", c)
	}
	if c := ap.admin.do("PUT", "/api/v1/settings/privacy", map[string]int{"signin_days": 30, "log_days": 14}, &set); c != 200 || set.LogDays != 14 {
		t.Fatalf("save: %d %+v", c, set)
	}
	if c := ap.admin.do("POST", "/api/v1/settings/privacy/purge", nil, nil); c != 200 {
		t.Fatalf("purge now: %d", c)
	}

	// the player tool
	uuid := "8667ba71-b85a-4004-af54-457a9734eed7"
	os.MkdirAll(filepath.Join(ap.dir, "world", "playerdata"), 0o755)
	os.WriteFile(filepath.Join(ap.dir, "world", "playerdata", uuid+".dat"), []byte("nbt"), 0o644)
	os.WriteFile(filepath.Join(ap.dir, "usercache.json"), []byte(`[{"name":"Steve","uuid":"`+uuid+`","expiresOn":"x"}]`), 0o644)
	if c := viewer.do("POST", "/api/v1/privacy/players/find", map[string]string{"player": "Steve"}, nil); c != 403 {
		t.Fatalf("viewer finds players: %d", c)
	}
	if c := ap.admin.do("POST", "/api/v1/privacy/players/find", map[string]string{"player": "not a name!"}, nil); c != 422 {
		t.Fatalf("bad name: %d", c)
	}
	var rep privacy.Report
	if c := ap.admin.do("POST", "/api/v1/privacy/players/find", map[string]any{"player": "steve", "servers": []string{ap.id}}, &rep); c != 200 ||
		len(rep.Servers) != 1 || len(rep.Servers[0].Files) != 1 || len(rep.Servers[0].Lists) != 1 {
		t.Fatalf("find: %d %+v", c, rep)
	}
	res := ap.admin.raw("GET", "/api/v1/privacy/players/export?player=Steve&server="+ap.id, "", nil)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if res.StatusCode != 200 || err != nil || len(zr.File) < 3 {
		t.Fatalf("export: %d %v", res.StatusCode, err)
	}
	var er struct {
		Servers []privacy.EraseResult `json:"servers"`
	}
	if c := ap.admin.do("POST", "/api/v1/privacy/players/erase", map[string]any{"player": "Steve", "servers": []string{ap.id}, "logs": true}, &er); c != 200 ||
		len(er.Servers) != 1 || er.Servers[0].Files != 1 || er.Servers[0].Error != "" {
		t.Fatalf("erase: %d %+v", c, er)
	}
	if _, err := os.Stat(filepath.Join(ap.dir, "world", "playerdata", uuid+".dat")); !os.IsNotExist(err) {
		t.Fatal("player data still there")
	}
	for _, a := range []string{"privacy.export", "privacy.erase"} {
		list, _ := ap.st.QueryAudit(ctx, store.AuditQuery{Actions: []string{a}, Limit: 5})
		if len(list) != 1 || strings.Contains(list[0].Detail, "Steve") {
			t.Fatalf("%s audit: %+v", a, list)
		}
	}

	// account export, then deleting the account
	op := ap.clients[store.RoleOperator]
	opID := ap.userIDs[store.RoleOperator]
	var acc struct {
		Account  map[string]any   `json:"account"`
		Sessions []map[string]any `json:"sessions"`
		Activity []map[string]any `json:"activity"`
	}
	if c := op.do("GET", "/api/v1/account/export", nil, &acc); c != 200 || acc.Account["username"] != "olga" || len(acc.Sessions) == 0 || len(acc.Activity) == 0 {
		t.Fatalf("account export: %d %+v", c, acc)
	}
	if c := ap.admin.do("PUT", "/api/v1/servers/"+ap.id+"/access/"+opID, map[string]any{"rights": []string{"settings"}}, nil); c != 200 {
		t.Fatalf("grant: %d", c)
	}
	if c := ap.admin.do("DELETE", "/api/v1/users/"+opID, nil, nil); c != 204 {
		t.Fatalf("delete: %d", c)
	}
	all, _ := ap.st.QueryAudit(ctx, store.AuditQuery{Actions: []string{"login", "user.created", "user.deleted", "server.access"}, Limit: 100})
	for _, e := range all {
		if (e.UserID == opID || e.Target == opID || e.Action == "server.access") && (strings.Contains(e.Detail, "olga") || strings.Contains(e.Detail, ".")) {
			t.Fatalf("not anonymised: %+v", e)
		}
	}
}
