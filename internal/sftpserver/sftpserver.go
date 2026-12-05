// Package sftpserver is the panel's SFTP server: SSH on its own port, one
// login per server (opt-in, see store.SFTPAccount), rate limits, session caps
// and the audit log. The file side is pkg/sftpd, run in-process for the local
// node and by the agent for remote ones (nodes.SFTP).
//
// Only the "sftp" subsystem is offered: no shell, no exec, no port forwarding
// and no agent forwarding.
package sftpserver

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/quota"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
	"github.com/Craterium/Craterium/pkg/sftpd"
)

// HostKeyFile is the SFTP host key in the data dir (ed25519, OpenSSH format, 0600).
const HostKeyFile = "sftp_host_ed25519_key"

// Defaults.
const (
	DefaultMaxPerServer = 8                // open SSH connections per server
	DefaultMaxConns     = 256              // connections overall, also before login
	DefaultIdleTimeout  = 15 * time.Minute // no SFTP traffic: disconnect
	handshakeTimeout    = 30 * time.Second
	checkEvery          = 30 * time.Second
)

// RoleDefault is the sftp right of a global role alone, used when
// Service.Allowed is not set (tests): admins always, operators on Docker
// servers. The panel sets Allowed to its per-server check (store.RightSFTP).
func RoleDefault(_ context.Context, u *store.User, v *store.Server) bool {
	return u.Role == store.RoleAdmin || (u.Role == store.RoleOperator && v.Runtime == "docker")
}

// Service accepts SSH connections and serves SFTP sessions.
type Service struct {
	store *store.Store
	nodes func(nodeID string) nodes.Runtime
	log   *slog.Logger

	signer      ssh.Signer
	fingerprint string
	cfg         *ssh.ServerConfig

	ipLimit      *auth.Limiter // password tries per address, and per username from an address
	accountLimit *auth.Limiter // password tries per username, from all addresses
	keyLimit     *auth.Limiter // public key offers per address
	connLimit    *auth.Limiter // new connections per address
	hashSlots    chan struct{}

	// Allowed reports whether user u holds the sftp right on server v. A
	// login works only while the user who turned SFTP on (or last changed
	// the login) still does. nil: RoleDefault.
	Allowed func(ctx context.Context, u *store.User, v *store.Server) bool
	// NoRead are files SFTP never opens for reading (sftpd.Options.NoRead).
	NoRead       []string
	MaxPerServer int
	MaxConns     int
	IdleTimeout  time.Duration
	// Quota bounds what a session writes by the server's disk quota (local
	// node only: a remote node's agent serves the files). nil: none.
	Quota *quota.Service

	port  atomic.Int32
	conns atomic.Int32

	mu       sync.Mutex
	sessions map[string]map[*session]struct{} // by server id
}

type session struct {
	serverID string
	version  int64
	conn     *ssh.ServerConn
}

// New loads (or creates) the host key in dataDir. reg picks a node's runtime.
func New(st *store.Store, reg func(nodeID string) nodes.Runtime, dataDir string, log *slog.Logger) (*Service, error) {
	signer, err := LoadHostKey(filepath.Join(dataDir, HostKeyFile))
	if err != nil {
		return nil, fmt.Errorf("sftp host key: %w", err)
	}
	s := &Service{
		store: st, nodes: reg, log: log, signer: signer,
		fingerprint:  ssh.FingerprintSHA256(signer.PublicKey()),
		ipLimit:      auth.NewLimiter(10, 30*time.Second),
		accountLimit: auth.NewLimiter(100, 10*time.Second),
		keyLimit:     auth.NewLimiter(60, 2*time.Second),
		connLimit:    auth.NewLimiter(30, 2*time.Second),
		hashSlots:    make(chan struct{}, 4),
		MaxPerServer: DefaultMaxPerServer,
		MaxConns:     DefaultMaxConns,
		IdleTimeout:  DefaultIdleTimeout,
		sessions:     map[string]map[*session]struct{}{},
	}
	s.cfg = &ssh.ServerConfig{
		ServerVersion:     "SSH-2.0-Craterium",
		MaxAuthTries:      6,
		PasswordCallback:  s.checkPassword,
		PublicKeyCallback: s.checkKey,
	}
	s.cfg.AddHostKey(signer)
	return s, nil
}

