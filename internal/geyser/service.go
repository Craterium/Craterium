package geyser

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/dockerapi"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Geyser runs through pkg/serverrt like a server, with its own manager and
// folder (<data>/geyser): native Java or a Docker container, console log,
// pidfile, and reconnection after a panel restart all work the same way.
const (
	// ID is Geyser's id in its runtime manager.
	ID = "geyser"
	// JavaMajor: Geyser 2.12 is built for Java 21 (class file version 65).
	JavaMajor = 21
	jarName   = "Geyser-Standalone.jar"
	platform  = "standalone"
	// checkEvery: how often the newest build is looked up for the card.
	checkEvery = 6 * time.Hour
	// stableAfter: a run this long resets the crash backoff.
	stableAfter = 5 * time.Minute
)

// Runtime is how Geyser runs on the panel host.
type Runtime struct {
	Kind    string `json:"kind"`              // native, docker
	Network string `json:"network,omitempty"` // docker: host, or container:<panel container>
}

func (r Runtime) String() string {
	if r.Kind == "docker" {
		return "docker:" + r.Network
	}
	return r.Kind
}

// ChooseRuntime picks how Geyser runs, consistent with how the panel itself
// runs (see docs/decisions.md, "Bedrock players"):
//
//   - The panel in a container (the shipped compose file): Geyser gets its
//     own container that shares the panel's network: the host network when
//     the panel uses it, else the panel container's own namespace. Either way
//     127.0.0.1 is the panel's loopback, where the proxy's Geyser listener is.
//     The panel image has no Java, so Docker is required there.
//   - A native panel with Java 21+: a native process, like native servers.
//   - A native panel without Java but with Docker: a container on the host
//     network.
func ChooseRuntime(javas []protocol.JavaRuntime, docker bool, h serverrt.DockerHost) (Runtime, error) {
	if h.Container != "" {
		if !docker {
			return Runtime{}, errors.New("the panel runs in a container without Docker access: give it the Docker socket so Geyser can run in a container")
		}
		if h.Shared {
			return Runtime{Kind: "docker", Network: "container:" + h.Container}, nil
		}
		return Runtime{Kind: "docker", Network: "host"}, nil
	}
	for _, j := range javas {
		if j.Major >= JavaMajor {
			return Runtime{Kind: "native"}, nil
		}
	}
	if docker {
		return Runtime{Kind: "docker", Network: "host"}, nil
	}
	return Runtime{}, fmt.Errorf("Geyser needs Java %d or newer, or Docker: install a JDK (e.g. Eclipse Temurin %d) or Docker and restart the panel", JavaMajor, JavaMajor)
}

