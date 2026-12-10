// Package crashinfo reads why a Minecraft server crashed: a crash report
// (crash-reports/crash-*.txt), a JVM fatal error log (hs_err_pid*.log) or the
// last lines of the server's log. It returns the report's time, description
// and exception, the plugin or mod that most likely caused it, and the known
// causes it matched (Rules), each with a plain explanation and a fix.
//
// The package only uses the standard library and knows nothing about the
// panel, so other programs can use it as is.
package crashinfo

import (
	"regexp"
	"slices"
	"strings"
)

// Kinds of input.
const (
	KindCrashReport = "crash_report"
	KindJVM         = "jvm_error"
	KindLog         = "log"
)

const (
	// MaxInput bounds the text that is read; a crash report is a few hundred
	// KB at most (Forge lists every mod), the rest of a longer one is noise.
	// Matching every rule over it takes well under a second.
	MaxInput = 512 << 10
	// maxFrames bounds the stack lines searched for a culprit.
	maxFrames = 3000
	// LogLines is how many of the last log lines are read.
	LogLines = 300
	// jvmHeadLines: an hs_err file lists threads and memory maps after its
	// header; only the header names the cause.
	jvmHeadLines = 200
	// maxMatches bounds the causes returned.
	maxMatches = 5
	maxLine    = 300
)

// Result is what was found.
type Result struct {
	Kind string `json:"kind"`
	// Time is as the report writes it (the node's local time, no zone).
	Time        string `json:"time,omitempty"`
	Description string `json:"description,omitempty"`
	// Exception is the first line of the exception (class and message).
	Exception        string `json:"exception,omitempty"`
	MinecraftVersion string `json:"minecraft_version,omitempty"`
	JavaVersion      string `json:"java_version,omitempty"`
	// Culprit is the plugin or mod that most likely caused it, or nil.
	Culprit *Culprit `json:"culprit,omitempty"`
	// Matches are the known causes found, most specific first.
	Matches []Match `json:"matches"`
	// Crashed: the text shows a crash. Always true for crash reports and
	// JVM errors; for a log, a cause was found after the last stop command.
	Crashed bool `json:"crashed"`
	// StopRequested: a log whose last word is a stop command (/stop in game,
	// "stop" in the console) and no crash after it.
	StopRequested bool `json:"stop_requested,omitempty"`
}

// Culprit names a plugin or mod.
type Culprit struct {
	Kind string `json:"kind"` // plugin, mod
	Name string `json:"name"`
	// ID is the mod id when known (Forge, NeoForge, Fabric).
	ID string `json:"id,omitempty"`
	// Via says how it was found.
	Via string `json:"via"`
}

// Match is one rule that matched.
type Match struct {
	Rule        string `json:"rule"`
	Title       string `json:"title"`
	Explanation string `json:"explanation"`
	Fix         string `json:"fix"`
	// Line is the line of the input that matched.
	Line string `json:"line"`
	// Permanent: the same thing happens on every start; restarting does not help.
	Permanent bool `json:"permanent,omitempty"`
	// Minor: the server usually keeps running (a plugin that failed to load).
	Minor bool `json:"minor,omitempty"`

	culprit *Culprit // named by the matched line
}

// Cause is the most likely cause, or nil when no rule matched.
func (r *Result) Cause() *Match {
	if len(r.Matches) == 0 {
		return nil
	}
	return &r.Matches[0]
}

// Permanent reports whether the most likely cause comes back on every start.
func (r *Result) Permanent() bool {
	c := r.Cause()
	return c != nil && c.Permanent
}