// LoadHostKey reads an ed25519 host key from path, or creates one there.
func LoadHostKey(path string) (ssh.Signer, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		blk, err := ssh.MarshalPrivateKey(priv, "craterium sftp host key")
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		_, err = f.Write(pem.EncodeToMemory(blk))
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(path)
			return nil, err
		}
		return ssh.NewSignerFromKey(priv)
	}
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	return ssh.ParsePrivateKey(b)
}

// Fingerprint is the host key's SHA256 fingerprint, as ssh and FileZilla show it.
func (s *Service) Fingerprint() string { return s.fingerprint }

// HostKey is the host key's public half, in authorized_keys format.
func (s *Service) HostKey() string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.signer.PublicKey())))
}

// Port is the port the service listens on (0 before Serve).
func (s *Service) Port() int { return int(s.port.Load()) }

// Serve accepts connections on ln until ctx ends.
func (s *Service) Serve(ctx context.Context, ln net.Listener) error {
	if a, ok := ln.Addr().(*net.TCPAddr); ok {
		s.port.Store(int32(a.Port))
	}
	go func() { <-ctx.Done(); ln.Close() }()
	go s.watch(ctx)
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				s.closeAll()
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return err
		}
		ip := addrKey(c.RemoteAddr())
		if int(s.conns.Add(1)) > s.MaxConns || !s.connLimit.Allow(ip) {
			s.conns.Add(-1)
			c.Close()
			continue
		}
		go func() {
			defer s.conns.Add(-1)
			s.handle(ctx, c, ip)
		}()
	}
}

// addrKey is the address a limit counts against: /24 for IPv4, /48 for IPv6,
// like panel logins. It also goes into the audit log.
func addrKey(a net.Addr) string {
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return a.String()
	}
	ip := ap.Addr().Unmap()
	bits := 24
	if ip.Is6() {
		bits = 48
	}
	p, _ := ip.Prefix(bits)
	return p.String()
}

// ---- authentication ----

var errLogin = errors.New("wrong username or password")

func (s *Service) account(ctx context.Context, user string) *store.SFTPAccount {
	a, err := s.store.SFTPAccountByUsername(ctx, strings.ToLower(user))
	if err != nil || !a.Enabled {
		return nil
	}
	return a
}

func perms(a *store.SFTPAccount, method, key string) *ssh.Permissions {
	return &ssh.Permissions{Extensions: map[string]string{
		"server": a.ServerID, "version": strconv.FormatInt(a.Version, 10), "method": method, "key": key,
	}}
}

