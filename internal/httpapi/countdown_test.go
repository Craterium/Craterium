package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/countdown"
	"github.com/Craterium/Craterium/internal/federation"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/protocol"
)

// a "java" that runs until "stop", writes every console command to
// cmds.txt and answers "list" with the number in the file "players"
const consoleJava = `#!/bin/sh
echo 'Done (0.1s)! For help, type "help"'
while IFS= read -r line; do
  echo "$line" >> cmds.txt
  case "$line" in
    stop) exit 0 ;;
    list)
      n=$(cat players 2>/dev/null || echo 1)
      if [ "$n" = 0 ]; then echo "There are 0 of a max of 20 players online:"; else echo "There are $n of a max of 20 players online: Steve"; fi ;;
  esac
done
`

type countdownView struct {
	State     string            `json:"state"`
	Countdown *countdown.Status `json:"countdown"`
	Notice    string            `json:"notice"`
}

func newCountdownPanel(t *testing.T) (*filesPanel, *countdown.Service) {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("needs /bin/sh")
	}
	java := filepath.Join(t.TempDir(), "java")
	if err := os.WriteFile(java, []byte(consoleJava), 0o755); err != nil {
		t.Fatal(err)
	}
	fp := newFilesPanel(t, protocol.JavaRuntime{Path: java, Major: 21})
	if err := fp.st.SetInstallResult(context.Background(), fp.id, store.InstallInstalled, "", "1.21.10", "1", 21, `{"jar":"server.jar"}`); err != nil {
		t.Fatal(err)
	}
	cd := countdown.New(fp.st, fp.srv.bk, slog.New(slog.NewTextHandler(io.Discard, nil)))
	cd.SetTick(10*time.Millisecond, 20*time.Second)
	cd.Online = fp.srv.OnlineCount
	fp.srv.playerSvc.ListTTL = 0 // every check asks the console again
	fp.srv.SetCountdown(cd)
	fp.srv.sched.Countdown = cd
	t.Cleanup(func() {
		cd.Cancel(fp.id, "")
		cd.Wait()
		// servers outlive the panel: end the fake one with the test
		if err := fp.srv.rt.Kill(fp.id); err == nil {
			fp.srv.rt.WaitStopped(fp.id, 5*time.Second)
		}
	})
	return fp, cd
}

