package serverrt

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/craterapi"
	"github.com/Craterium/Craterium/pkg/progress"
)

// Launch describes how to start an installed server.
type Launch struct {
	Jar string `json:"jar,omitempty"`
	// ArgsFile is used by Forge/NeoForge installers: java @<file>. Unix and Windows differ.
	ArgsUnix    string `json:"args_unix,omitempty"`
	ArgsWindows string `json:"args_windows,omitempty"`
}

// Install downloads and prepares a server in the background. Progress goes to its console.
func (m *Manager) Install(s *Server, acceptEULA bool) {
	i := m.inst(s.ID)
	i.mu.Lock()
	if i.state == StateRunning || i.state == StateStarting || i.state == StateStopping || i.state == StateInstalling || i.held != "" {
		i.mu.Unlock()
		return
	}
	i.mu.Unlock()
	i.resetSteps([]InstallStep{
		{ID: "lookup", Label: "Find the build", Status: "pending", Progress: -1},
		{ID: "java", Label: "Pick a Java runtime", Status: "pending", Progress: -1},
		{ID: "download", Label: "Download", Status: "pending", Progress: -1},
		{ID: "verify", Label: "Verify checksum", Status: "pending", Progress: -1},
		{ID: "installer", Label: "Run the installer", Status: "pending", Progress: -1},
		{ID: "configure", Label: "Write eula.txt and server.properties", Status: "pending", Progress: -1},
	})
	i.setState(StateInstalling)
	_ = m.st.SetInstallState(context.Background(), s.ID, InstallInstalling)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		res, err := m.install(ctx, i, s, acceptEULA)
		if err != nil {
			i.mu.Lock()
			for k := range i.install {
				if i.install[k].Status == "active" {
					i.install[k].Status = "failed"
					i.install[k].Detail = err.Error()
				}
			}
			i.emit(Event{Type: "install", Install: append([]InstallStep(nil), i.install...)})
			i.mu.Unlock()
			i.note("\x1b[31mInstall failed:\x1b[0m %v", err)
			_ = m.st.SetInstallResult(context.Background(), s.ID, InstallFailed, err.Error(), s.MCVersion, s.Build, s.JavaMajor, s.Launch)
			i.setState(StateFailed)
			m.log.Warn("install failed", "server", s.Name, "err", err)
			return
		}
		launch, _ := json.Marshal(res.launch)
		_ = m.st.SetInstallResult(context.Background(), s.ID, InstallInstalled, "", res.version, res.build, res.java, string(launch))
		i.note("Installed %s %s (build %s). Press Start.", s.Software, res.version, res.build)
		i.setState(StateStopped)
	}()
}

type installResult struct {
	version, build string
	java           int
	launch         Launch
}