func (s *Service) checkPassword(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
	ip := addrKey(c.RemoteAddr())
	user := strings.ToLower(c.User())
	if !s.ipLimit.Allow("ip:"+ip) || !s.ipLimit.Allow("user:"+user+"|"+ip) || !s.accountLimit.Allow(user) {
		s.log.Info("sftp login throttled", "user", truncate(user, 64), "addr", ip)
		return nil, errors.New("too many attempts")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// argon2id takes 64 MiB per check: bound how many run at once
	select {
	case s.hashSlots <- struct{}{}:
		defer func() { <-s.hashSlots }()
	case <-ctx.Done():
		return nil, errLogin
	}
	a := s.account(ctx, user)
	if a == nil || a.PasswordHash == "" {
		auth.BurnPasswordTime(string(pw))
		return nil, errLogin
	}
	if err := auth.VerifyPassword(a.PasswordHash, string(pw)); err != nil {
		s.store.Audit(ctx, "", "sftp.login_failed", a.ServerID, "password from "+ip)
		return nil, errLogin
	}
	if _, err := s.authorized(ctx, a.ServerID, a.Version); err != nil {
		s.store.Audit(ctx, "", "sftp.login_failed", a.ServerID, err.Error()+"; from "+ip)
		return nil, errLogin
	}
	return perms(a, "password", ""), nil
}

func (s *Service) checkKey(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
	ip := addrKey(c.RemoteAddr())
	if !s.keyLimit.Allow(ip) {
		return nil, errors.New("too many attempts")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a := s.account(ctx, c.User())
	if a == nil {
		return nil, errLogin
	}
	want := key.Marshal()
	for _, k := range ParseKeys(a.AuthorizedKeys) {
		if string(k.Key.Marshal()) == string(want) {
			if _, err := s.authorized(ctx, a.ServerID, a.Version); err != nil {
				return nil, errLogin
			}
			return perms(a, "key", ssh.FingerprintSHA256(key)), nil
		}
	}
	return nil, errLogin
}

// authorized reports whether a login of server id at version may still be
// used: SFTP is on, the credentials did not change, and whoever turned it on
// may still do so.
func (s *Service) authorized(ctx context.Context, id string, version int64) (*store.Server, error) {
	a, err := s.store.SFTPAccount(ctx, id)
	if err != nil || !a.Enabled || a.Version != version {
		return nil, errors.New("SFTP is turned off for this server or its login changed")
	}
	v, err := s.store.Server(ctx, id)
	if err != nil {
		return nil, errors.New("the server no longer exists")
	}
	allowed := s.Allowed
	if allowed == nil {
		allowed = RoleDefault
	}
	u, err := s.store.UserByID(ctx, a.ManagedBy)
	if err != nil || !allowed(ctx, u, v) {
		return nil, errors.New("the user who turned SFTP on may no longer do so; turn it on again")
	}
	return v, nil
}

// ---- connections ----

func (s *Service) handle(ctx context.Context, c net.Conn, ip string) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(handshakeTimeout))
	sc, chans, reqs, err := ssh.NewServerConn(c, s.cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	_ = c.SetDeadline(time.Time{})
	id := sc.Permissions.Extensions["server"]
	version, _ := strconv.ParseInt(sc.Permissions.Extensions["version"], 10, 64)
	if _, err := s.authorized(ctx, id, version); err != nil {
		s.log.Info("sftp login refused", "server", id, "err", err)
		return
	}
	sess := &session{serverID: id, version: version, conn: sc}
	if !s.add(sess) {
		s.log.Info("sftp login refused: too many sessions", "server", id, "addr", ip)
		s.store.Audit(ctx, "", "sftp.login_failed", id, "too many open sessions, from "+ip)
		return
	}
	defer s.remove(sess)
	how := sc.Permissions.Extensions["method"]
	if k := sc.Permissions.Extensions["key"]; k != "" {
		how += " " + k
	}
	s.store.Audit(ctx, "", "sftp.login", id, how+" from "+ip)
	s.log.Info("sftp session opened", "server", id, "method", how, "addr", ip)

	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	done := make(chan struct{})
	defer close(done)
	go s.idle(sc, &last, done)
	go ssh.DiscardRequests(reqs) // tcpip-forward, keepalives: all refused

	var open atomic.Int32
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.Prohibited, "only SFTP is offered")
			continue
		}
		if open.Add(1) > 4 {
			open.Add(-1)
			nc.Reject(ssh.ResourceShortage, "too many channels")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			open.Add(-1)
			continue
		}
		go func() {
			defer open.Add(-1)
			s.channel(ctx, id, ch, creqs, &last)
		}()
	}
}

func (s *Service) idle(sc *ssh.ServerConn, last *atomic.Int64, done <-chan struct{}) {
	t := time.NewTicker(min(s.IdleTimeout/4, 30*time.Second))
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
			if time.Since(time.Unix(0, last.Load())) > s.IdleTimeout {
				s.log.Info("sftp session idle, closing", "server", sc.Permissions.Extensions["server"])
				sc.Close()
				return
			}
		}
	}
}

// channel serves one session channel: only the "sftp" subsystem.
func (s *Service) channel(ctx context.Context, id string, ch ssh.Channel, reqs <-chan *ssh.Request, last *atomic.Int64) {
	defer ch.Close()
	started := false
	for req := range reqs {
		if req.Type != "subsystem" || started || subsystem(req.Payload) != "sftp" {
			// shell, exec, pty-req, env, x11-req, ...
			req.Reply(false, nil)
			continue
		}
		started = true
		req.Reply(true, nil)
		go func() {
			err := s.serve(ctx, id, &active{Channel: ch, last: last})
			status := uint32(0)
			if err != nil {
				status = 1
				fmt.Fprintf(ch.Stderr(), "craterium: %s\n", err)
				s.log.Info("sftp session ended", "server", id, "err", err)
			}
			ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
			ch.Close()
		}()
	}
}