func (fp *filesPanel) waitState(t *testing.T, want string) countdownView {
	t.Helper()
	var sv countdownView
	deadline := time.Now().Add(20 * time.Second)
	for {
		fp.admin.do("GET", "/api/v1/servers/"+fp.id, nil, &sv)
		if sv.State == want {
			return sv
		}
		if time.Now().After(deadline) {
			t.Fatalf("never %s: %+v", want, sv)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (fp *filesPanel) consoleCommands() string {
	b, _ := os.ReadFile(filepath.Join(fp.dir, "cmds.txt"))
	return string(b)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("never: %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPowerWithWarning(t *testing.T) {
	fp, cd := newCountdownPanel(t)
	base := "/api/v1/servers/" + fp.id
	var prob struct {
		Detail string `json:"detail"`
	}
	if c := fp.admin.do("POST", base+"/power", map[string]any{"action": "start"}, &prob); c != 200 {
		t.Fatalf("start: %d %s", c, prob.Detail)
	}
	fp.waitState(t, "running")

	// bad requests
	for _, body := range []map[string]any{
		{"action": "kill", "warn_seconds": 60},
		{"action": "start", "warn_seconds": 60},
		{"action": "restart", "warn_seconds": countdown.MaxSeconds + 1},
		{"action": "restart", "warn_seconds": -1},
	} {
		if c := fp.admin.do("POST", base+"/power", body, nil); c != http.StatusUnprocessableEntity {
			t.Fatalf("%v: %d", body, c)
		}
	}

	// a 15 minute warning (150 ms a "second" here, so it runs long enough to look at)
	cd.SetTick(150*time.Millisecond, 20*time.Second)
	var sv countdownView
	if c := fp.admin.do("POST", base+"/power", map[string]any{"action": "restart", "warn_seconds": 900}, &sv); c != 200 {
		t.Fatalf("restart with a warning: %d", c)
	}
	if sv.Countdown == nil || sv.Countdown.Action != "restart" || sv.Countdown.By != "Alice" || sv.Countdown.Seconds != 900 || sv.State != "running" {
		t.Fatalf("answer %+v %+v", sv, sv.Countdown)
	}
	waitFor(t, "the first warning", func() bool {
		return strings.Contains(fp.consoleCommands(), `tellraw @a {"text":"Server restarts in 15 minutes.","color":"gold"}`)
	})
	// one countdown per server; backups wait for it
	if c := fp.admin.do("POST", base+"/power", map[string]any{"action": "stop", "warn_seconds": 60}, &prob); c != http.StatusConflict || !strings.Contains(prob.Detail, "already counting down") {
		t.Fatalf("second countdown: %d %q", c, prob.Detail)
	}
	if c := fp.admin.do("POST", base+"/backups", map[string]any{}, nil); c != http.StatusConflict {
		t.Fatalf("backup during the countdown: %d", c)
	}
	// cancel needs the power right
	fp.grantViewer(t, "view")
	if c := fp.viewer.do("DELETE", base+"/countdown", nil, nil); c != http.StatusForbidden {
		t.Fatalf("viewer cancels: %d", c)
	}
	if c := fp.admin.do("DELETE", base+"/countdown", nil, &sv); c != 200 || sv.Countdown != nil {
		t.Fatalf("cancel: %d %+v", c, sv.Countdown)
	}
	if c := fp.admin.do("DELETE", base+"/countdown", nil, nil); c != http.StatusConflict {
		t.Fatalf("cancel again: %d", c)
	}
	waitFor(t, "the cancel message", func() bool { return strings.Contains(fp.consoleCommands(), "Restart canceled.") })
	if !fp.audited(t, "server.countdown") || !fp.audited(t, "server.countdown_canceled") {
		t.Fatal("countdown not audited")
	}

	// Stop with a warning, then Stop "now" does it at once
	if c := fp.admin.do("POST", base+"/power", map[string]any{"action": "stop", "warn_seconds": 300}, &sv); c != 200 || sv.Countdown == nil || sv.Countdown.Action != "stop" {
		t.Fatalf("stop with a warning: %d %+v", c, sv.Countdown)
	}
	if c := fp.admin.do("POST", base+"/power", map[string]any{"action": "stop"}, &sv); c != 200 {
		t.Fatalf("stop now: %d", c)
	}
	fp.waitState(t, "stopped")
	waitFor(t, "the stop audit", func() bool { return fp.audited(t, "server.stop") })
	entries, _ := fp.st.AuditFor(context.Background(), fp.id, 20)
	found := false
	for _, e := range entries {
		if e.Action == "server.stop" && strings.Contains(e.Detail, "now, by Alice") {
			found = true
		}
	}
	if !found {
		t.Fatalf("audit %+v", entries)
	}

	// nobody online: no countdown, it restarts at once and says so
	cd.SetTick(10*time.Millisecond, 20*time.Second)
	os.Remove(filepath.Join(fp.dir, "cmds.txt"))
	fp.admin.do("POST", base+"/power", map[string]any{"action": "start"}, nil)
	fp.waitState(t, "running")
	os.WriteFile(filepath.Join(fp.dir, "players"), []byte("0\n"), 0o644)
	if c := fp.admin.do("POST", base+"/power", map[string]any{"action": "restart", "warn_seconds": 300}, &sv); c != 200 || sv.Countdown != nil || !strings.Contains(sv.Notice, "Nobody is online") {
		t.Fatalf("restart with nobody online: %d %+v", c, sv)
	}
	if strings.Contains(fp.consoleCommands(), "tellraw") {
		t.Errorf("warned an empty server: %q", fp.consoleCommands())
	}
	fp.waitState(t, "running")
}

func TestBulkWithWarning(t *testing.T) {
	fp, cd := newCountdownPanel(t)
	base := "/api/v1/servers/" + fp.id
	fp.admin.do("POST", base+"/power", map[string]any{"action": "start"}, nil)
	fp.waitState(t, "running")
	cd.SetTick(100*time.Millisecond, 20*time.Second)
	var out struct {
		Results []bulkResult `json:"results"`
	}
	if c := fp.admin.do("POST", "/api/v1/servers/bulk", map[string]any{"ids": []string{fp.id}, "action": "restart", "warn_seconds": 60}, &out); c != 200 || !out.Results[0].OK {
		t.Fatalf("bulk restart: %d %+v", c, out)
	}
	var sv countdownView
	fp.admin.do("GET", base, nil, &sv)
	if sv.Countdown == nil || sv.Countdown.Action != "restart" {
		t.Fatalf("no countdown: %+v", sv)
	}
	if c := fp.admin.do("POST", "/api/v1/servers/bulk", map[string]any{"ids": []string{fp.id}, "action": "command", "warn_seconds": 60, "command": "say x"}, nil); c != 422 {
		t.Fatalf("warning on a command: %d", c)
	}
	// bulk stop now hurries the countdown, and it stops instead
	if c := fp.admin.do("POST", "/api/v1/servers/bulk", map[string]any{"ids": []string{fp.id}, "action": "stop"}, &out); c != 200 || !out.Results[0].OK {
		t.Fatalf("bulk stop: %d %+v", c, out)
	}
	fp.waitState(t, "stopped")
}

func TestScheduledRestartShowsAndCancels(t *testing.T) {
	fp, cd := newCountdownPanel(t)
	base := "/api/v1/servers/" + fp.id
	fp.admin.do("POST", base+"/power", map[string]any{"action": "start"}, nil)
	fp.waitState(t, "running")
	cd.SetTick(100*time.Millisecond, 20*time.Second)
	var sch struct{ ID string }
	if c := fp.admin.do("POST", base+"/schedules", map[string]any{"name": "Nightly", "kind": "restart", "cron": "0 4 * * *", "enabled": true, "warn_seconds": 300}, &sch); c != 201 {
		t.Fatalf("create schedule: %d", c)
	}
	if c := fp.admin.do("POST", base+"/schedules/"+sch.ID+"/run", nil, nil); c != 202 && c != 200 && c != 204 {
		t.Fatalf("run: %d", c)
	}
	var sv countdownView
	waitFor(t, "the scheduled countdown", func() bool {
		fp.admin.do("GET", base, nil, &sv)
		return sv.Countdown != nil
	})
	if sv.Countdown.Source != "schedule" || sv.Countdown.By != "Nightly" {
		t.Fatalf("countdown %+v", sv.Countdown)
	}
	if c := fp.admin.do("DELETE", base+"/countdown", nil, nil); c != 200 {
		t.Fatalf("cancel: %d", c)
	}
	fp.srv.sched.Wait()
	s, err := fp.st.Schedule(context.Background(), sch.ID)
	if err != nil || s.LastStatus != store.RunSkipped || !strings.Contains(s.LastError, "canceled during the countdown by Alice") {
		t.Fatalf("schedule %+v %v", s, err)
	}
	if sv := fp.waitState(t, "running"); sv.Countdown != nil {
		t.Fatal("countdown left")
	}
}

func TestWarnSettings(t *testing.T) {
	fp := newFilesPanel(t)
	var out struct {
		RestartText        string `json:"restart_text"`
		DefaultRestartText string `json:"default_restart_text"`
	}
	if c := fp.admin.do("GET", "/api/v1/settings/warnings", nil, &out); c != 200 || out.DefaultRestartText != countdown.DefaultRestartText {
		t.Fatalf("get: %d %+v", c, out)
	}
	for _, bad := range []string{"§cRestart in {time}", "a\nb", strings.Repeat("x", countdown.MaxText+1)} {
		if c := fp.admin.do("PUT", "/api/v1/settings/warnings", map[string]any{"restart_text": bad}, nil); c != 422 {
			t.Fatalf("%q: %d", bad, c)
		}
	}
	if c := fp.admin.do("PUT", "/api/v1/settings/warnings", map[string]any{"restart_text": " Neustart in {time}. "}, &out); c != 200 || out.RestartText != "Neustart in {time}." {
		t.Fatalf("put: %d %+v", c, out)
	}
	if c := fp.viewer.do("PUT", "/api/v1/settings/warnings", map[string]any{"restart_text": "x"}, nil); c != 403 {
		t.Fatalf("viewer: %d", c)
	}
}

func TestCountdownThroughShare(t *testing.T) {
	if !federation.Allowed("DELETE", "countdown") || !federation.Allowed("POST", "power") {
		t.Fatal("the countdown routes are not on the federation surface")
	}
	sp := newSharedPanels(t)
	rec := sp.recipient
	code, _ := sp.share(t, "Friends", "power")
	added, c := sp.add(t, code, true)
	if c != 201 && c != 200 {
		t.Fatalf("add: %d", c)
	}
	lid := added.ID
	// the owner's server JSON carries "countdown" (null), so the recipient's UI offers warnings
	var raw map[string]any
	if c := rec.admin.do("GET", "/api/v1/servers/"+lid, nil, &raw); c != 200 {
		t.Fatalf("get: %d", c)
	}
	if _, ok := raw["countdown"]; !ok {
		t.Fatalf("no countdown field through the share: %v", raw)
	}
	// the request reaches the owner and is checked there
	var prob struct {
		Detail string `json:"detail"`
	}
	if c := rec.admin.do("POST", "/api/v1/servers/"+lid+"/power", map[string]any{"action": "restart", "warn_seconds": 9999}, &prob); c != 422 {
		t.Fatalf("validated on the owner: %d %q", c, prob.Detail)
	}
	if c := rec.admin.do("DELETE", "/api/v1/servers/"+lid+"/countdown", nil, &prob); c != http.StatusConflict || !strings.Contains(prob.Detail, "No countdown") {
		t.Fatalf("cancel through the share: %d %q", c, prob.Detail)
	}
}
