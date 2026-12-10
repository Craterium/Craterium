package httpapi

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/crashwatch"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/crashinfo"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// a "java" that writes a crash report and exits with an error, like a
// server that runs out of memory at start
const crashingJava = `#!/bin/sh
mkdir -p crash-reports
cat > crash-reports/crash-2026-12-10_12.00.00-server.txt <<'END'
---- Minecraft Crash Report ----
Time: 2026-12-10 12:00:00
Description: Exception in server tick loop

java.lang.OutOfMemoryError: Java heap space
	at net.example.loot.Cache.fill(Cache.java:12) ~[LootTables-2.1.jar:?]
END
echo "java.lang.OutOfMemoryError: Java heap space"
exit 1
`

func TestCrashRestartFlow(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("needs /bin/sh")
	}
	java := filepath.Join(t.TempDir(), "java")
	if err := os.WriteFile(java, []byte(crashingJava), 0o755); err != nil {
		t.Fatal(err)
	}
	fp := newFilesPanel(t, protocol.JavaRuntime{Path: java, Major: 21})
	if err := fp.st.SetInstallResult(context.Background(), fp.id, store.InstallInstalled, "", "1.21.10", "1", 21, `{"jar":"server.jar"}`); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := notify.NewBus(64)
	reg := fp.srv.Nodes()
	cw := crashwatch.New(fp.st, func(nodeID string) crashwatch.Runtime {
		if rt := reg.For(nodeID); rt != nil {
			return rt
		}
		return nil
	}, bus, log)
	cw.SetBackoff(50 * time.Millisecond)
	sw := notify.NewServerWatch(bus)
	sw.OnCrash = cw.Crashed
	fp.srv.SetCrashWatch(cw)
	local := reg.For(reg.LocalID()).(nodes.Local)
	local.SetListener(func(id string, ev serverrt.Event) {
		if ev.Type == "state" {
			sw.Observe(id, string(ev.State))
			cw.State(id, ev.State)
		}
	})
	base := "/api/v1/servers/" + fp.id
	type view struct {
		State        string             `json:"state"`
		CrashRestart bool               `json:"crash_restart"`
		CrashMax     int                `json:"crash_max"`
		CrashWindow  int                `json:"crash_window_minutes"`
		AutoRestart  *crashwatch.Status `json:"auto_restart"`
		LastCrash    *crashwatch.Brief  `json:"last_crash"`
	}
	var sv view
	if c := fp.admin.do("GET", base, nil, &sv); c != 200 || !sv.CrashRestart || sv.CrashMax != 3 || sv.CrashWindow != 10 || sv.AutoRestart != nil {
		t.Fatalf("defaults: %d %+v", c, sv)
	}
	// settings: validated, the settings right
	if c := fp.admin.do("PATCH", base, map[string]any{"crash_max": 0}, nil); c != http.StatusUnprocessableEntity {
		t.Fatalf("crash_max 0: %d", c)
	}
	if c := fp.admin.do("PATCH", base, map[string]any{"crash_window_minutes": 2000}, nil); c != http.StatusUnprocessableEntity {
		t.Fatalf("window: %d", c)
	}
	if c := fp.viewer.do("PATCH", base, map[string]any{"crash_restart": false}, nil); c != http.StatusForbidden {
		t.Fatalf("viewer changed it: %d", c)
	}
	if c := fp.admin.do("PATCH", base, map[string]any{"crash_max": 2, "crash_window_minutes": 5}, &sv); c != 200 || sv.CrashMax != 2 || sv.CrashWindow != 5 {
		t.Fatalf("save: %d %+v", c, sv)
	}

	var prob struct {
		Detail string `json:"detail"`
	}
	if c := fp.admin.do("POST", base+"/power", map[string]string{"action": "start"}, &prob); c != 200 {
		t.Fatalf("start: %d %s", c, prob.Detail)
	}
	// start, crash, restart, crash, restart, crash: gave up after 3 crashes
	wait := func(state string) {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			fp.admin.do("GET", base, nil, &sv)
			if sv.AutoRestart != nil && sv.AutoRestart.State == state {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("never %s: %+v", state, sv)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	wait("gave_up")
	if sv.State != "crashed" || sv.AutoRestart.Crashes != 3 || !strings.Contains(sv.AutoRestart.Reason, "3 crashes in 5 minutes") {
		t.Fatalf("gave up: %+v %+v", sv, sv.AutoRestart)
	}
	if sv.LastCrash == nil || sv.LastCrash.Title != "Out of memory (Java heap)" {
		t.Fatalf("last crash %+v", sv.LastCrash)
	}
	var cv struct {
		Analysis *crashwatch.Analysis `json:"analysis"`
		Restart  *crashwatch.Status   `json:"restart"`
	}
	if c := fp.viewer.do("GET", base+"/crash", nil, &cv); c != 200 || cv.Analysis == nil || cv.Restart == nil {
		t.Fatalf("crash: %d %+v", c, cv)
	}
	if cv.Analysis.File != "crash-reports/crash-2026-12-10_12.00.00-server.txt" || cv.Analysis.Culprit == nil || cv.Analysis.Culprit.Name != "LootTables" {
		t.Fatalf("analysis %+v", cv.Analysis)
	}
	// notifications: each crash (the notifier coalesces them) and one crash loop
	var crashes, loops int
	for done := false; !done; {
		select {
		case ev := <-bus.Events():
			switch ev.Type {
			case notify.ServerStartFailed, notify.ServerCrashed:
				crashes++
				if !strings.Contains(ev.Message, "Out of memory") {
					t.Errorf("message %q", ev.Message)
				}
			case notify.ServerCrashLoop:
				loops++
			}
		default:
			done = true
		}
	}
	if crashes != 3 || loops != 1 {
		t.Errorf("crashes %d, loops %d", crashes, loops)
	}
	// the console says what happened
	snap, _, unsub := local.Subscribe(fp.id)
	unsub()
	all := strings.Join(snap.History, "\n")
	for _, want := range []string{"Restarting after a crash (1 of 2) in 0 s", "Starting again after a crash (2 of 2)", "Gave up after 3 crashes in 5 minutes"} {
		if !strings.Contains(all, want) {
			t.Errorf("console lacks %q", want)
		}
	}

	// a pending restart is canceled by Stop
	if c := fp.admin.do("PATCH", base, map[string]any{"crash_max": 5}, nil); c != 200 {
		t.Fatal(c)
	}
	cw.SetBackoff(time.Hour)
	if c := fp.admin.do("POST", base+"/power", map[string]string{"action": "start"}, nil); c != 200 {
		t.Fatalf("start: %d", c)
	}
	wait("scheduled")
	if c := fp.admin.do("POST", base+"/power", map[string]string{"action": "stop"}, &sv); c != 200 || sv.AutoRestart != nil {
		t.Fatalf("stop: %d %+v", c, sv.AutoRestart)
	}
	if c := fp.admin.do("POST", base+"/power", map[string]string{"action": "stop"}, nil); c != http.StatusConflict {
		t.Fatalf("second stop: %d", c)
	}
	actions, _ := fp.st.AuditActions(context.Background(), fp.id)
	for _, want := range []string{"server.restart_canceled", "server.crash_settings", "server.crash_restart", "server.crash_gave_up"} {
		if !slices.Contains(actions, want) {
			t.Errorf("audit lacks %s: %v", want, actions)
		}
	}
}

func TestRedactCrash(t *testing.T) {
	a := &crashwatch.Analysis{File: "crash-reports/crash-1.txt"}
	a.Description = "Exception in server tick loop"
	a.Matches = []crashinfo.Match{{Rule: "x", Line: "password=hunter2"}}
	got := redactCrash(a, false)
	if got.Matches[0].Line != "password=********" || got.File == "" {
		t.Fatalf("masked: %+v", got)
	}
	if a.Matches[0].Line != "password=hunter2" {
		t.Fatal("the original changed")
	}
	got = redactCrash(a, true)
	if got.Matches[0].Line != "" || got.Description != "" || got.File != "" || got.Matches[0].Rule != "x" {
		t.Fatalf("secret file: %+v", got)
	}
}
