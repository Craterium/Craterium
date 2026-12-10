package crashinfo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSamples(t *testing.T) {
	cases := []struct {
		file      string
		kind      string
		rule      string // top cause ("" = none)
		culprit   string // "" = none
		permanent bool
		crashed   bool
		stop      bool
		contains  []string // in title, explanation or fix of the top cause
	}{
		{file: "vanilla-watchdog.txt", kind: KindCrashReport, rule: "watchdog", crashed: true, contains: []string{"60.00"}},
		{file: "paper-watchdog.log", kind: KindLog, rule: "watchdog_paper", culprit: "net.example.shops", crashed: true},
		{file: "paper-oom.log", kind: KindLog, rule: "oom_heap", crashed: true},
		{file: "java-too-old.log", kind: KindLog, rule: "java_too_old", permanent: true, crashed: true, contains: []string{"Java 21", "Java 17"}},
		{file: "port-in-use.log", kind: KindLog, rule: "port_in_use", crashed: true, contains: []string{"31007"}},
		{file: "eula.log", kind: KindLog, rule: "eula", permanent: true, crashed: true},
		{file: "fabric-missing-dep.log", kind: KindLog, rule: "mod_missing_dep", culprit: "Lithostitched", permanent: true, crashed: true, contains: []string{"fabric-api"}},
		{file: "forge-missing-dep.txt", kind: KindCrashReport, rule: "forge_missing_dep", culprit: "mowziesmobs", permanent: true, crashed: true, contains: []string{"geckolib", "[4.2,)"}},
		{file: "neoforge-mixin.txt", kind: KindCrashReport, rule: "mixin_generic", culprit: "Better Spawns", permanent: true, crashed: true, contains: []string{"betterspawns"}},
		{file: "fabric-mixin.txt", kind: KindCrashReport, rule: "mixin_injection", culprit: "chunkpregen", permanent: true, crashed: true},
		{file: "ticking-entity.txt", kind: KindCrashReport, rule: "ticking_entity", culprit: "villagerplus", crashed: true, contains: []string{"minecraft:villager", "120.50, 68.00, -332.50"}},
		{file: "paper-cme.txt", kind: KindCrashReport, rule: "concurrent_modification", culprit: "SimpleRegions", crashed: true},
		{file: "hs_err_pid4121.log", kind: KindJVM, rule: "jvm_native_crash", crashed: true, contains: []string{"libnative-noise.so"}},
		{file: "hs_err_pid77.log", kind: KindJVM, rule: "native_memory", crashed: true},
		{file: "stop-command.log", kind: KindLog, rule: "concurrent_modification", culprit: "ExampleShops", stop: true},
		{file: "level-dat.log", kind: KindLog, rule: "level_dat", permanent: true, crashed: true},
		{file: "forge-client-only.txt", kind: KindCrashReport, rule: "client_only_mod", culprit: "Nice Menus", permanent: true, crashed: true},
		{file: "docker-oom.log", kind: KindLog, rule: "docker_oom", crashed: true, contains: []string{"5120 MB"}},
		{file: "chunk.log", kind: KindLog, rule: "chunk_corrupt", crashed: true},
		{file: "plugin-dependency.log", kind: KindLog, rule: "plugin_missing_dep", culprit: "ExampleShops", crashed: false, contains: []string{"Vault"}},
	}
	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join("testdata", c.file))
			if err != nil {
				t.Fatal(err)
			}
			r := Analyze(string(b))
			if r.Kind != c.kind {
				t.Errorf("kind = %q, want %q", r.Kind, c.kind)
			}
			got := ""
			if m := r.Cause(); m != nil {
				got = m.Rule
			}
			if got != c.rule {
				t.Fatalf("cause = %q, want %q (matches %+v)", got, c.rule, r.Matches)
			}
			cul := ""
			if r.Culprit != nil {
				cul = r.Culprit.Name
			}
			if cul != c.culprit {
				t.Errorf("culprit = %q, want %q (%+v)", cul, c.culprit, r.Culprit)
			}
			if r.Permanent() != c.permanent {
				t.Errorf("permanent = %v, want %v", r.Permanent(), c.permanent)
			}
			if r.Crashed != c.crashed {
				t.Errorf("crashed = %v, want %v", r.Crashed, c.crashed)
			}
			if r.StopRequested != c.stop {
				t.Errorf("stop requested = %v, want %v", r.StopRequested, c.stop)
			}
			if m := r.Cause(); m != nil {
				all := m.Title + "\n" + m.Explanation + "\n" + m.Fix
				for _, s := range c.contains {
					if !strings.Contains(all, s) {
						t.Errorf("%q missing in %q", s, all)
					}
				}
				for _, s := range []string{"{", "}", "  "} {
					if strings.Contains(all, s) {
						t.Errorf("unfilled template or double space %q in %q", s, all)
					}
				}
				if m.Line == "" {
					t.Error("no evidence line")
				}
			}
			if r.Summary() == "" {
				t.Error("empty summary")
			}
		})
	}
}

