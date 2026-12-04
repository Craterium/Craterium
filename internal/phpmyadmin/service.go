package phpmyadmin

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/dockerapi"
	"github.com/Craterium/Craterium/pkg/serverdb"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Login is one server's database as phpMyAdmin connects to it.
type Login struct {
	Host     string
	Port     int
	User     string
	Password string
	Database string
	// Back is the panel page logout returns to.
	Back string
}

// Authorizer checks that a user may still open a server's database in
// phpMyAdmin (the database right, the database on, a local server) and
// returns how to connect. The gate asks it when a token is redeemed and again
// every few seconds while the session is used.
type Authorizer func(ctx context.Context, userID, serverID string) (Login, error)

// Status is what Settings, Database shows.
type Status struct {
	Enabled bool   `json:"enabled"`
	Running bool   `json:"running"`
	Health  string `json:"health,omitempty"`
	Error   string `json:"error,omitempty"`
	URL     string `json:"url,omitempty"`
	Listen  string `json:"listen,omitempty"`
	Image   string `json:"image"`
	Digest  string `json:"digest,omitempty"`
	Docker  bool   `json:"docker"`
}

const (
	tokenTTL       = 60 * time.Second
	sessionIdle    = 30 * time.Minute
	sessionMax     = 2 * time.Hour
	recheckEvery   = 15 * time.Second
	reconcileEvery = time.Minute
)

type token struct {
	user, server string
	expires      time.Time
}

type session struct {
	user, server string
	created      time.Time
	seen         time.Time
	checked      time.Time
	back         string
}

// Service runs the phpMyAdmin container and its gate.
type Service struct {
	st        *store.Store
	log       *slog.Logger
	dataDir   string
	panelAddr string
	panelURL  func(context.Context) string
	docker    func() (*dockerapi.Client, serverrt.DockerHost)
	authorize Authorizer

	opMu sync.Mutex // one reconcile at a time

	mu       sync.Mutex
	tokens   map[string]token
	sessions map[string]*session
	srv      *http.Server
	listen   string // the gate's address while it listens
	target   string // host:port of the container's web server
	url      string // the public URL the container was configured with
	signon   string // the signon secret of the running container
	lastErr  string
	kick     chan struct{}
	now      func() time.Time
}

// New creates the service. docker may return a nil client (no Docker).
func New(st *store.Store, log *slog.Logger, dataDir, panelAddr string, panelURL func(context.Context) string,
	docker func() (*dockerapi.Client, serverrt.DockerHost), authorize Authorizer) *Service {
	return &Service{
		st: st, log: log, dataDir: dataDir, panelAddr: panelAddr, panelURL: panelURL, docker: docker, authorize: authorize,
		tokens: map[string]token{}, sessions: map[string]*session{}, kick: make(chan struct{}, 1), now: time.Now,
	}
}

// Run keeps the container and the gate in line with the settings until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(reconcileEvery)
	defer t.Stop()
	for {
		s.reconcileLogged(ctx)
		select {
		case <-ctx.Done():
			s.Shutdown()
			return
		case <-t.C:
		case <-s.kick:
		}
	}
}

func (s *Service) reconcileLogged(ctx context.Context) {
	if err := s.Reconcile(ctx); err != nil && ctx.Err() == nil {
		s.log.Warn("phpMyAdmin", "err", err)
	}
}

// Shutdown closes the gate. The container keeps running, like servers do;
// without the gate nobody reaches it.
func (s *Service) Shutdown() {
	s.mu.Lock()
	srv := s.srv
	s.srv, s.listen = nil, ""
	s.mu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}

func (s *Service) setErr(err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil {
		s.lastErr = ""
	} else {
		s.lastErr = err.Error()
	}
	return err
}