// Status is what the Settings card shows.
type Status struct {
	Settings
	// State: disabled, stopped, starting, running, stopping, crashed, plus
	// downloading while the jar is fetched and blocked while something else
	// holds one of its ports.
	State     string     `json:"state"`
	Error     string     `json:"error,omitempty"`
	Runtime   string     `json:"runtime,omitempty"` // native, docker:host, docker:container:<id>
	Version   string     `json:"version,omitempty"` // installed build, "2.12.1 (build 1317)"
	Latest    string     `json:"latest,omitempty"`
	Update    bool       `json:"update_available"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	Restarts  int        `json:"restarts"` // crash restarts in a row
	// NextRestart: when a crashed Geyser is started again.
	NextRestart *time.Time `json:"next_restart,omitempty"`
	ProxyPort   int        `json:"proxy_port"` // the proxy's Geyser listener on 127.0.0.1
	MediaPort   int        `json:"media_port"`
	ProxyOff    bool       `json:"proxy_off,omitempty"`
	// Progress of the jar download while State is downloading.
	Progress *progress.Progress `json:"progress,omitempty"`
	// Conflicts are the ports something else holds (State is blocked then),
	// and SuggestedPort a Bedrock port that is free.
	Conflicts     []Conflict `json:"conflicts,omitempty"`
	SuggestedPort int        `json:"suggested_port,omitempty"`
}

// Service keeps Geyser in the state the settings ask for.
type Service struct {
	st         *store.Store
	log        *slog.Logger
	api        *Client
	rt         *serverrt.Manager
	javas      []protocol.JavaRuntime
	serverName func(context.Context) string

	mu         sync.Mutex
	docker     bool
	dockerHost serverrt.DockerHost
	proxyPort  int
	want       bool      // Geyser should be running
	stopping   bool      // the panel asked it to stop
	failures   int       // crashes in a row
	startedAt  time.Time // of the current run
	nextStart  time.Time // a restart after a crash is due
	lastErr    string
	busy       string // "downloading"
	progress   *progress.Progress
	timer      *time.Timer
	// Geyser can give up while its JVM keeps running (e.g. it cannot reach
	// Microsoft's servers at startup): selfStop marks a run the panel ended
	// for that reason, logErr is the last ERROR line, startTimer catches a
	// start that never finishes.
	selfStop   string
	logErr     string
	startTimer *time.Timer

	conflicts []Conflict // why the last start was not tried

	// Holder finds what holds a busy port on this host (nil: not looked up).
	Holder func(ctx context.Context, port int, proto string) serverrt.PortHolder

	// Notify gets geyser.failed when Geyser ends without being asked (nil: none).
	Notify *notify.Bus

	opMu sync.Mutex // one reconcile or update at a time
	kick chan struct{}
}

type nopStore struct{}

func (nopStore) SetInstallResult(context.Context, string, string, string, string, string, int, string) error {
	return nil
}
func (nopStore) SetInstallState(context.Context, string, string) error { return nil }

// New makes the service. dataDir is the panel's data dir; Geyser's files
// live in <data>/geyser/servers/geyser, its log in <data>/geyser/run/geyser.
func New(st *store.Store, log *slog.Logger, dataDir string, javas []protocol.JavaRuntime, api *Client, serverName func(context.Context) string) *Service {
	s := &Service{
		st: st, log: log.With("component", "geyser"), api: api, javas: javas, serverName: serverName,
		rt:   serverrt.New(nopStore{}, nil, log.With("component", "geyser"), filepath.Join(dataDir, "geyser"), javas, nil),
		kick: make(chan struct{}, 1),
	}
	s.rt.SetListener(s.onEvent)
	return s
}

// SetImageMaxAge sets when a start refreshes Geyser's Docker image in the
// background (see serverrt.Manager.SetImageMaxAge).
func (s *Service) SetImageMaxAge(d time.Duration) { s.rt.SetImageMaxAge(d) }

// SetDocker enables the Docker runtime (h as detected for servers).
func (s *Service) SetDocker(dc *dockerapi.Client, h serverrt.DockerHost) {
	if h.DataDir != "" {
		h.DataDir = filepath.Join(h.DataDir, "geyser")
	}
	s.rt.SetDocker(dc, h)
	s.mu.Lock()
	s.docker, s.dockerHost = dc != nil, h
	s.mu.Unlock()
}

// ConnectDocker is SetDocker for a Docker that answered only after the panel
// started: a Geyser still running in it is reconnected first.
func (s *Service) ConnectDocker(ctx context.Context, dc *dockerapi.Client, h serverrt.DockerHost) {
	rh := h
	if rh.DataDir != "" {
		rh.DataDir = filepath.Join(rh.DataDir, "geyser")
	}
	var specs []*serverrt.Server
	if spec, err := s.specFor(ctx, true, h); err == nil {
		specs = append(specs, spec)
	}
	s.rt.ConnectDocker(dc, rh, specs)
	s.SetDocker(dc, h)
	s.Kick()
}

// Dir is Geyser's folder.
func (s *Service) Dir() string { return s.rt.Dir(ID) }

// Run reconnects to a Geyser left running by an earlier panel process, then
// keeps Geyser as the settings ask until ctx ends. proxyPort is the proxy's
// Geyser listener (0: the proxy is off, Geyser cannot run).
func (s *Service) Run(ctx context.Context, proxyPort int) {
	s.mu.Lock()
	s.proxyPort = proxyPort
	s.mu.Unlock()
	if spec, err := s.spec(ctx); err == nil {
		s.rt.Restore([]*serverrt.Server{spec})
	}
	// a Geyser found still starting (it may have given up before the panel
	// restarted) gets the same deadline as a fresh start
	if st, _ := s.rt.Status(ID); st == serverrt.StateStarting {
		s.mu.Lock()
		s.armStartTimer()
		s.mu.Unlock()
	}
	s.Kick()
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.kick:
			s.reconcile(ctx)
		case <-t.C:
			s.checkLatestIfStale(ctx)
		}
	}
}

// Kick makes the service apply the current settings soon.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// Shutdown is called when the panel exits: Geyser stays up with the servers
// (keepRunning) or is stopped gracefully.
func (s *Service) Shutdown(keepRunning bool) {
	s.mu.Lock()
	if !keepRunning {
		s.stopping = true
	}
	if s.timer != nil {
		s.timer.Stop()
	}
	s.mu.Unlock()
	s.rt.Shutdown(keepRunning)
}

// onEvent sees every state change. It runs with the runtime's lock held, so
// it only records and schedules.
func (s *Service) onEvent(_ string, ev serverrt.Event) {
	if ev.Type == "line" {
		s.onLine(ev.Line)
		return
	}
	if ev.Type != "state" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch ev.State {
	case serverrt.StateStarting:
		s.selfStop, s.logErr = "", ""
		s.armStartTimer()
	case serverrt.StateRunning:
		if s.startTimer != nil {
			s.startTimer.Stop()
		}
		if s.startedAt.IsZero() {
			s.startedAt = time.Now()
		}
		s.lastErr = ""
	case serverrt.StateStopped, serverrt.StateCrashed:
		if s.startTimer != nil {
			s.startTimer.Stop()
		}
		if s.selfStop != "" && s.want && !s.stopping {
			defer func() { s.lastErr = s.selfStop; s.selfStop = "" }()
		}
		ran := time.Since(s.startedAt)
		s.startedAt = time.Time{}
		if !s.want || s.stopping {
			return
		}
		// it ended without being asked to: start it again, later each time
		if ran >= stableAfter {
			s.failures = 0
		}
		s.failures++
		d := Backoff(s.failures)
		s.nextStart = time.Now().Add(d)
		if ev.State == serverrt.StateCrashed {
			s.lastErr = "Geyser crashed; see its log"
		} else {
			s.lastErr = "Geyser stopped by itself; see its log"
		}
		if s.timer != nil {
			s.timer.Stop()
		}
		s.timer = time.AfterFunc(d, s.Kick)
		why := s.lastErr
		if s.selfStop != "" {
			why = s.selfStop
		}
		s.Notify.Publish(notify.Event{Type: notify.GeyserFailed,
			Message: fmt.Sprintf("%s. Bedrock players cannot join until it runs again; the panel retries in %s (attempt %d).", why, d.Round(time.Second), s.failures)})
	}
}

// startTimeout: a Geyser that has not printed "Done" by then is stopped and
// started again later (Geyser downloads mappings on its first start).
var startTimeout = 3 * time.Minute

// onLine watches Geyser's console: it remembers the last error and notices
// when Geyser shuts itself down without the panel asking, which leaves the
// JVM running but nobody listening.
func (s *Service) onLine(line string) {
	l := strings.TrimSpace(ansiRe.ReplaceAllString(line, ""))
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := strings.Index(l, "ERROR] "); i >= 0 {
		s.logErr = strings.TrimSpace(l[i+len("ERROR] "):])
	}
	// a port it could not open: Geyser logs this, and its JVM stays up
	if strings.Contains(l, startFailed) && s.want && !s.stopping && s.selfStop == "" {
		s.giveUpLocked("Geyser could not open its port" + strings.TrimSuffix(l[strings.Index(l, startFailed)+len(startFailed):], "!"))
	}
	if strings.Contains(l, "Shutting down Geyser") && s.want && !s.stopping && s.selfStop == "" {
		why := "Geyser shut itself down"
		if s.logErr != "" {
			why += ": " + s.logErr
		}
		s.giveUpLocked(why)
	}
}

// startFailed is what Geyser logs when it cannot bind its Bedrock port; the
// address follows.
const startFailed = "Failed to start Geyser"

// armStartTimer gives the current start startTimeout to print "Done".
// Called with s.mu held.
func (s *Service) armStartTimer() {
	if s.startTimer != nil {
		s.startTimer.Stop()
	}
	limit := startTimeout
	s.startTimer = time.AfterFunc(limit, func() {
		if st, _ := s.rt.Status(ID); st == serverrt.StateStarting {
			s.giveUp(fmt.Sprintf("Geyser did not finish starting within %s", limit))
		}
	})
}

// giveUp ends a Geyser run that cannot work; the stop event schedules the
// restart with backoff and shows why.
func (s *Service) giveUp(why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.want || s.stopping || s.selfStop != "" {
		return
	}
	s.giveUpLocked(why)
}

func (s *Service) giveUpLocked(why string) {
	s.selfStop = why
	s.log.Warn("stopping Geyser", "reason", why)
	go func() { _ = s.rt.Kill(ID) }() // not under the runtime's lock
}

// Backoff is the wait before the n-th restart in a row (n >= 1).
func Backoff(n int) time.Duration {
	d := 5 * time.Second
	for i := 1; i < n && d < 5*time.Minute; i++ {
		d *= 2
	}
	return min(d, 5*time.Minute)
}

func (s *Service) spec(ctx context.Context) (*serverrt.Server, error) {
	s.mu.Lock()
	docker, h := s.docker, s.dockerHost
	s.mu.Unlock()
	return s.specFor(ctx, docker, h)
}

func (s *Service) specFor(ctx context.Context, docker bool, h serverrt.DockerHost) (*serverrt.Server, error) {
	set, err := LoadSettings(ctx, s.st)
	if err != nil {
		return nil, err
	}
	run, err := ChooseRuntime(s.javas, docker, h)
	if err != nil {
		return nil, err
	}
	launch, _ := json.Marshal(serverrt.Launch{Jar: jarName})
	return &serverrt.Server{
		ID: ID, Name: "Geyser", Runtime: run.Kind, Software: "geyser", Kind: serverrt.KindGeyser,
		MemoryMB: set.MemoryMB, Port: set.Port, JavaMajor: JavaMajor, Launch: string(launch),
		InstallState: serverrt.InstallInstalled, DockerNetwork: run.Network,
	}, nil
}

func (s *Service) setErr(err error) {
	s.mu.Lock()
	if err == nil {
		s.lastErr = ""
	} else {
		s.lastErr = err.Error()
	}
	s.mu.Unlock()
}

func (s *Service) setBusy(b string) {
	s.mu.Lock()
	s.busy, s.progress = b, nil
	s.mu.Unlock()
}

// reconcile starts, stops or restarts Geyser to match the settings.
func (s *Service) reconcile(ctx context.Context) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	set, err := LoadSettings(ctx, s.st)
	if err != nil {
		s.setErr(err)
		return
	}
	s.mu.Lock()
	port := s.proxyPort
	s.want = set.Enabled && port > 0
	want := s.want
	s.mu.Unlock()
	st, _ := s.rt.Status(ID)
	running := st == serverrt.StateRunning || st == serverrt.StateStarting
	if !want {
		s.setConflicts(nil)
		if running {
			s.stop()
		}
		if set.Enabled && port == 0 {
			s.setErr(errors.New("the built-in proxy is off (proxy.enabled = false); Geyser connects to it"))
		} else {
			s.setErr(nil)
		}
		return
	}
	spec, err := s.spec(ctx)
	if err != nil {
		s.setErr(err)
		return
	}
	fp, err := s.prepare(ctx, set, spec, port)
	if err != nil {
		s.setErr(err)
		s.log.Warn("cannot start Geyser", "err", err)
		return
	}
	kv, _ := s.st.Settings(ctx)
	if running {
		if kv[settingApplied] == fp {
			return
		}
		s.log.Info("restarting Geyser with new settings")
		s.stop()
		if st, _ := s.rt.Status(ID); st != serverrt.StateStopped && st != serverrt.StateCrashed {
			s.setErr(errors.New("Geyser did not stop in time; try again"))
			return
		}
	}
	s.mu.Lock()
	if wait := time.Until(s.nextStart); wait > 0 {
		s.mu.Unlock()
		return // a crash restart is scheduled; its timer kicks again
	}
	s.stopping = false
	s.mu.Unlock()
	if c := s.CheckPorts(ctx, set, nil); len(c) > 0 {
		s.blocked(c)
		return
	}
	s.setConflicts(nil)
	if err := s.st.SetSettings(ctx, map[string]string{settingApplied: fp}); err != nil {
		s.setErr(err)
		return
	}
	s.log.Info("starting Geyser", "runtime", spec.Runtime, "network", spec.DockerNetwork, "bedrock_port", set.Port, "proxy_port", port)
	if err := s.rt.Start(spec); err != nil && !errors.Is(err, serverrt.ErrRunning) {
		s.setErr(err)
		s.log.Warn("Geyser did not start", "err", err)
		s.mu.Lock()
		if time.Now().Before(s.nextStart) {
			s.mu.Unlock() // the stop event already scheduled the retry
			return
		}
		s.failures++
		d := Backoff(s.failures)
		s.nextStart = time.Now().Add(d)
		if s.timer != nil {
			s.timer.Stop()
		}
		s.timer = time.AfterFunc(d, s.Kick)
		s.mu.Unlock()
	}
}

// stop stops Geyser and waits for it (up to a minute).
func (s *Service) stop() {
	s.mu.Lock()
	s.stopping = true
	if s.timer != nil {
		s.timer.Stop()
	}
	s.nextStart = time.Time{}
	s.mu.Unlock()
	if err := s.rt.Stop(ID); err == nil {
		s.rt.WaitStopped(ID, 70*time.Second)
	}
}

// prepare makes sure the jar, key and config are in place and returns the
// fingerprint of what Geyser would run with.
func (s *Service) prepare(ctx context.Context, set Settings, spec *serverrt.Server, proxyPort int) (string, error) {
	dir := s.Dir()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	jar := filepath.Join(dir, jarName)
	if _, err := os.Stat(jar); err != nil {
		if _, err := s.install(ctx); err != nil {
			return "", err
		}
	}
	key, err := FloodgateKey(ctx, s.st)
	if err != nil {
		return "", err
	}
	if err := writeFile(filepath.Join(dir, KeyFile), key, 0o600); err != nil {
		return "", err
	}
	cfg := Config(set, proxyPort, s.serverName(ctx))
	if err := writeFile(filepath.Join(dir, "config.yml"), cfg, 0o640); err != nil {
		return "", err
	}
	h := sha256.New()
	h.Write(cfg)
	h.Write(key)
	fmt.Fprintf(h, "\x00%s\x00%s\x00%d\x00", spec.Runtime, spec.DockerNetwork, spec.MemoryMB)
	if f, err := os.Open(jar); err == nil {
		_, _ = io.Copy(h, f)
		f.Close()
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeFile replaces p atomically, refusing to follow a symlink there (the
// Geyser container can write to its folder).
//
// An unchanged file is left alone: the panel prepares on every reconcile, and
// a rewrite while Geyser starts would swap the file Geyser is about to read.
// A new file gets the folder's owner, which is the user the Geyser container
// runs as when the panel runs as root (it cannot read root's 0600 key).
func writeFile(p string, b []byte, mode os.FileMode) error {
	if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm() == mode {
		if cur, err := os.ReadFile(p); err == nil && bytes.Equal(cur, b) {
			return nil
		}
	}
	tmp := p + ".craterium-tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp, mode)
	}
	if err == nil {
		err = matchOwner(tmp, filepath.Dir(p))
	}
	if err == nil {
		err = os.Rename(tmp, p) // replaces a symlink itself, never its target
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}

// install downloads the newest Geyser standalone build (sha256 checked).
func (s *Service) install(ctx context.Context) (Build, error) {
	s.setBusy("downloading")
	defer s.setBusy("")
	b, err := s.api.Latest(ctx, "geyser")
	if err != nil {
		return b, err
	}
	s.storeLatest(ctx, b)
	pctx := progress.With(ctx, func(p progress.Progress) {
		s.mu.Lock()
		s.progress = &p
		s.mu.Unlock()
	})
	if err := s.api.Fetch(pctx, b, platform, filepath.Join(s.Dir(), jarName)); err != nil {
		return b, err
	}
	raw, _ := json.Marshal(b)
	if err := s.st.SetSettings(ctx, map[string]string{settingBuild: string(raw)}); err != nil {
		return b, err
	}
	s.log.Info("Geyser downloaded", "version", b.Version, "build", b.Build)
	return b, nil
}

// Update installs the newest build if it is newer and restarts Geyser on it.
// It returns the build now installed.
func (s *Service) Update(ctx context.Context) (Build, error) {
	s.opMu.Lock()
	cur := s.installed(ctx)
	latest, err := s.api.Latest(ctx, "geyser")
	if err != nil {
		s.opMu.Unlock()
		return cur, err
	}
	s.storeLatest(ctx, latest)
	if latest.Build == cur.Build && latest.Version == cur.Version {
		if _, err := os.Stat(filepath.Join(s.Dir(), jarName)); err == nil {
			s.opMu.Unlock()
			return cur, nil
		}
	}
	b, err := s.install(ctx)
	s.opMu.Unlock()
	if err != nil {
		return cur, err
	}
	s.Kick() // the jar changed: a running Geyser is restarted
	return b, nil
}

// Apply makes new settings count now, also while a retry is waiting.
func (s *Service) Apply() {
	s.mu.Lock()
	s.failures, s.nextStart = 0, time.Time{}
	s.mu.Unlock()
	s.Kick()
}

// Restart stops a running Geyser and starts it again.
func (s *Service) Restart(ctx context.Context) {
	s.opMu.Lock()
	if st, _ := s.rt.Status(ID); st == serverrt.StateRunning || st == serverrt.StateStarting {
		s.stop()
	}
	s.mu.Lock()
	s.failures, s.nextStart = 0, time.Time{}
	s.mu.Unlock()
	s.opMu.Unlock()
	s.Kick()
}

func (s *Service) storeLatest(ctx context.Context, b Build) {
	raw, _ := json.Marshal(b)
	_ = s.st.SetSettings(ctx, map[string]string{settingLatest: string(raw), settingChecked: strconv.FormatInt(time.Now().Unix(), 10)})
}

func (s *Service) installed(ctx context.Context) Build {
	var b Build
	if kv, err := s.st.Settings(ctx); err == nil {
		_ = json.Unmarshal([]byte(kv[settingBuild]), &b)
	}
	return b
}

func (s *Service) checkLatestIfStale(ctx context.Context) {
	kv, err := s.st.Settings(ctx)
	if err != nil {
		return
	}
	set := settingsFrom(kv)
	last, _ := strconv.ParseInt(kv[settingChecked], 10, 64)
	if !set.Enabled || time.Since(time.Unix(last, 0)) < checkEvery {
		return
	}
	if b, err := s.api.Latest(ctx, "geyser"); err == nil {
		s.storeLatest(ctx, b)
	} else {
		// try again at the next interval, not every minute
		_ = s.st.SetSettings(ctx, map[string]string{settingChecked: strconv.FormatInt(time.Now().Unix(), 10)})
		s.log.Debug("Geyser update check failed", "err", err)
	}
}

// Status reports what the card shows.
func (s *Service) Status(ctx context.Context) (Status, error) {
	kv, err := s.st.Settings(ctx)
	if err != nil {
		return Status{}, err
	}
	set := settingsFrom(kv)
	out := Status{Settings: set, MediaPort: set.MediaPort()}
	var cur, latest Build
	_ = json.Unmarshal([]byte(kv[settingBuild]), &cur)
	_ = json.Unmarshal([]byte(kv[settingLatest]), &latest)
	out.Version, out.Latest = cur.Label(), latest.Label()
	out.Update = cur.Build > 0 && latest.Build > 0 && (latest.Build != cur.Build || latest.Version != cur.Version)

	st, started := s.rt.Status(ID)
	out.State = string(st)
	s.mu.Lock()
	out.ProxyPort = s.proxyPort
	out.ProxyOff = s.proxyPort == 0
	out.Error = s.lastErr
	out.Restarts = s.failures
	if s.busy != "" {
		out.State = s.busy
		out.Progress = s.progress
	}
	if !s.nextStart.IsZero() && time.Now().Before(s.nextStart) {
		t := s.nextStart
		out.NextRestart = &t
	}
	docker, h := s.docker, s.dockerHost
	if len(s.conflicts) > 0 && set.Enabled && st != serverrt.StateRunning && st != serverrt.StateStarting && s.busy == "" {
		out.State, out.Conflicts = StateBlocked, slices.Clone(s.conflicts)
	}
	s.mu.Unlock()
	if len(out.Conflicts) > 0 {
		out.SuggestedPort = suggestPort(set)
	}
	if run, err := ChooseRuntime(s.javas, docker, h); err == nil {
		out.Runtime = run.String()
	} else if out.Error == "" && set.Enabled {
		out.Error = err.Error()
	}
	if (st == serverrt.StateRunning || st == serverrt.StateStarting) && !started.IsZero() {
		out.StartedAt = &started
	}
	if !set.Enabled && st == serverrt.StateStopped {
		out.State = "disabled"
	}
	return out, nil
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

// Log returns Geyser's console: its last lines, without color codes.
func (s *Service) Log(n int) []string {
	snap, _, cancel := s.rt.Subscribe(ID)
	cancel()
	lines := snap.History
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = ansiRe.ReplaceAllString(l, "")
	}
	return out
}

// Running reports whether Geyser takes Bedrock players right now.
func (s *Service) Running() bool {
	st, _ := s.rt.Status(ID)
	return st == serverrt.StateRunning
}

// Active reports whether Geyser runs or starts, so holds its own ports.
func (s *Service) Active() bool {
	st, _ := s.rt.Status(ID)
	return st == serverrt.StateRunning || st == serverrt.StateStarting
}