// Summary is one short line for a notification: the cause, the culprit and
// the fix, or the exception when no rule matched.
func (r *Result) Summary() string {
	var b strings.Builder
	if c := r.Cause(); c != nil {
		b.WriteString("Likely cause: " + c.Title + ".")
		if r.Culprit != nil {
			b.WriteString(" Probably " + r.Culprit.Kind + " " + r.Culprit.Name + ".")
		}
		b.WriteString(" " + firstSentence(c.Fix))
	} else {
		if r.Exception != "" {
			b.WriteString(clip(r.Exception, 160))
		} else if r.Description != "" {
			b.WriteString(r.Description + ".")
		}
		if r.Culprit != nil {
			b.WriteString(" Probably " + r.Culprit.Kind + " " + r.Culprit.Name + ".")
		}
	}
	return strings.TrimSpace(b.String())
}

func firstSentence(s string) string {
	if i := strings.Index(s, ". "); i > 0 {
		return s[:i+1]
	}
	return s
}

// Detect tells the kind of a text.
func Detect(text string) string {
	head := text[:min(len(text), 4096)]
	switch {
	case strings.Contains(head, "---- Minecraft Crash Report ----"):
		return KindCrashReport
	case strings.Contains(head, "A fatal error has been detected by the Java Runtime Environment"),
		strings.Contains(head, "There is insufficient memory for the Java Runtime Environment to continue"):
		return KindJVM
	}
	return KindLog
}

// IsCrashReport reports whether a file name is a Minecraft crash report
// (crash-2026-12-09_21.14.03-server.txt; Forge adds -fml).
func IsCrashReport(name string) bool {
	return strings.HasPrefix(name, "crash-") && strings.HasSuffix(name, ".txt")
}

// IsJVMError reports whether a file name is a JVM fatal error log.
func IsJVMError(name string) bool {
	return strings.HasPrefix(name, "hs_err_pid") && strings.HasSuffix(name, ".log")
}

// Analyze reads a crash report, a JVM error log or a log, as Detect tells.
func Analyze(text string) Result {
	text = normalize(text)
	switch Detect(text) {
	case KindCrashReport:
		if len(text) > MaxInput {
			text = text[:MaxInput]
		}
		return analyzeReport(text)
	case KindJVM:
		lines := strings.Split(text, "\n")
		return analyzeJVM(strings.Join(lines[:min(len(lines), jvmHeadLines)], "\n"))
	}
	return AnalyzeLog(strings.Split(text, "\n"))
}

// AnalyzeLog reads the last LogLines lines of a server's output. Terminal
// colour codes are removed.
func AnalyzeLog(lines []string) Result {
	if len(lines) > LogLines {
		lines = lines[len(lines)-LogLines:]
	}
	clean := make([]string, len(lines))
	for k, l := range lines {
		clean[k] = strings.TrimRight(ansiRe.ReplaceAllString(l, ""), "\r")
	}
	text := strings.Join(clean, "\n")
	if len(text) > MaxInput {
		text = text[len(text)-MaxInput:]
	}
	r := Result{Kind: KindLog}
	ms, last := match(text, true)
	r.Matches = ms
	stop := -1
	for _, loc := range stopRe.FindAllStringIndex(text, -1) {
		stop = loc[0]
	}
	r.Crashed = last > stop
	r.StopRequested = stop >= 0 && !r.Crashed
	r.Exception = firstException(clean)
	r.Culprit = culprit(r.Matches, nil, frames(clean))
	return r
}

var (
	ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	// a stop someone asked for: vanilla answers /stop with "Stopping the
	// server"; Paper logs who ran it
	stopRe = regexp.MustCompile(`(?m)Stopping the server\s*$|issued server command: /(?:minecraft:)?(?:stop|restart)\b|^> ?(?:stop|end|shutdown)\s*$`)
	// the exception line in a log: java.lang.Foo: message, or Caused by:
	excRe = regexp.MustCompile(`^(?:Caused by: )?((?:[a-z][\w$]*\.)+[A-Z][\w$]*(?:Exception|Error|Throwable)\b.*)$`)
)

