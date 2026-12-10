package httpapi

import (
	"context"
	"slices"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
)

func TestServerActivity(t *testing.T) {
	ap := newAccessPanel(t)
	ctx := context.Background()
	for _, a := range []string{"server.start", "server.command", "file.write", "server.access", "sftp.login", "backup.created", "something.new"} {
		ap.st.Audit(ctx, ap.userIDs[store.RoleAdmin], a, ap.id, "detail of "+a)
	}
	ap.st.Audit(ctx, "", "server.start", "another-server", "")
	type page struct {
		Entries []struct{ Action, Group, Detail string }
		Next    string
		Groups  []string
	}
	actions := func(c *testPanel, q string) ([]string, page) {
		var p page
		if code := c.do("GET", "/api/v1/servers/"+ap.id+"/activity"+q, nil, &p); code != 200 {
			t.Fatalf("activity%s: %d", q, code)
		}
		var out []string
		for _, e := range p.Entries {
			out = append(out, e.Action)
		}
		slices.Sort(out)
		return out, p
	}
	// a viewer sees power and lifecycle only
	if got, _ := actions(ap.viewer, ""); !slices.Equal(got, []string{"server.start"}) {
		t.Errorf("viewer: %v", got)
	}
	// console and file rights add their groups
	if err := ap.st.SetGrant(ctx, ap.id, ap.userIDs[store.RoleViewer], []string{store.RightConsole, store.RightFilesRead}); err != nil {
		t.Fatal(err)
	}
	if got, _ := actions(ap.viewer, ""); !slices.Equal(got, []string{"file.write", "server.command", "server.start"}) {
		t.Errorf("granted viewer: %v", got)
	}
	// operators: no access or SFTP entries
	if got, _ := actions(ap.clients[store.RoleOperator], ""); slices.Contains(got, "server.access") || slices.Contains(got, "sftp.login") || !slices.Contains(got, "backup.created") {
		t.Errorf("operator: %v", got)
	}
	// admins: everything for this server, including actions no group knows
	got, p := actions(ap.admin, "")
	if len(got) != 7 || !slices.Contains(p.Groups, "access") {
		t.Errorf("admin: %v %v", got, p.Groups)
	}
	if got, _ := actions(ap.admin, "?group=console"); !slices.Equal(got, []string{"server.command"}) {
		t.Errorf("admin console group: %v", got)
	}
	// a group the user lacks shows nothing, an unknown one is refused
	if got, _ := actions(ap.viewer, "?group=access"); len(got) != 0 {
		t.Errorf("viewer access group: %v", got)
	}
	if code := ap.viewer.do("GET", "/api/v1/servers/"+ap.id+"/activity?group=nope", nil, nil); code != 422 {
		t.Errorf("unknown group: %d", code)
	}
	// paging
	_, p1 := actions(ap.admin, "?limit=4")
	if len(p1.Entries) != 4 || p1.Next == "" {
		t.Fatalf("page 1: %+v", p1)
	}
	_, p2 := actions(ap.admin, "?limit=4&before="+p1.Next)
	if len(p2.Entries) != 3 || p2.Next != "" {
		t.Errorf("page 2: %+v", p2)
	}
}
