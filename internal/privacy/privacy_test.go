package privacy

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// fakeRT serves every server from a folder of its own, like nodes.Local.
type fakeRT struct {
	dir   string
	state serverrt.State
}

func (f *fakeRT) root(id string) *os.Root {
	r, err := os.OpenRoot(filepath.Join(f.dir, id))
	if err != nil {
		panic(err)
	}
	return r
}
func (f *fakeRT) Status(string) (serverrt.State, time.Time) { return f.state, time.Time{} }
func (f *fakeRT) FileOp(ctx context.Context, id, op string, params, out any) error {
	root := f.root(id)
	defer root.Close()
	raw, _ := json.Marshal(params)
	res, err := fileops.DoContext(ctx, root, op, raw)
	if err != nil || out == nil {
		return err
	}
	b, _ := json.Marshal(res)
	return json.Unmarshal(b, out)
}
func (f *fakeRT) Upload(_ context.Context, id, p string, r io.Reader) (int64, error) {
	root := f.root(id)
	defer root.Close()
	return fileops.Upload(root, p, r)
}
func (f *fakeRT) Download(_ context.Context, id string, paths []string, w io.Writer) error {
	root := f.root(id)
	defer root.Close()
	return fileops.WriteDownload(root, paths, w)
}

const (
	steveUUID = "8667ba71-b85a-4004-af54-457a9734eed7"
	alexUUID  = "ec561538-f3fd-461d-aff5-086b22154bce"
)

func write(t *testing.T, base, p, content string) {
	t.Helper()
	p = filepath.Join(base, p)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gz(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.String()
}

func ungz(t *testing.T, p string) string {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r)
	return string(b)
}