func (m *Manager) install(ctx context.Context, i *instance, s *Server, acceptEULA bool) (*installResult, error) {
	base := m.apiURL(ctx)
	dir := m.Dir(s.ID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}

	i.step("lookup", "active", fmt.Sprintf("%s %s on %s", s.Software, s.MCVersion, base), -1)
	i.note("Looking up %s %s (build %s) on %s", s.Software, s.MCVersion, s.Build, base)
	b, err := m.api.Build(ctx, base, s.Software, s.MCVersion, s.Build)
	if err != nil {
		return nil, fmt.Errorf("find build: %w", err)
	}
	if b.EULA != nil && b.EULA.Required && !acceptEULA {
		return nil, fmt.Errorf("the Minecraft EULA must be accepted for %s", s.Software)
	}
	art, err := b.Artifact()
	if err != nil {
		return nil, err
	}
	i.step("lookup", "done", fmt.Sprintf("%s %s, build %s", s.Software, b.Version, b.ID), -1)
	if !b.Install.Required {
		i.step("installer", "skipped", "Not needed for "+s.Software, -1)
	}
	if !art.Verified() {
		if !s.AllowUnverified {
			i.step("verify", "active", "No checksum published for this file", -1)
			return nil, craterapi.ErrUnverified
		}
		art.AllowUnverified = true
		i.note("\x1b[33mThe Craterium API publishes no checksum for %s; downloading it unverified, as an admin confirmed.\x1b[0m", art.FileName)
		i.step("verify", "skipped", "No sha256 published; installed unverified (confirmed by an admin)", -1)
	}
	if s.Kind == "proxy" {
		i.step("configure", "skipped", "Proxies need no eula.txt", -1)
	}

	i.step("java", "active", "", -1)
	// Java: the Minecraft version decides; proxies and unknown versions use the build's minimum
	java := b.JavaMin
	if s.Kind != "proxy" {
		if j, err := m.api.JavaFor(ctx, base, b.Version); err == nil && j > java {
			java = j
		}
	}
	if java == 0 {
		java = 21
	}
	var javaPath, image string
	var ownImg bool
	if s.Runtime == "docker" {
		// the image is pulled on every install, so a reinstall picks up Java patches
		withJava := *s
		withJava.JavaMajor = java
		if image, ownImg, err = m.image(ctx, &withJava, i, true); err != nil {
			return nil, fmt.Errorf("Java image: %w", err)
		}
		i.note("Needs Java %d, using the image %s", java, image)
		i.step("java", "done", fmt.Sprintf("Java %d in Docker: %s", java, image), -1)
	} else {
		if javaPath, err = m.pickJava(java); err != nil {
			return nil, err
		}
		i.note("Needs Java %d, using %s", java, javaPath)
		i.step("java", "done", fmt.Sprintf("Java %d or newer: %s", java, javaPath), -1)
	}

	file := filepath.Join(dir, sanitizeFile(art.FileName))
	i.note("Downloading %s%s", art.FileName, sizeHint(art.Size))
	i.step("download", "active", art.FileName+sizeHint(art.Size), 0)
	lastPct := -1
	meter := progress.New(func(p progress.Progress) {
		// amounts and ETA travel in the step's Done/Total/Rate
		i.stepProgress("download", art.FileName+sizeHint(art.Size), p)
		if p.Total > 0 {
			if pct := int(p.Fraction() * 100); pct/25 != lastPct/25 {
				lastPct = pct
				i.note("Downloading… %d%%", pct)
			}
		}
	}, "Downloading "+art.FileName, progress.Bytes, art.Size)
	err = m.api.Download(ctx, base, art, acceptEULA, dir, filepath.Base(file), func(done, total int64) {
		meter.SetTotal(total)
		meter.Set(done)
	})
	if err != nil {
		return nil, err
	}
	i.step("download", "done", art.FileName+sizeHint(art.Size), 1)
	if algo, sum := art.Checksum(); sum != "" {
		i.note("Checksum verified (%s)", algo)
		i.step("verify", "done", algo+" "+sum[:min(16, len(sum))]+"…", -1)
	}

	res := &installResult{version: b.Version, build: b.ID, java: java, launch: Launch{Jar: filepath.Base(file)}}

	if b.Install.Required {
		i.step("installer", "active", strings.Join(b.Install.Args, " "), -1)
		i.note("Running the installer (%s)", strings.Join(b.Install.Args, " "))
		args := append([]string{"-jar", filepath.Base(file)}, b.Install.Args...)
		var out []byte
		if s.Runtime == "docker" {
			withJava := *s
			withJava.JavaMajor = java
			o, code, rerr := m.runOnce(ctx, &withJava, image, ownImg, append([]string{"java"}, args...))
			out, err = []byte(o), rerr
			if err == nil && code != 0 {
				err = fmt.Errorf("exit code %d", code)
			}
		} else {
			cmd := exec.CommandContext(ctx, javaPath, args...)
			cmd.Dir = dir
			out, err = cmd.CombinedOutput()
		}
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if l = strings.TrimRight(l, "\r"); l != "" {
				i.line(l)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("installer: %w", err)
		}
		unix, win := findArgsFiles(dir)
		if unix == "" && win == "" {
			return nil, fmt.Errorf("installer finished but no launch arguments file was found")
		}
		res.launch = Launch{ArgsUnix: unix, ArgsWindows: win}
		_ = removeServerFile(dir, filepath.Base(file))
		_ = removeServerFile(dir, filepath.Base(file)+".log")
		i.step("installer", "done", "", -1)
	}

	if s.Kind != "proxy" {
		i.step("configure", "active", "", -1)
		if err := writeEULA(dir, acceptEULA); err != nil {
			return nil, err
		}
		if err := ensureProperties(dir, m.managedProps(dir, s.Port, m.bindLocal(s))); err != nil {
			return nil, err
		}
		i.step("configure", "done", fmt.Sprintf("EULA accepted, port %d", s.Port), -1)
	}
	return res, nil
}

