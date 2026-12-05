package serverrt

import (
	"slices"
	"testing"
)

func TestPresetFlags(t *testing.T) {
	f, err := PresetFlags(PresetAikar, "server", 8192, 21)
	if err != nil || !slices.Contains(f, "-XX:G1HeapRegionSize=8M") || !slices.Contains(f, "-XX:+AlwaysPreTouch") {
		t.Fatalf("aikar 8G: %v %v", f, err)
	}
	if f, _ := PresetFlags(PresetAikar, "server", 16384, 21); !slices.Contains(f, "-XX:G1HeapRegionSize=16M") {
		t.Fatalf("aikar 16G: %v", f)
	}
	if f, _ := PresetFlags(PresetZGC, "server", 16384, 21); !slices.Contains(f, "-XX:+ZGenerational") {
		t.Fatalf("zgc 21: %v", f)
	}
	if f, _ := PresetFlags(PresetZGC, "server", 16384, 25); slices.Contains(f, "-XX:+ZGenerational") {
		t.Fatalf("zgc 25 must not pass ZGenerational: %v", f)
	}
	for _, bad := range []struct {
		p, kind string
		java    int
	}{{PresetZGC, "server", 17}, {PresetVelocity, "server", 21}, {PresetAikar, "proxy", 21}, {"nope", "server", 21}} {
		if _, err := PresetFlags(bad.p, bad.kind, 4096, bad.java); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	if f, err := PresetFlags(PresetDefault, "server", 4096, 21); f != nil || err != nil {
		t.Fatal("default adds flags")
	}
}

func TestParseExtraJVM(t *testing.T) {
	ok := "-XX:+UseStringDeduplication -Dfile.encoding=UTF-8 -Dpaper.playerconnection.keepalive=60 -XX:MaxGCPauseMillis=100"
	if f, err := ParseExtraJVM(ok); err != nil || len(f) != 4 {
		t.Fatalf("%v %v", f, err)
	}
	for _, bad := range []string{
		"-javaagent:/tmp/x.jar", "-agentpath:/x.so", "-XX:OnError=sh -c id", "-XX:OnOutOfMemoryError=x", "-Xmx2G", "-xms1g",
		"-cp /tmp", "-jar x.jar", "@/etc/args", "-Xbootclasspath/a:/x", "--add-opens=java.base/java.lang=ALL-UNNAMED",
		"-Djava.library.path=/tmp", "-Dx=$(id)", "-XX:Flags=/tmp/f", "-Xlog:gc:/etc/passwd", "nogui",
	} {
		if _, err := ParseExtraJVM(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