// Reconcile applies the settings: container and gate on, or both off.
func (s *Service) Reconcile(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	set, err := LoadSettings(ctx, s.st)
	if err != nil {
		return s.setErr(err)
	}
	var dc *dockerapi.Client
	var h serverrt.DockerHost
	if s.docker != nil {
		dc, h = s.docker()
	}
	if !set.Enabled {
		s.Shutdown()
		s.dropSessions()
		if dc != nil {
			if _, err := dc.Inspect(ctx, ContainerName); err == nil {
				s.log.Info("removing the phpMyAdmin container")
				if err := dc.Remove(ctx, ContainerName, true); err != nil {
					return s.setErr(err)
				}
			}
		}
		return s.setErr(nil)
	}
	if dc == nil {
		s.Shutdown()
		return s.setErr(errors.New("phpMyAdmin needs Docker on the panel host, and Docker is not available"))
	}
	pubURL := set.URL(s.panelAddr, s.panelURL(ctx))
	if pubURL == "" {
		return s.setErr(errors.New("set the panel's public URL (Settings, General) or phpMyAdmin's public URL"))
	}
	sec, err := s.secrets(ctx)
	if err != nil {
		return s.setErr(err)
	}
	dir := filepath.Join(s.dataDir, "phpmyadmin")
	if err := writeFiles(dir); err != nil {
		return s.setErr(err)
	}
	hostDir := dir
	if h.DataDir != "" {
		hostDir = filepath.Join(h.DataDir, "phpmyadmin")
	} else if abs, err := filepath.Abs(dir); err == nil {
		hostDir = abs
	}
	target, err := s.ensureContainer(ctx, dc, h, hostDir, pubURL, sec)
	if err != nil {
		return s.setErr(err)
	}
	s.mu.Lock()
	s.target, s.url, s.signon = target, pubURL, sec.Signon
	s.mu.Unlock()
	if err := s.ensureGate(set.ListenAddr(s.panelAddr)); err != nil {
		return s.setErr(err)
	}
	return s.setErr(nil)
}

// Kick asks Run to reconcile soon.
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *Service) secrets(ctx context.Context) (secrets, error) {
	kv, err := s.st.Settings(ctx)
	if err != nil {
		return secrets{}, err
	}
	var sec secrets
	if raw := kv[settingSecrets]; raw != "" && json.Unmarshal([]byte(raw), &sec) == nil && len(sec.Signon) >= 32 && len(sec.Blowfish) == 32 {
		return sec, nil
	}
	sec = secrets{Signon: randomString(48), Blowfish: randomString(32)}
	b, _ := json.Marshal(sec)
	return sec, s.st.SetSettings(ctx, map[string]string{settingSecrets: string(b)})
}

const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// randomString returns n random letters and digits.
func randomString(n int) string {
	b := make([]byte, n)
	for i := range b {
		for {
			var c [1]byte
			rand.Read(c[:])
			if int(c[0]) < 256-256%len(alnum) { // no modulo bias
				b[i] = alnum[int(c[0])%len(alnum)]
				break
			}
		}
	}
	return string(b)
}

// writeFiles puts the config and the signon script in dir (no secrets in them).
func writeFiles(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for name, b := range map[string][]byte{"craterium.php": configPHP, "signon.php": signonPHP} {
		p := filepath.Join(dir, name)
		if have, err := os.ReadFile(p); err == nil && bytes.Equal(have, b) {
			continue
		}
		if err := os.WriteFile(p+".tmp", b, 0o644); err != nil {
			return err
		}
		if err := os.Rename(p+".tmp", p); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) ensureContainer(ctx context.Context, dc *dockerapi.Client, h serverrt.DockerHost, hostDir, pubURL string, sec secrets) (string, error) {
	for _, n := range []dockerapi.NetworkCreate{
		{Name: Network, Labels: map[string]string{labelPMA: "1"}},
		{Name: serverdb.AdminNetwork, Internal: true, Labels: map[string]string{"app.craterium.database.admin": "1"}},
	} {
		if _, err := dc.Network(ctx, n.Name); errors.Is(err, dockerapi.ErrNotFound) {
			if err := dc.CreateNetworkWith(ctx, n); err != nil {
				return "", fmt.Errorf("creating the network %q: %w", n.Name, err)
			}
		} else if err != nil {
			return "", err
		}
	}
	if ok, err := dc.ImageExists(ctx, Image); err != nil {
		return "", err
	} else if !ok {
		s.log.Info("pulling the phpMyAdmin image", "image", Image)
		if err := dc.Pull(ctx, Image, nil); err != nil {
			return "", fmt.Errorf("pulling %s: %w", Image, err)
		}
	}
	publish := !h.Shared
	cfg := containerConfig(hostDir, pubURL, sec, publish)
	info, err := dc.Inspect(ctx, ContainerName)
	switch {
	case err == nil && info.Config.Labels[labelConfig] == cfg.Labels[labelConfig]:
	case err == nil:
		s.log.Info("recreating the phpMyAdmin container with new settings")
		if err := dc.Remove(ctx, ContainerName, true); err != nil {
			return "", err
		}
		fallthrough
	case errors.Is(err, dockerapi.ErrNotFound):
		if _, err := dc.Create(ctx, ContainerName, cfg); err != nil {
			return "", err
		}
	default:
		return "", err
	}
	if err := dc.ConnectNetworkAliases(ctx, serverdb.AdminNetwork, ContainerName, nil); err != nil {
		return "", fmt.Errorf("joining %s: %w", serverdb.AdminNetwork, err)
	}
	if info, err = dc.Inspect(ctx, ContainerName); err != nil {
		return "", err
	}
	if !info.State.Running {
		if err := dc.Start(ctx, ContainerName); err != nil {
			return "", fmt.Errorf("starting phpMyAdmin: %w", err)
		}
		if info, err = dc.Inspect(ctx, ContainerName); err != nil {
			return "", err
		}
	}
	if !publish {
		// a panel container on a bridge network joins phpMyAdmin's network
		if err := dc.ConnectNetworkAliases(ctx, Network, h.Container, nil); err != nil {
			return "", fmt.Errorf("joining %s: %w", Network, err)
		}
		return net.JoinHostPort(ContainerName, "80"), nil
	}
	for _, b := range info.NetworkSettings.Ports["80/tcp"] {
		if b.HostPort != "" {
			return net.JoinHostPort("127.0.0.1", b.HostPort), nil
		}
	}
	return "", errors.New("phpMyAdmin's port is not published")
}

// ensureGate makes the gate listen on addr (and only there).
func (s *Service) ensureGate(addr string) error {
	s.mu.Lock()
	if s.srv != nil && s.listen == addr {
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	s.Shutdown()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("phpMyAdmin cannot listen on %s: %w", addr, err)
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}
	s.mu.Lock()
	s.srv, s.listen = srv, addr
	s.mu.Unlock()
	s.log.Info("phpMyAdmin gate listening", "addr", ln.Addr().String())
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.log.Warn("phpMyAdmin gate stopped", "err", err)
		}
	}()
	return nil
}