var unsafeFile = regexp.MustCompile(`[^A-Za-z0-9._+-]`)

func sanitizeFile(name string) string {
	name = unsafeFile.ReplaceAllString(filepath.Base(name), "_")
	if name == "" || name == "." || name == ".." {
		return "server.jar"
	}
	return name
}

func sizeHint(n int64) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf(" (%.1f MB)", float64(n)/(1<<20))
}

func findArgsFiles(dir string) (unix, win string) {
	_ = filepath.WalkDir(filepath.Join(dir, "libraries"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		switch d.Name() {
		case "unix_args.txt":
			unix = filepath.ToSlash(rel)
		case "win_args.txt":
			win = filepath.ToSlash(rel)
		}
		return nil
	})
	return unix, win
}

func writeEULA(dir string, accepted bool) error {
	content := fmt.Sprintf("# Accepted in Craterium on %s: https://aka.ms/MinecraftEULA\neula=%t\n", time.Now().UTC().Format(time.RFC3339), accepted)
	return writeServerFile(dir, "eula.txt", []byte(content))
}

// ensureProperties sets the given keys in server.properties, creating the file if
// needed, and keeps every other line (and comment) as it is.
func ensureProperties(dir string, set map[string]string) error {
	b, err := readServerFile(dir, "server.properties")
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return writeServerFile(dir, "server.properties", []byte(SetProperties(string(b), set)))
}

// SetProperties sets keys in the text of a server.properties file, keeping
// everything else (comments, order); missing keys are added at the end.
func SetProperties(text string, set map[string]string) string {
	b := []byte(text)
	var out []string
	seen := map[string]bool{}
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if k, _, ok := strings.Cut(l, "="); ok && !strings.HasPrefix(strings.TrimSpace(l), "#") {
			if v, want := set[strings.TrimSpace(k)]; want {
				l = strings.TrimSpace(k) + "=" + v
				seen[strings.TrimSpace(k)] = true
			}
		}
		out = append(out, l)
	}
	for k, v := range set {
		if !seen[k] {
			out = append(out, k+"="+v)
		}
	}
	return strings.TrimLeft(strings.Join(out, "\n"), "\n") + "\n"
}

// pickJava returns the smallest installed Java whose major is at least min.
func (m *Manager) pickJava(min int) (string, error) {
	best := -1
	for k, j := range m.javas {
		if j.Major >= min && (best < 0 || j.Major < m.javas[best].Major) {
			best = k
		}
	}
	if best < 0 {
		var have []string
		for _, j := range m.javas {
			have = append(have, fmt.Sprint(j.Major))
		}
		found := "none"
		if len(have) > 0 {
			found = strings.Join(have, ", ")
		}
		return "", fmt.Errorf("needs Java %d or newer, but this node has: %s. Install a JDK (e.g. Eclipse Temurin %d) and restart the panel", min, found, min)
	}
	return m.javas[best].Path, nil
}
