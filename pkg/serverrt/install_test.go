package serverrt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/pkg/protocol"
)

func TestEnsurePropertiesKeepsComments(t *testing.T) {
	dir := t.TempDir()
	orig := "#Minecraft server properties\nmotd=Hello\nserver-port=25565\nonline-mode=true\n"
	os.WriteFile(filepath.Join(dir, "server.properties"), []byte(orig), 0o640)
	if err := ensureProperties(dir, map[string]string{"server-port": "30001"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "server.properties"))
	got := string(b)
	for _, want := range []string{"#Minecraft server properties", "motd=Hello", "server-port=30001", "online-mode=true"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "25565") {
		t.Fatalf("old port kept:\n%s", got)
	}
}

func TestEnsurePropertiesCreates(t *testing.T) {
	dir := t.TempDir()
	if err := ensureProperties(dir, map[string]string{"server-port": "30002"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "server.properties"))
	if strings.TrimSpace(string(b)) != "server-port=30002" {
		t.Fatalf("got %q", b)
	}
}

func TestPickJava(t *testing.T) {
	m := &Manager{javas: []protocol.JavaRuntime{{Path: "j25", Major: 25}, {Path: "j17", Major: 17}, {Path: "j21", Major: 21}}}
	for min, want := range map[int]string{8: "j17", 17: "j17", 18: "j21", 21: "j21", 25: "j25"} {
		if got, err := m.pickJava(min); err != nil || got != want {
			t.Errorf("pickJava(%d) = %q, %v; want %q", min, got, err, want)
		}
	}
	if _, err := m.pickJava(26); err == nil || !strings.Contains(err.Error(), "25, 17, 21") {
		t.Errorf("want error listing installed javas, got %v", err)
	}
}

func TestFindArgsFiles(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "libraries", "net", "neoforged", "neoforge", "21.1.1")
	os.MkdirAll(p, 0o750)
	os.WriteFile(filepath.Join(p, "unix_args.txt"), nil, 0o640)
	os.WriteFile(filepath.Join(p, "win_args.txt"), nil, 0o640)
	unix, win := findArgsFiles(dir)
	if unix != "libraries/net/neoforged/neoforge/21.1.1/unix_args.txt" || !strings.HasSuffix(win, "win_args.txt") {
		t.Fatalf("got %q %q", unix, win)
	}
}

func TestSanitizeFile(t *testing.T) {
	for in, want := range map[string]string{"paper-1.21.jar": "paper-1.21.jar", "../../evil.jar": "evil.jar", "a b.jar": "a_b.jar", "..": "server.jar"} {
		if got := sanitizeFile(in); got != want {
			t.Errorf("sanitizeFile(%q) = %q, want %q", in, got, want)
		}
	}
}