func normalize(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.TrimPrefix(s, "\ufeff")
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && cut < len(s) && s[cut]&0xc0 == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

func analyzeReport(text string) Result {
	r := Result{Kind: KindCrashReport, Crashed: true}
	lines := strings.Split(text, "\n")
	for k, l := range lines {
		t := strings.TrimSpace(l)
		switch {
		case r.Time == "" && strings.HasPrefix(t, "Time: "):
			r.Time = strings.TrimPrefix(t, "Time: ")
		case r.Description == "" && strings.HasPrefix(t, "Description: "):
			r.Description = strings.TrimPrefix(t, "Description: ")
			for _, n := range lines[k+1:] {
				n = strings.TrimSpace(n)
				if n == "" {
					continue
				}
				if !strings.HasPrefix(n, "at ") {
					r.Exception = clip(n, maxLine)
				}
				break
			}
		case r.MinecraftVersion == "" && strings.HasPrefix(t, "Minecraft Version: "):
			r.MinecraftVersion = strings.TrimPrefix(t, "Minecraft Version: ")
		case r.JavaVersion == "" && strings.HasPrefix(t, "Java Version: "):
			r.JavaVersion = strings.TrimPrefix(t, "Java Version: ")
		}
	}
	r.Matches, _ = match(text, false)
	// the stack of the exception, before the walkthrough repeats parts of it
	head := lines
	for k, l := range lines {
		if strings.HasPrefix(l, "A detailed walkthrough of the error") {
			head = lines[:k]
			break
		}
	}
	r.Culprit = culprit(r.Matches, suspected(lines), frames(head))
	return r
}

func analyzeJVM(text string) Result {
	r := Result{Kind: KindJVM, Crashed: true}
	lines := strings.Split(text, "\n")
	for k, l := range lines {
		t := strings.TrimSpace(strings.TrimPrefix(l, "#"))
		switch {
		case r.Description == "" && (strings.HasPrefix(t, "SIG") || strings.HasPrefix(t, "EXCEPTION_") || strings.HasPrefix(t, "There is insufficient memory") || strings.HasPrefix(t, "Internal Error") || strings.HasPrefix(t, "Out of Memory Error")):
			r.Description = clip(t, maxLine)
		case r.JavaVersion == "" && strings.HasPrefix(t, "JRE version: "):
			r.JavaVersion = strings.TrimPrefix(t, "JRE version: ")
		case r.Exception == "" && strings.HasPrefix(t, "Problematic frame:"):
			if k+1 < len(lines) {
				r.Exception = clip(strings.TrimSpace(strings.TrimPrefix(lines[k+1], "#")), maxLine)
			}
		case r.Time == "" && strings.HasPrefix(t, "Time: "):
			r.Time = strings.TrimSpace(strings.SplitN(strings.TrimPrefix(t, "Time: "), " elapsed", 2)[0])
		}
	}
	r.Matches, _ = match(text, false)
	return r
}

// firstException is the last exception line in a log (the newest).
func firstException(lines []string) string {
	for k := len(lines) - 1; k >= 0; k-- {
		l := strings.TrimSpace(stripLogPrefix(lines[k]))
		if m := excRe.FindStringSubmatch(l); m != nil {
			return clip(m[1], maxLine)
		}
	}
	return ""
}

// stripLogPrefix removes "[12:00:00] [Server thread/ERROR]: " and the like.
var logPrefixRe = regexp.MustCompile(`^\[[^\]]*\] \[[^\]]*\](?: \[[^\]]*\])?: `)

func stripLogPrefix(l string) string { return logPrefixRe.ReplaceAllString(l, "") }

// match runs every rule over text. For logs the newest occurrence counts.
// It returns the matches, most specific first, and the offset of the newest
// match that is not Minor (-1: none).
func match(text string, newest bool) ([]Match, int) {
	type hit struct {
		m        Match
		prio     int
		at       int
		ruleSort int
	}
	var hits []hit
	last := -1
	for k := range Rules {
		rule := &Rules[k]
		var loc []int
		if newest {
			all := rule.Pattern.FindAllStringSubmatchIndex(text, -1)
			if len(all) == 0 {
				continue
			}
			loc = all[len(all)-1]
		} else if loc = rule.Pattern.FindStringSubmatchIndex(text); loc == nil {
			continue
		}
		vals := map[string]string{}
		for gi, name := range rule.Pattern.SubexpNames() {
			if name != "" && loc[2*gi] >= 0 {
				vals[name] = strings.TrimSpace(text[loc[2*gi]:loc[2*gi+1]])
			}
		}
		for _, d := range rule.Details {
			if m := d.FindStringSubmatch(text); m != nil {
				for gi, name := range d.SubexpNames() {
					if name != "" && vals[name] == "" {
						vals[name] = strings.TrimSpace(m[gi])
					}
				}
			}
		}
		if rule.Derive != nil {
			rule.Derive(vals)
		}
		if !rule.Minor && loc[0] > last {
			last = loc[0]
		}
		hits = append(hits, hit{m: Match{
			Rule:        rule.ID,
			Title:       fill(rule.Title, vals),
			Explanation: fill(rule.Explain, vals),
			Fix:         fill(rule.Fix, vals),
			Line:        clip(lineAt(text, loc[0]), maxLine),
			Permanent:   rule.Permanent,
			Minor:       rule.Minor,
		}, prio: rule.Priority, at: loc[0], ruleSort: k})
		if c := vals["plugin"]; c != "" {
			hits[len(hits)-1].m.culprit = &Culprit{Kind: "plugin", Name: c, Via: "error message"}
		} else if c := vals["mod"]; c != "" {
			hits[len(hits)-1].m.culprit = &Culprit{Kind: "mod", Name: c, Via: "error message"}
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int {
		if a.prio != b.prio {
			return b.prio - a.prio
		}
		return a.ruleSort - b.ruleSort
	})
	out := make([]Match, 0, min(len(hits), maxMatches))
	for _, h := range hits[:min(len(hits), maxMatches)] {
		out = append(out, h.m)
	}
	return out, last
}

func lineAt(text string, off int) string {
	start := strings.LastIndexByte(text[:off], '\n') + 1
	end := strings.IndexByte(text[off:], '\n')
	if end < 0 {
		end = len(text)
	} else {
		end += off
	}
	return strings.TrimSpace(stripLogPrefix(text[start:end]))
}

var fieldRe = regexp.MustCompile(`\{([a-z_]+)(?:\|([^}]*))?\}`)

// fill replaces {name} with a value from the match and {name|text} with the
// value or text.
func fill(tmpl string, vals map[string]string) string {
	out := fieldRe.ReplaceAllStringFunc(tmpl, func(s string) string {
		m := fieldRe.FindStringSubmatch(s)
		if v := vals[m[1]]; v != "" {
			return v
		}
		return m[2]
	})
	return strings.TrimSpace(strings.Join(strings.Fields(out), " "))
}

// ---- culprits ----

var (
	// Paper and Spigot name the jar of a frame: "~[EssentialsX-2.21.0.jar:?]"
	jarFrameRe = regexp.MustCompile(`\[([^\[\]/:]+\.jar):[^\]]*\]`)
	// Forge and NeoForge: "at TRANSFORMER/create@0.5.1.f/com.simibubi..."
	forgeFrameRe = regexp.MustCompile(`\b(?:TRANSFORMER|MOD|PLUGIN|GAME|SERVICE|LAYER PLUGIN)/([a-z][a-z0-9_]{1,63})@`)
	// Fabric's Mixin puts the mod id into injected handler names:
	// handler$zza000$sodium$onTick
	mixinFrameRe = regexp.MustCompile(`\$[a-z]{3}\d{3}\$([a-z][a-z0-9_]{1,63})\$`)
	jarNameRe    = regexp.MustCompile(`^(.+?)[-_ ]v?\d[\w.+\-]*\.jar$`)
	suspectRe    = regexp.MustCompile(`^\s*Suspected Mods?:\s*(.*)$`)
	suspectModRe = regexp.MustCompile(`^\s*([^,()]+?)\s*\(([a-z0-9_\-]+)\)(?:,\s*Version:.*)?$`)
)

// libraries and the server itself are never the culprit
var notCulprits = []string{
	"paper", "purpur", "folia", "pufferfish", "leaf", "spigot", "craftbukkit", "bukkit", "server", "minecraft", "patched",
	"mojang", "authlib", "brigadier", "datafixerupper", "netty", "guava", "gson", "log4j", "slf4j", "fastutil", "commons",
	"jopt", "asm", "adventure", "snakeyaml", "jline", "jansi", "oshi", "jna", "lz4", "kotlin", "velocity", "bungeecord",
	"waterfall", "forge", "neoforge", "minecraftforge", "fml", "fmlcore", "fmlloader", "javafmllanguage", "javafml",
	"lowcodelanguage", "mclanguage", "mixin", "mixinextras", "sponge", "fabric", "fabricloader", "fabric_loader",
	"knot", "modlauncher", "bootstraplauncher", "securejarhandler", "eventbus", "coremods", "java", "jdk", "sun",
	"unknown", "?", "na", "app", "launcher", "quilt", "quilt_loader", "byte-buddy", "bytebuddy", "caffeine",
}

func isLibrary(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return true
	}
	for _, l := range notCulprits {
		if n == l || strings.HasPrefix(n, l+"-") || strings.HasPrefix(n, l+"_") || strings.HasPrefix(n, l+".") {
			return true
		}
	}
	return false
}

// frames finds plugins and mods named in stack frames, top of the stack first.
func frames(lines []string) []Culprit {
	var out []Culprit
	seen := map[string]bool{}
	add := func(c Culprit) {
		key := c.Kind + "/" + strings.ToLower(c.Name)
		if !seen[key] {
			seen[key] = true
			out = append(out, c)
		}
	}
	var pkgs []Culprit
	for _, l := range lines[:min(len(lines), maxFrames)] {
		t := strings.TrimSpace(stripLogPrefix(l))
		if !strings.HasPrefix(t, "at ") {
			// a thread dump (Paper's watchdog) prints bare frames
			if m := bareFrameRe.FindStringSubmatch(t); m != nil {
				if p := codePackage(m[1]); p != "" && len(pkgs) == 0 {
					pkgs = append(pkgs, Culprit{Kind: "package", Name: p, Via: "thread dump"})
				}
			}
			continue
		}
		if m := frameClassRe.FindStringSubmatch(t); m != nil && len(pkgs) == 0 {
			if p := codePackage(m[1]); p != "" {
				pkgs = append(pkgs, Culprit{Kind: "package", Name: p, Via: "stack trace"})
			}
		}
		if m := jarFrameRe.FindStringSubmatch(t); m != nil {
			name := m[1]
			if mm := jarNameRe.FindStringSubmatch(name); mm != nil {
				name = mm[1]
			} else {
				name = strings.TrimSuffix(name, ".jar")
			}
			if !isLibrary(name) {
				add(Culprit{Kind: "plugin", Name: name, Via: "stack trace"})
			}
			continue
		}
		if m := forgeFrameRe.FindStringSubmatch(t); m != nil && !isLibrary(m[1]) {
			add(Culprit{Kind: "mod", Name: m[1], ID: m[1], Via: "stack trace"})
			continue
		}
		if m := mixinFrameRe.FindStringSubmatch(t); m != nil && !isLibrary(m[1]) {
			add(Culprit{Kind: "mod", Name: m[1], ID: m[1], Via: "stack trace (mixin)"})
		}
	}
	// no plugin or mod named: the first code that is not the server's own
	// or a common library, by its package
	return append(out, pkgs...)
}

var (
	// "at [loader/][module@version/]net.example.Foo.bar(Foo.java:1)"
	frameClassRe = regexp.MustCompile(`^at (?:[^\s/()]+/)*([A-Za-z_][\w$]*(?:\.[A-Za-z_][\w$]*)+)\.[\w$<>]+\(`)
	bareFrameRe  = regexp.MustCompile(`^(?:[^\s/()]+/)*([A-Za-z_][\w$]*(?:\.[A-Za-z_][\w$]*)+)\.[\w$<>]+\([\w$.]*(?::\d+)?\)$`)
	// packages of the JDK, the servers and their libraries
	knownPackages = []string{
		"java.", "javax.", "jdk.", "sun.", "com.sun.", "net.minecraft.", "com.mojang.", "io.papermc.", "org.bukkit.",
		"org.spigotmc.", "com.destroystokyo.", "co.aikar.", "org.purpurmc.", "ca.spottedleaf.", "io.netty.", "com.google.",
		"org.apache.", "it.unimi.", "net.minecraftforge.", "net.neoforged.", "net.fabricmc.", "org.spongepowered.",
		"cpw.mods.", "kotlin.", "kotlinx.", "org.slf4j.", "org.jetbrains.", "com.zaxxer.", "org.yaml.", "org.json.",
		"okhttp3.", "okio.", "com.fasterxml.", "org.mariadb.", "org.postgresql.", "org.sqlite.", "com.mysql.",
		"net.kyori.", "org.objectweb.", "com.velocitypowered.", "net.md_5.", "org.jline.", "org.fusesource.",
		"io.leangen.", "com.llamalad7.", "org.quiltmc.", "MC-BOOTSTRAP", "knot.", "org.h2.", "com.electronwill.",
	}
)

// codePackage returns the first three parts of a class's package, or ""
// for the JDK, the server and common libraries.
func codePackage(class string) string {
	for _, k := range knownPackages {
		if strings.HasPrefix(class, k) {
			return ""
		}
	}
	parts := strings.Split(class, ".")
	if len(parts) < 3 {
		return ""
	}
	return strings.Join(parts[:min(3, len(parts)-1)], ".")
}

// suspected reads Forge's and NeoForge's "Suspected Mods" of a crash report.
func suspected(lines []string) []Culprit {
	var out []Culprit
	for k, l := range lines {
		m := suspectRe.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		rest := strings.TrimSpace(m[1])
		var cands []string
		if rest != "" {
			cands = strings.Split(rest, "),")
			for i := range cands[:len(cands)-1] {
				cands[i] += ")"
			}
		} else {
			for _, n := range lines[k+1:] {
				if strings.TrimSpace(n) == "" || !strings.HasPrefix(n, "\t") && !strings.HasPrefix(n, " ") {
					break
				}
				if strings.HasPrefix(n, "\t\t") || strings.HasPrefix(strings.TrimSpace(n), "Issue tracker") || strings.HasPrefix(strings.TrimSpace(n), "at ") {
					continue
				}
				cands = append(cands, n)
			}
		}
		for _, c := range cands {
			c = strings.TrimSpace(c)
			switch strings.ToLower(c) {
			case "", "none", "unknown":
				continue
			}
			if mm := suspectModRe.FindStringSubmatch(c); mm != nil {
				if !isLibrary(mm[2]) {
					out = append(out, Culprit{Kind: "mod", Name: mm[1], ID: mm[2], Via: "Suspected Mods in the crash report"})
				}
			} else if !isLibrary(c) {
				out = append(out, Culprit{Kind: "mod", Name: c, Via: "Suspected Mods in the crash report"})
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return out
}

// culprit picks the most likely one: what the crash report suspects, what
// the matched rule's message names, then the top plugin or mod frame.
func culprit(ms []Match, sus, fr []Culprit) *Culprit {
	if len(sus) > 0 {
		c := sus[0]
		return &c
	}
	for _, m := range ms {
		if m.culprit != nil && !m.Minor {
			c := *m.culprit
			return &c
		}
	}
	if len(fr) > 0 {
		c := fr[0]
		return &c
	}
	for _, m := range ms {
		if m.culprit != nil {
			c := *m.culprit
			return &c
		}
	}
	return nil
}