// Status reports the container and the gate.
func (s *Service) Status(ctx context.Context) Status {
	set, _ := LoadSettings(ctx, s.st)
	st := Status{Enabled: set.Enabled, Image: Image, URL: set.URL(s.panelAddr, s.panelURL(ctx))}
	s.mu.Lock()
	st.Error, st.Listen = s.lastErr, s.listen
	s.mu.Unlock()
	if s.docker == nil {
		return st
	}
	dc, _ := s.docker()
	st.Docker = dc != nil
	if dc == nil {
		return st
	}
	if info, err := dc.Inspect(ctx, ContainerName); err == nil {
		st.Running = info.State.Running && st.Listen != ""
		if info.State.Health != nil {
			st.Health = info.State.Health.Status
		}
		if d, err := dc.ImageDigest(ctx, info.Image); err == nil {
			st.Digest = d
		}
	}
	return st
}

// Ready reports whether phpMyAdmin can be opened now, and why not.
func (s *Service) Ready(ctx context.Context) (string, error) {
	set, err := LoadSettings(ctx, s.st)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case !set.Enabled:
		return "", errors.New("phpMyAdmin is off; an admin turns it on in Settings, Database")
	case s.lastErr != "":
		return "", errors.New("phpMyAdmin is not available: " + s.lastErr)
	case s.srv == nil || s.target == "":
		return "", errors.New("phpMyAdmin is starting; try again in a moment")
	}
	return s.url, nil
}

// Token makes a one-time token that signs userID into serverID's database in
// phpMyAdmin. The caller has checked the user's right; the gate checks again.
func (s *Service) Token(userID, serverID string) (string, time.Time) {
	b := make([]byte, 32)
	rand.Read(b)
	t := base64.RawURLEncoding.EncodeToString(b)
	exp := s.now().Add(tokenTTL)
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.tokens {
		if s.now().After(v.expires) {
			delete(s.tokens, k)
		}
	}
	s.tokens[t] = token{user: userID, server: serverID, expires: exp}
	return t, exp
}

// redeem takes a token out (single use) and returns whom it is for.
func (s *Service) redeem(t string) (token, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok, ok := s.tokens[t]
	delete(s.tokens, t)
	if !ok || s.now().After(tok.expires) {
		return token{}, false
	}
	return tok, true
}

func (s *Service) dropSessions() {
	s.mu.Lock()
	clear(s.sessions)
	clear(s.tokens)
	s.mu.Unlock()
}

// EndSessions ends the gate sessions of a user (deleted, role changed) or of a
// server ("" matches any).
func (s *Service) EndSessions(userID, serverID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, v := range s.sessions {
		if (userID == "" || v.user == userID) && (serverID == "" || v.server == serverID) {
			delete(s.sessions, k)
		}
	}
}