func setup(t *testing.T) (*Service, *fakeRT, []*store.Server, string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	rt := &fakeRT{dir: t.TempDir(), state: serverrt.StateStopped}
	v := &store.Server{ID: "srv1", Name: "Survival", NodeID: "local"}
	base := filepath.Join(rt.dir, v.ID)
	write(t, base, "whitelist.json", `[{"uuid":"`+steveUUID+`","name":"Steve"},{"uuid":"`+alexUUID+`","name":"Alex"}]`)
	write(t, base, "ops.json", `[{"uuid":"`+steveUUID+`","name":"Steve","level":4,"bypassesPlayerLimit":false}]`)
	write(t, base, "banned-players.json", `[{"uuid":"`+steveUUID+`","name":"Steve","created":"x","source":"y","expires":"forever","reason":"z"}]`)
	write(t, base, "usercache.json", `[{"name":"Steve","uuid":"`+steveUUID+`","expiresOn":"x"},{"name":"Alex","uuid":"`+alexUUID+`","expiresOn":"x"}]`)
	write(t, base, "world/playerdata/"+steveUUID+".dat", "nbt-steve")
	write(t, base, "world/stats/"+steveUUID+".json", "{}")
	write(t, base, "world/playerdata/"+alexUUID+".dat", "nbt-alex")
	write(t, base, "plugins/Essentials/userdata/"+steveUUID+".yml", "money: 5")
	write(t, base, "logs/latest.log", "[12:00:01] [Server thread/INFO]: Steve[/203.0.113.7:51234] logged in with entity id 1\n"+
		"[12:00:02] [Server thread/INFO]: <Steve> hi Alex\n[12:00:03] [Server thread/INFO]: <Alex> hello\n[12:00:04] [Server thread/INFO]: Steven joined\n")
	write(t, base, "logs/2026-01-01-1.log.gz", gz("[10:00:00] [Server thread/INFO]: UUID of player Steve is "+steveUUID+"\n[10:00:01] [Server thread/INFO]: Alex left\n"))
	write(t, base, "logs/2026-01-02-1.log.gz", gz("[10:00:00] [Server thread/INFO]: Alex[/[2001:db8::7]:5555] logged in\n"))
	s := New(st, func(string) Runtime { return rt }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return s, rt, []*store.Server{v}, base
}

func TestFindExportErase(t *testing.T) {
	s, rt, servers, base := setup(t)
	ctx := context.Background()

	if _, err := s.Find(ctx, servers, "no spaces please"); err != ErrBadPlayer {
		t.Fatalf("bad query: %v", err)
	}
	rep, err := s.Find(ctx, servers, "steve")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rep.Player.UUIDs, ","), steveUUID) || len(rep.Player.Names) != 1 {
		t.Fatalf("identity: %+v", rep.Player)
	}
	sr := rep.Servers[0]
	if len(sr.Files) != 3 || len(sr.Lists) != 4 || sr.Logs != 3 || sr.Running {
		t.Fatalf("report: %+v", sr)
	}
	// by UUID finds the name too
	if r2, _ := s.Find(ctx, servers, strings.ReplaceAll(steveUUID, "-", "")); len(r2.Player.Names) != 1 || r2.Player.Names[0] != "Steve" {
		t.Fatalf("by uuid: %+v", r2.Player)
	}

	var buf bytes.Buffer
	if err := s.Export(ctx, servers, rep.Player, &buf); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		r, _ := f.Open()
		b, _ := io.ReadAll(r)
		got[f.Name] = string(b)
	}
	dir := "Survival (srv1)/"
	if got[dir+"files/world/playerdata/"+steveUUID+".dat"] != "nbt-steve" || got["README.txt"] == "" {
		t.Fatalf("export files: %v", keys(got))
	}
	logs := got[dir+"logs.txt"]
	if strings.Count(logs, "\n") != 3 || strings.Contains(logs, "<Alex> hello") || strings.Contains(logs, "Steven") {
		t.Fatalf("export log lines:\n%s", logs)
	}
	if strings.Contains(got[dir+"lists.json"], "Alex") || !strings.Contains(got[dir+"lists.json"], "banned-players.json") {
		t.Fatalf("export lists: %s", got[dir+"lists.json"])
	}

	// a running server is left alone
	rt.state = serverrt.StateRunning
	if res := s.Erase(ctx, servers, rep.Player, EraseOptions{Logs: true}); res[0].Skipped == "" || res[0].Files != 0 {
		t.Fatalf("erase while running: %+v", res)
	}
	rt.state = serverrt.StateStopped
	res := s.Erase(ctx, servers, rep.Player, EraseOptions{Logs: true})
	if r := res[0]; r.Error != "" || r.Files != 3 || r.Entries != 3 || r.LogFiles != 2 || r.LogLines != 3 {
		t.Fatalf("erase: %+v", res)
	}
	for _, p := range []string{"world/playerdata/" + steveUUID + ".dat", "plugins/Essentials/userdata/" + steveUUID + ".yml"} {
		if _, err := os.Stat(filepath.Join(base, p)); !os.IsNotExist(err) {
			t.Fatalf("%s still there", p)
		}
	}
	if _, err := os.Stat(filepath.Join(base, "world/playerdata/"+alexUUID+".dat")); err != nil {
		t.Fatal("another player's data was removed")
	}
	read := func(p string) string { b, _ := os.ReadFile(filepath.Join(base, p)); return string(b) }
	if w := read("whitelist.json"); strings.Contains(w, "Steve") || !strings.Contains(w, "Alex") {
		t.Fatalf("whitelist: %s", w)
	}
	if !strings.Contains(read("banned-players.json"), "Steve") {
		t.Fatal("the ban went without Bans")
	}
	latest := read("logs/latest.log")
	if strings.Contains(latest, "Steve[") || strings.Contains(latest, "203.0.113.7") || !strings.Contains(latest, "[erased][/[ip]] logged in") ||
		!strings.Contains(latest, "<Alex> hello") || !strings.Contains(latest, "Steven joined") || !strings.Contains(latest, "[12:00:01]") {
		t.Fatalf("latest.log:\n%s", latest)
	}
	if l := ungz(t, filepath.Join(base, "logs/2026-01-01-1.log.gz")); strings.Contains(l, steveUUID) || !strings.Contains(l, "Alex left") {
		t.Fatalf("rotated log:\n%s", l)
	}
	if l := ungz(t, filepath.Join(base, "logs/2026-01-02-1.log.gz")); !strings.Contains(l, "2001:db8::7") {
		t.Fatalf("a log without the player changed:\n%s", l)
	}
	// nothing left to find, apart from the kept ban
	rep2, _ := s.Find(ctx, servers, "Steve")
	if sr := rep2.Servers[0]; len(sr.Files) != 0 || len(sr.Lists) != 1 {
		t.Fatalf("after erase: %+v", sr)
	}
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestRedactIPs(t *testing.T) {
	m := newMatcher(Identity{Names: []string{"Bob"}})
	for in, want := range map[string]string{
		"[12:34:56] Bob[/10.0.0.1:1234] logged in":        "[12:34:56] [erased][/[ip]] logged in",
		"[12:34:56] Bob[/[2001:db8::1]:25565] logged in":  "[12:34:56] [erased][/[[ip]]:25565] logged in",
		"[12:34:56] Bob[/[fe80:0:0:0:1:2:3:4]] logged in": "[12:34:56] [erased][/[[ip]]] logged in",
		"[12:34:56] <Bob> my time is 10:20:30":            "[12:34:56] <[erased]> my time is 10:20:30",
	} {
		if got := m.redact(in); got != want {
			t.Errorf("redact(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOfflineUUID(t *testing.T) {
	// what Java's UUID.nameUUIDFromBytes("OfflinePlayer:Notch") gives
	if got := OfflineUUID("Notch"); got != "b50ad385-829d-3141-a216-7e7d7539ba7f" {
		t.Fatalf("got %s", got)
	}
}

func TestRetention(t *testing.T) {
	s, _, servers, base := setup(t)
	ctx := context.Background()
	_ = servers
	s.st.Audit(ctx, "", "login", "password", "203.0.113.0")
	s.st.Audit(ctx, "", "server.start", "srv1", "")
	old := time.Now().Add(-40 * 24 * time.Hour)
	os.Chtimes(filepath.Join(base, "logs/2026-01-01-1.log.gz"), old, old)

	if err := Save(ctx, s.st, Settings{SignInDays: -1}); err == nil {
		t.Fatal("negative days saved")
	}
	// defaults: sign-ins 90 days, nothing else
	s.now = func() time.Time { return time.Now().Add(100 * 24 * time.Hour) }
	res, err := s.Purge(ctx)
	if err != nil || res.SignIns != 1 || res.Audit != 0 || res.LogFiles != 0 {
		t.Fatalf("defaults: %+v %v", res, err)
	}
	if err := Save(ctx, s.st, Settings{AuditDays: 30, LogDays: 30}); err != nil {
		t.Fatal(err)
	}
	s.now = time.Now
	if res, _ := s.Purge(ctx); res.Audit != 0 || res.LogFiles != 0 {
		t.Fatalf("nothing old yet: %+v", res)
	}
	s.now = func() time.Time { return time.Now().Add(31 * 24 * time.Hour) }
	res, err = s.Purge(ctx)
	if err != nil || res.Audit != 1 {
		t.Fatalf("audit: %+v %v", res, err)
	}
	// log files (the store above has no servers, so directly)
	n, err := s.purgeLogs(ctx, servers[0], time.Now().Add(-30*24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("log purge: %d %v", n, err)
	}
	for _, p := range []string{"logs/latest.log", "logs/2026-01-02-1.log.gz"} {
		if _, err := os.Stat(filepath.Join(base, p)); err != nil {
			t.Fatalf("%s was removed", p)
		}
	}
}
