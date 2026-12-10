package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/store"
)

type profileAnswer struct {
	Found   bool     `json:"found"`
	Name    string   `json:"name"`
	UUIDs   []string `json:"uuids"`
	Servers []struct {
		ServerID    string `json:"server_id"`
		Whitelisted bool   `json:"whitelisted"`
		CanManage   bool   `json:"can_manage"`
		Sessions    int    `json:"sessions"`
	} `json:"servers"`
	Unreadable []struct {
		ServerID string `json:"server_id"`
		Error    string `json:"error"`
	} `json:"unreadable"`
}

func TestPlayerProfileRights(t *testing.T) {
	ap := newAccessPanel(t)
	ctx := context.Background()
	ap.srv.profile.builder.Mojang = nil // no lookups in tests
	const steve = "8667ba71-b85a-4004-af54-457a9734eed7"
	const hidden = "ec561538-f3fd-461d-aff5-086b22154bce"
	os.WriteFile(filepath.Join(ap.dir, "whitelist.json"), []byte(`[{"uuid":"`+steve+`","name":"Steve"}]`), 0o644)

	// a second server on the same node, and one on a node that is not connected
	first, _ := ap.st.Server(ctx, ap.id)
	other := &store.Server{NodeID: first.NodeID, Name: "Secret", Runtime: "native", Software: "paper", Kind: "server", MCVersion: "1.21.10", MemoryMB: 1024, Port: 30002, InstallState: store.InstallInstalled}
	if err := ap.st.CreateServer(ctx, other, ""); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(filepath.Dir(ap.dir), other.ID), 0o755)
	remote, err := ap.st.CreateNode(ctx, "far", []byte("tok"))
	if err != nil {
		t.Fatal(err)
	}
	far := &store.Server{NodeID: remote.ID, Name: "Far", Runtime: "native", Software: "paper", Kind: "server", MCVersion: "1.21.10", MemoryMB: 1024, Port: 30003, InstallState: store.InstallInstalled}
	if err := ap.st.CreateServer(ctx, far, ""); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ap.st.SeeKnownPlayer(ctx, store.KnownPlayer{ServerID: other.ID, Name: "Ghost", UUID: hidden, LastSeen: now})
	ap.st.AddPlayerSession(ctx, store.PlayerSession{ServerID: other.ID, Name: "Steve", UUID: steve, Start: now.Add(-time.Hour), End: now})

	// admin: both servers with Steve, and the far one as unreadable
	var p profileAnswer
	if c := ap.admin.do("GET", "/api/v1/players/profile?q=Steve", nil, &p); c != 200 {
		t.Fatalf("admin: %d", c)
	}
	byID := map[string]int{}
	for i, e := range p.Servers {
		byID[e.ServerID] = i
	}
	if !p.Found || len(p.Servers) != 2 || !p.Servers[byID[ap.id]].Whitelisted || !p.Servers[byID[ap.id]].CanManage || p.Servers[byID[other.ID]].Sessions != 1 ||
		len(p.Unreadable) != 1 || p.Unreadable[0].ServerID != far.ID {
		t.Fatalf("admin profile: %+v", p)
	}
	// viewer: reads, manages nothing
	if c := ap.clients[store.RoleViewer].do("GET", "/api/v1/players/profile?q=Steve", nil, &p); c != 200 || len(p.Servers) != 2 || p.Servers[0].CanManage || p.Servers[1].CanManage {
		t.Fatalf("viewer profile: %d %+v", c, p)
	}

	// a restricted operator assigned to the first server only
	op, opID := ap.clients[store.RoleOperator], ap.userIDs[store.RoleOperator]
	if c := ap.admin.do("PATCH", "/api/v1/users/"+opID, map[string]any{"restricted": true}, nil); c != 200 {
		t.Fatalf("restrict: %d", c)
	}
	if c := ap.admin.do("PUT", "/api/v1/servers/"+ap.id+"/access/"+opID, map[string]any{"rights": []string{"view"}}, nil); c != 200 {
		t.Fatalf("assign: %d", c)
	}
	if c := op.do("GET", "/api/v1/players/profile?q=Steve", nil, &p); c != 200 || len(p.Servers) != 1 || p.Servers[0].ServerID != ap.id || !p.Servers[0].CanManage || p.Servers[0].Sessions != 0 || len(p.Unreadable) != 0 {
		t.Fatalf("restricted profile: %d %+v", c, p)
	}
	// Ghost exists only on the other server: the same answer as nobody
	var ghost, nobody profileAnswer
	op.do("GET", "/api/v1/players/profile?q=Ghost", nil, &ghost)
	op.do("GET", "/api/v1/players/profile?q=Nobody", nil, &nobody)
	if ghost.Found || len(ghost.UUIDs) != 1 || nobody.Found || len(nobody.UUIDs) != 1 {
		t.Fatalf("hidden player leaked: %+v", ghost)
	}
	if c := op.do("GET", "/api/v1/players/profile?q="+hidden, nil, &ghost); c != 200 || ghost.Found || len(ghost.Servers) != 0 {
		t.Fatalf("hidden player by uuid: %+v", ghost)
	}
	if c := op.do("GET", "/api/v1/players/profile?q=not+a+name", nil, nil); c != 422 {
		t.Fatalf("bad query: %d", c)
	}
}
