package serverrt

import (
	"errors"
	"fmt"
	"strings"
)

// Java flag presets. The panel resolves a server's preset and extra flags into
// Server.JVMArgs; javaArgs puts them after -Xmx.

const (
	PresetDefault  = ""         // only the heap size
	PresetAikar    = "aikar"    // G1 tuned for Minecraft (mcflags.emc.gs)
	PresetZGC      = "zgc"      // generational ZGC: short pauses for large heaps
	PresetVelocity = "velocity" // Velocity's recommended flags, for proxies
)

// aikar returns Aikar's flags; heaps above 12 GB get the larger-region variant.
func aikar(heapMB int) []string {
	newSize, maxNew, region, reserve, ihop := "30", "40", "8M", "20", "15"
	if heapMB > 12*1024 {
		newSize, maxNew, region, reserve, ihop = "40", "50", "16M", "15", "20"
	}
	return []string{
		"-XX:+UseG1GC", "-XX:+ParallelRefProcEnabled", "-XX:MaxGCPauseMillis=200",
		"-XX:+UnlockExperimentalVMOptions", "-XX:+DisableExplicitGC", "-XX:+AlwaysPreTouch",
		"-XX:G1NewSizePercent=" + newSize, "-XX:G1MaxNewSizePercent=" + maxNew, "-XX:G1HeapRegionSize=" + region,
		"-XX:G1ReservePercent=" + reserve, "-XX:G1HeapWastePercent=5", "-XX:G1MixedGCCountTarget=4",
		"-XX:InitiatingHeapOccupancyPercent=" + ihop, "-XX:G1MixedGCLiveThresholdPercent=90",
		"-XX:G1RSetUpdatingPauseTimePercent=5", "-XX:SurvivorRatio=32", "-XX:+PerfDisableSharedMem",
		"-XX:MaxTenuringThreshold=1", "-Dusing.aikars.flags=https://mcflags.emc.gs", "-Daikars.new.flags=true",
	}
}

// PresetFlags returns the flags of a preset for this server, or an error when
// the preset does not fit it (ZGC needs Java 21, Velocity's flags are for proxies).
func PresetFlags(preset, kind string, heapMB, javaMajor int) ([]string, error) {
	switch preset {
	case PresetDefault:
		return nil, nil
	case PresetAikar:
		if kind == "proxy" {
			return nil, errors.New("Aikar's flags are for game servers; use Velocity's for a proxy")
		}
		return aikar(heapMB), nil
	case PresetZGC:
		if javaMajor != 0 && javaMajor < 21 {
			return nil, fmt.Errorf("generational ZGC needs Java 21 or newer; this server runs Java %d", javaMajor)
		}
		f := []string{"-XX:+UseZGC", "-XX:+AlwaysPreTouch", "-XX:+DisableExplicitGC", "-XX:+PerfDisableSharedMem"}
		if javaMajor == 21 {
			// generational is the default (and the only mode) from Java 23/24
			f = append(f, "-XX:+ZGenerational")
		}
		return f, nil
	case PresetVelocity:
		if kind != "proxy" {
			return nil, errors.New("Velocity's flags are for proxies")
		}
		return []string{"-XX:+UseG1GC", "-XX:G1HeapRegionSize=4M", "-XX:+UnlockExperimentalVMOptions",
			"-XX:+ParallelRefProcEnabled", "-XX:+AlwaysPreTouch", "-XX:MaxInlineLevel=15"}, nil
	}
	return nil, fmt.Errorf("unknown preset %q", preset)
}

// Flags that run code or programs outside the server jar (a native server
// runs as the panel's user), or replace what the panel manages. Flags are
// admin-only; this is a second line.
var (
	forbiddenExact  = map[string]bool{"-cp": true, "-classpath": true, "--class-path": true, "-jar": true, "-p": true, "--module-path": true}
	forbiddenPrefix = []string{
		"-javaagent", "-agentlib", "-agentpath", "-xbootclasspath", "-xmx", "-xms", "-xlog",
		"-xx:onerror", "-xx:onoutofmemoryerror", "-xx:+startattachlistener", "-xx:errorfile", "-xx:heapdumppath",
		"-xx:flags", "-xx:vmoptionsfile", "-xx:compilecommandfile", "-xx:jvmcilibpath", "-xx:maxram",
		"-xx:startflightrecording", "-xx:flightrecorderoptions",
		"--add-opens", "--add-exports", "--patch-module", "--module-path=",
		"-djava.security.manager", "-djava.library.path", "-djava.system.class.loader", "-djdk.attach",
	}
)

// ParseExtraJVM splits extra flags (space separated) and refuses ones that
// could run other code or that the panel sets itself.
func ParseExtraJVM(s string) ([]string, error) {
	f := strings.Fields(s)
	if len(f) > 40 {
		return nil, errors.New("at most 40 extra flags")
	}
	for _, a := range f {
		l := strings.ToLower(a)
		if !strings.HasPrefix(l, "-") {
			return nil, fmt.Errorf("%q is not a JVM flag (flags start with -)", a)
		}
		if len(a) > 200 || strings.ContainsAny(a, "\"'`$;|&<>\\") {
			return nil, fmt.Errorf("%q contains characters flags do not need", a)
		}
		bad := forbiddenExact[l]
		for _, p := range forbiddenPrefix {
			bad = bad || strings.HasPrefix(l, p)
		}
		if bad {
			return nil, fmt.Errorf("%s is not allowed: it could run other code, or the panel sets it", a)
		}
	}
	return f, nil
}