func subsystem(payload []byte) string {
	var p struct{ Name string }
	if ssh.Unmarshal(payload, &p) != nil {
		return ""
	}
	return p.Name
}

func (s *Service) serve(ctx context.Context, id string, rwc io.ReadWriteCloser) error {
	v, err := s.store.Server(ctx, id)
	if err != nil {
		return errors.New("the server no longer exists")
	}
	rt := s.nodes(v.NodeID)
	if rt == nil {
		return errors.New("the server's node has no runtime")
	}
	sf, ok := rt.(nodes.SFTP)
	if !ok {
		return errors.New("SFTP is not available on this server's node")
	}
	defer s.Quota.Changed(id) // deletes and overwrites are not counted: measure again
	limit := v.DiskQuotaBytes()
	return sf.ServeSFTP(ctx, id, rwc, sftpd.Options{
		NoRead: s.NoRead,
		Grow:   func(n int64) error { return s.Quota.Grow(id, limit, n) },
		CanWrite: func() error {
			if st, _ := rt.Status(id); st == serverrt.StateInstalling {
				return errors.New("the server is installing; wait for it to finish")
			}
			if why := rt.Held(id); why != "" {
				return errors.New("the server is busy: " + why)
			}
			return nil
		},
	})
}

// active marks the session as used whenever bytes move.
type active struct {
	ssh.Channel
	last *atomic.Int64
}

func (a *active) Read(b []byte) (int, error) {
	n, err := a.Channel.Read(b)
	a.last.Store(time.Now().UnixNano())
	return n, err
}

func (a *active) Write(b []byte) (int, error) {
	a.last.Store(time.Now().UnixNano())
	return a.Channel.Write(b)
}

// ---- sessions ----

func (s *Service) add(sess *session) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.sessions[sess.serverID]
	if len(m) >= s.MaxPerServer {
		return false
	}
	if m == nil {
		m = map[*session]struct{}{}
		s.sessions[sess.serverID] = m
	}
	m[sess] = struct{}{}
	return true
}

func (s *Service) remove(sess *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions[sess.serverID], sess)
	if len(s.sessions[sess.serverID]) == 0 {
		delete(s.sessions, sess.serverID)
	}
}

// Sessions returns how many SFTP sessions of a server are open.
func (s *Service) Sessions(serverID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions[serverID])
}

// Kick closes every open session of a server (SFTP turned off, login changed).
func (s *Service) Kick(serverID string) {
	s.mu.Lock()
	var list []*session
	for sess := range s.sessions[serverID] {
		list = append(list, sess)
	}
	s.mu.Unlock()
	for _, sess := range list {
		sess.conn.Close()
	}
}

func (s *Service) closeAll() {
	s.mu.Lock()
	var ids []string
	for id := range s.sessions {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.Kick(id)
	}
}

// watch closes sessions that lost their right to exist in the meantime: SFTP
// turned off or the login changed in another way than through Kick, the user
// who turned it on lost the role, the server was deleted, or a restore holds
// its folder (it is swapped underneath).
func (s *Service) watch(ctx context.Context) {
	t := time.NewTicker(checkEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.check(ctx)
		}
	}
}

func (s *Service) check(ctx context.Context) {
	s.mu.Lock()
	var list []*session
	for _, m := range s.sessions {
		for sess := range m {
			list = append(list, sess)
		}
	}
	s.mu.Unlock()
	for _, sess := range list {
		v, err := s.authorized(ctx, sess.serverID, sess.version)
		if err == nil {
			if rt := s.nodes(v.NodeID); rt != nil && rt.Held(v.ID) != "" {
				err = errors.New("held for " + rt.Held(v.ID))
			}
		}
		if err != nil {
			s.log.Info("closing sftp session", "server", sess.serverID, "reason", err)
			sess.conn.Close()
		}
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