func TestReportFields(t *testing.T) {
	b, _ := os.ReadFile("testdata/paper-cme.txt")
	r := Analyze(string(b))
	if r.Time != "2026-12-08 19:30:12" || r.Description != "Exception in server tick loop" || r.Exception != "java.util.ConcurrentModificationException" {
		t.Errorf("fields: %+v", r)
	}
	if r.MinecraftVersion != "1.21.4" || !strings.HasPrefix(r.JavaVersion, "21.0.5") {
		t.Errorf("versions: %q %q", r.MinecraftVersion, r.JavaVersion)
	}
	b, _ = os.ReadFile("testdata/hs_err_pid4121.log")
	r = Analyze(string(b))
	if !strings.HasPrefix(r.Description, "SIGSEGV") || !strings.Contains(r.Exception, "libnative-noise.so") || r.Time != "Tue Dec  9 03:55:02 2026 UTC" {
		t.Errorf("jvm fields: %+v", r)
	}
}

func TestLogColoursAndNewest(t *testing.T) {
	lines := []string{
		"\x1b[31m[10:00:00] [Server thread/ERROR]: java.lang.OutOfMemoryError: Java heap space\x1b[0m",
		"[10:00:05] [Server thread/INFO]: Stopping the server",
	}
	r := AnalyzeLog(lines)
	if r.Crashed || !r.StopRequested {
		t.Errorf("an error before /stop is no crash: %+v", r)
	}
	r = AnalyzeLog(append(lines, "Exception in thread \"main\" java.lang.OutOfMemoryError: Java heap space"))
	if !r.Crashed || r.StopRequested {
		t.Errorf("an error after /stop is a crash: %+v", r)
	}
	if r.Exception != "java.lang.OutOfMemoryError: Java heap space" {
		t.Errorf("exception %q", r.Exception)
	}
	if r := AnalyzeLog([]string{"[10:00:00] [Server thread/INFO]: Done (3.2s)!"}); r.Crashed || r.Cause() != nil {
		t.Errorf("clean log: %+v", r)
	}
}

func TestUnknownCrashKeepsException(t *testing.T) {
	text := "---- Minecraft Crash Report ----\nTime: 2026-12-01 10:00:00\nDescription: Exception in server tick loop\n\njava.lang.IllegalArgumentException: bad value\n\tat net.example.x.Y.z(Y.java:1) ~[Widgets-1.0.jar:?]\n"
	r := Analyze(text)
	if r.Cause() != nil || r.Exception != "java.lang.IllegalArgumentException: bad value" || r.Culprit == nil || r.Culprit.Name != "Widgets" {
		t.Fatalf("%+v", r)
	}
	if s := r.Summary(); !strings.Contains(s, "IllegalArgumentException") || !strings.Contains(s, "plugin Widgets") {
		t.Errorf("summary %q", s)
	}
}

func TestRulesCompileAndFill(t *testing.T) {
	ids := map[string]bool{}
	for _, r := range Rules {
		if r.ID == "" || ids[r.ID] {
			t.Errorf("rule id %q empty or twice", r.ID)
		}
		ids[r.ID] = true
		if r.Title == "" || r.Explain == "" || r.Fix == "" || r.Pattern == nil {
			t.Errorf("rule %s incomplete", r.ID)
		}
		// every {name} has a group or a fallback
		groups := map[string]bool{}
		for _, n := range r.Pattern.SubexpNames() {
			groups[n] = true
		}
		for _, d := range r.Details {
			for _, n := range d.SubexpNames() {
				groups[n] = true
			}
		}
		for _, s := range []string{r.Title, r.Explain, r.Fix} {
			for _, m := range fieldRe.FindAllStringSubmatch(s, -1) {
				if !groups[m[1]] && !strings.Contains(m[0], "|") && r.Derive == nil {
					t.Errorf("rule %s: {%s} has no group and no fallback", r.ID, m[1])
				}
			}
		}
	}
	if len(Rules) < 25 {
		t.Errorf("only %d rules", len(Rules))
	}
}

func TestFileNames(t *testing.T) {
	if !IsCrashReport("crash-2026-12-09_21.14.03-server.txt") || !IsCrashReport("crash-2026-12-09_21.14.03-fml.txt") || IsCrashReport("latest.log") {
		t.Error("IsCrashReport")
	}
	if !IsJVMError("hs_err_pid4121.log") || IsJVMError("hs_err.txt") {
		t.Error("IsJVMError")
	}
}

func TestHugeInputBounded(t *testing.T) {
	big := "---- Minecraft Crash Report ----\nDescription: x\n\n" + strings.Repeat("\tat a.b.C.d(C.java:1)\n", 400000)
	r := Analyze(big)
	if r.Kind != KindCrashReport {
		t.Fatal(r.Kind)
	}
	lines := make([]string, 100000)
	for k := range lines {
		lines[k] = "line"
	}
	if r := AnalyzeLog(lines); r.Crashed {
		t.Error("crashed")
	}
}

func FuzzAnalyze(f *testing.F) {
	for _, n := range []string{"paper-cme.txt", "hs_err_pid77.log", "stop-command.log"} {
		b, _ := os.ReadFile(filepath.Join("testdata", n))
		f.Add(string(b))
	}
	f.Fuzz(func(t *testing.T, s string) {
		r := Analyze(s)
		_ = r.Summary()
	})
}

func BenchmarkAnalyzeReport(b *testing.B) {
	data, _ := os.ReadFile("testdata/paper-cme.txt")
	for b.Loop() {
		Analyze(string(data))
	}
}

func BenchmarkAnalyzeBig(b *testing.B) {
	big := "---- Minecraft Crash Report ----\nDescription: x\n\n" + strings.Repeat("\tat a.b.C.d(C.java:1) ~[Some-1.0.jar:?]\n", 50000)
	for b.Loop() {
		Analyze(big)
	}
}
