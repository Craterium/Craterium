package gameproxy

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Server states as the runtime reports them.
const (
	StateRunning  = "running"
	StateStarting = "starting"
	StateStopping = "stopping"
)

// Target is a server the proxy can route to.
type Target struct {
	ServerID string
	Name     string
	Addr     string // backend address, e.g. 127.0.0.1:30001 (when Dial is nil)
	// Dial connects to the backend; for servers on remote nodes it opens a
	// stream through the node's agent.
	Dial          func(ctx context.Context) (net.Conn, error)
	State         string // running, starting, stopped, ...
	Installed     bool
	ProxyProtocol bool // the backend expects a PROXY v2 header
	Sleep         bool
	WakeMode      string // limbo, hold, kick
	IdleMinutes   int
	OfflineMOTD   string
	// Bedrock: the server has Floodgate and takes players that come through
	// the panel's Geyser (see ServeGeyser).
	Bedrock bool
	// Console shows ops waiting in the limbo the server's console while it
	// starts; nil turns that off.
	Console OpConsole
	// Watermark shows "craterium.app" in the limbo.
	Watermark bool
	// LimboWorld is where players wait in the limbo: "void" (also ""), "room"
	// (a small built room) or "custom": the structure file at LimboStructure.
	LimboWorld     string
	LimboStructure string
	// Access is the server's whitelist; only players on it (or operators) may
	// wake the server while it is on. nil: anyone may.
	Access Access
}

// Access is a server's whitelist as the proxy checks it before waking the server.
type Access interface {
	// Whitelist reports whether the server's whitelist is on and whether the
	// server runs in online mode.
	Whitelist(ctx context.Context) (on, onlineMode bool, err error)
	// Allowed reports whether the player is on the whitelist or an operator.
	// uuid is the account Mojang verified, or zero: then the name decides.
	Allowed(ctx context.Context, name string, uuid [16]byte, bedrock bool) (bool, error)
}

// WakeCheck asks whether a player whose account Mojang verified may wake the server.
type WakeCheck func(ctx context.Context, name string, uuid [16]byte) (bool, error)

// NotWhitelisted is the message for a player who may not wake a server.
func NotWhitelisted(name string) string {
	return name + " is sleeping, and only players on its whitelist can wake it up."
}

// OpConsole is a server's console for its operators, as the limbo uses it.
type OpConsole interface {
	// Op reports whether name is a full operator (level 4) in ops.json of an
	// online-mode server, and the UUID the entry holds. The limbo shows the
	// console only after Mojang confirmed the player owns that UUID.
	Op(ctx context.Context, name string) (uuid [16]byte, ok bool)
	// Follow returns the latest lines and then each new one until stop is
	// called. The channel closes when the console ends.
	Follow() (recent []string, lines <-chan string, stop func())
}

// Directory resolves hostnames and controls servers. The panel implements it
// with the store and the local runtime.
type Directory interface {
	Lookup(host string) (Target, bool)
	Get(serverID string) (Target, bool)
	Targets() []Target
	Start(serverID string) error
	Stop(serverID string) error
}

// Bans reports whether ip may not connect to serverID ("" = network-wide).
type Bans interface {
	Banned(ip netip.Addr, serverID string) (reason string, banned bool)
}

// LimboFunc holds a player in limbo until the server is up, then transfers them.
// It owns the connection; br holds bytes already read after the handshake.
// start starts the server (once, however often it is called). With check set,
// the limbo verifies the player's account with Mojang and calls start only if
// check allows them.
type LimboFunc func(ctx context.Context, conn net.Conn, br *bufio.Reader, hs Handshake, t Target, start func() <-chan error, check WakeCheck)

const (
	handshakeTimeout = 10 * time.Second
	dialTimeout      = 5 * time.Second
	// holdTimeout stays below the client's 30 s login timeout.
	holdTimeout = 25 * time.Second
	// startTimeout bounds how long a waking server may take before players are told.
	startTimeout = 3 * time.Minute
	// maxPerIP bounds connections from one IPv4 address or one IPv6 /64 (one
	// host usually owns the whole /64).
	maxPerIP = 16
	// maxConns bounds all connections, players included, so a flood from many
	// addresses cannot take the panel process down with it.
	maxConns = 8192
	// knownAfter: a forwarded login that stays connected this long counts as
	// a player who joined (Guard.Seen). Bots the server refuses, and players
	// it kicks (whitelist, ban, wrong version), are gone well before.
	knownAfter = 20 * time.Second
	// shortSession: a forwarded login that ends sooner is suspicious.
	shortSession = 3 * time.Second
)

type Proxy struct {
	dir   Directory
	bans  Bans
	log   *slog.Logger
	Limbo LimboFunc
	// LimboSupports reports whether Limbo can serve a protocol version.
	LimboSupports func(protocol int32) bool
	// BedrockStatus answers Geyser's server list pings (its MOTD and player
	// count passthrough). nil: a generic entry.
	BedrockStatus func() (motd string, online, max int)
	// OnPlayer is told when a login is forwarded to a server and when that
	// connection ends (notifications). It must not block. Set before Serve.
	OnPlayer func(serverID, name string, joined bool)
	// OnSession is told when a forwarded login that lasted at least as long
	// as a known player's (knownAfter) ends: the player profile's sessions.
	// It must not block. Set before Serve.
	OnSession func(serverID string, who LoginStart, start, end time.Time)
	// Guard is the bot protection (guard.go): rate limits and "under attack"
	// mode. Always set; configure it before Serve.
	Guard *Guard

	mu       sync.Mutex
	perIP    map[netip.Addr]int // by limitKey
	total    int
	players  map[string]int       // forwarded logins per server
	idleFrom map[string]time.Time // when a running server last had no players
	// online are the players behind each forwarded login, per server and
	// connection. Kept in memory only and without addresses.
	online map[string]map[uint64]OnlinePlayer
	connID uint64

	knownAfter time.Duration // see the constant; tests shorten it
	now        func() time.Time
}

// OnlinePlayer is a player the proxy forwards to a server right now.
type OnlinePlayer struct {
	Name string `json:"name"`
	// UUID is what the client sent ("" before 1.19.1). Offline-mode servers
	// use the OfflinePlayer:<name> UUID instead.
	UUID     string    `json:"uuid"`
	Since    time.Time `json:"since"`
	Protocol int32     `json:"protocol"`
	// Bedrock: the player came through Geyser.
	Bedrock bool `json:"bedrock,omitempty"`
}

func New(dir Directory, bans Bans, log *slog.Logger) *Proxy {
	return &Proxy{
		dir: dir, bans: bans, log: log,
		perIP: map[netip.Addr]int{}, players: map[string]int{}, idleFrom: map[string]time.Time{},
		online:     map[string]map[uint64]OnlinePlayer{},
		Guard:      NewGuard(),
		now:        time.Now,
		knownAfter: knownAfter,
	}
}

// Online lists the players the proxy forwards to serverID, oldest first. A
// name that is connected twice (a second login the server will refuse or
// that replaces the first) is listed once, with its newest connection.
func (p *Proxy) Online(serverID string) []OnlinePlayer {
	p.mu.Lock()
	byName := map[string]OnlinePlayer{}
	for _, pl := range p.online[serverID] {
		k := strings.ToLower(pl.Name)
		if cur, ok := byName[k]; !ok || pl.Since.After(cur.Since) {
			byName[k] = pl
		}
	}
	p.mu.Unlock()
	out := make([]OnlinePlayer, 0, len(byName))
	for _, pl := range byName {
		out = append(out, pl)
	}
	slices.SortFunc(out, func(a, b OnlinePlayer) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out
}

// Serve accepts players until ctx ends.
func (p *Proxy) Serve(ctx context.Context, ln net.Listener) error {
	go p.idleLoop(ctx)
	go p.guardLoop(ctx)
	return acceptLoop(ctx, ln, func(c net.Conn) { p.handle(ctx, c) })
}

// Accept takes players from one more listener, for a proxy already running
// Serve. Closing ln stops it; players who came in through it stay connected.
func (p *Proxy) Accept(ctx context.Context, ln net.Listener) error {
	return acceptLoop(ctx, ln, func(c net.Conn) { p.handle(ctx, c) })
}

// ServeGeyser accepts the connections of the panel's own Geyser (Bedrock
// players) until ctx ends. ln must listen on a loopback address: only Geyser,
// running on this host or in the panel's network namespace, may reach it.
// Every connection must start with a PROXY protocol header carrying the
// Bedrock player's address; nothing else is accepted here. The public
// listener (Serve) never reads such a header, so nobody can forge an address
// or pass for a Bedrock player there.
func (p *Proxy) ServeGeyser(ctx context.Context, ln net.Listener) error {
	return acceptLoop(ctx, ln, func(c net.Conn) { p.handleGeyser(ctx, c) })
}

func acceptLoop(ctx context.Context, ln net.Listener, handle func(net.Conn)) error {
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return err
		}
		go handle(c)
	}
}

// Players returns how many players the proxy currently routes to serverID.
func (p *Proxy) Players(serverID string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.players[serverID]
}

func addrOf(a net.Addr) netip.AddrPort {
	if ta, ok := a.(*net.TCPAddr); ok {
		return ta.AddrPort()
	}
	ap, _ := netip.ParseAddrPort(a.String())
	return ap
}

// limitKey is what the per-address limit counts: the IPv4 address, or the /64
// of an IPv6 address.
func limitKey(a netip.Addr) netip.Addr {
	a = a.Unmap()
	if a.Is6() {
		if pf, err := a.Prefix(64); err == nil {
			return pf.Addr()
		}
	}
	return a
}

func (p *Proxy) handle(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	p.serveConn(ctx, conn, bufio.NewReaderSize(conn, 4096), addrOf(conn.RemoteAddr()), false)
}

// handleGeyser reads the PROXY header Geyser puts in front of each
// connection and serves the Bedrock player behind it.
func (p *Proxy) handleGeyser(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	if !addrOf(conn.RemoteAddr()).Addr().Unmap().IsLoopback() {
		return // only Geyser on this host; the listener is on loopback anyway
	}
	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	br := bufio.NewReaderSize(conn, 8192)
	src, err := ReadProxyHeader(br)
	if err != nil {
		p.log.Debug("geyser connection without a valid PROXY header", "err", err)
		return
	}
	if !src.IsValid() {
		// LOCAL command (health checks): no player behind it
		src = addrOf(conn.RemoteAddr())
	}
	p.serveConn(ctx, conn, br, src, true)
}

// serveConn routes one connection. client is the player's address; bedrock
// marks connections that came through Geyser.
func (p *Proxy) serveConn(ctx context.Context, conn net.Conn, br *bufio.Reader, client netip.AddrPort, bedrock bool) {
	ip := limitKey(client.Addr())

	p.mu.Lock()
	if p.perIP[ip] >= maxPerIP || p.total >= maxConns {
		p.mu.Unlock()
		return
	}
	p.perIP[ip]++
	p.total++
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		if p.perIP[ip]--; p.perIP[ip] <= 0 {
			delete(p.perIP, ip)
		}
		p.total--
		p.mu.Unlock()
	}()

	_ = conn.SetDeadline(time.Now().Add(handshakeTimeout))
	if !bedrock && looksHTTP(br) {
		p.serveHTTP(conn, br, client, ip) // a plugin's web page or resource pack (http.go)
		return
	}
	maxHost := 255 + 64
	if bedrock {
		// Floodgate appends its encrypted player data to the hostname
		maxHost = maxGeyserHost
	}
	hs, err := readHandshake(br, maxHost)
	if err != nil {
		return // garbage, port scanners, legacy pings
	}
	login := hs.Intent != IntentStatus
	if !login && !bedrock && !p.Guard.AllowPing(client.Addr()) {
		return // over the ping limit: no answer at all, the cheapest refusal
	}
	if bedrock && !login {
		// Geyser's MOTD and player count passthrough: one answer for the
		// whole network, without waking or even asking a server
		motd, online, max := "Craterium", 0, 0
		if p.BedrockStatus != nil {
			motd, online, max = p.BedrockStatus()
		}
		p.answerStatus(conn, br, hs, motd, online, max)
		return
	}
	if !bedrock && HasFloodgateData(hs.Host) {
		// Floodgate trusts this data once it decrypts; it may only come from
		// the panel's Geyser, never from a Java client on the public port
		if login {
			conn.Write(LoginDisconnect("Bedrock players connect through the Bedrock port."))
		}
		return
	}
	host := RouteHost(hs.Host)

	if reason, banned := p.bans.Banned(ip, ""); banned {
		if login {
			conn.Write(LoginDisconnect(banMessage("this network", reason)))
		}
		return
	}
	t, ok := p.dir.Lookup(host)
	if login {
		// no addresses in the log (privacy): the name, the route and the edition
		p.log.Debug("login", "host", host, "server", t.ServerID, "bedrock", bedrock, "protocol", hs.Protocol)
	}
	if !ok {
		if login {
			if reason := p.Guard.AllowLogin("", client.Addr(), false); reason != "" {
				conn.Write(LoginDisconnect(RefusalMessage(reason)))
				return
			}
			conn.Write(LoginDisconnect("There is no server at " + host + "."))
		} else {
			p.answerStatus(conn, br, hs, "§cNo server at §f"+host, 0, 0)
		}
		return
	}
	if reason, banned := p.bans.Banned(ip, t.ServerID); banned {
		if login {
			conn.Write(LoginDisconnect(banMessage(t.Name, reason)))
		}
		return
	}
	if bedrock && !t.Bedrock {
		// without Floodgate the server would ask Mojang to verify a Bedrock
		// account and fail with a confusing error
		p.log.Debug("bedrock player refused: the server has no Floodgate", "server", t.ServerID)
		conn.Write(LoginDisconnect(NoBedrockMessage(t.Name)))
		return
	}

	// Login Start names the player: read it here for the bot protection,
	// then pass it on unchanged. Logins that only get "offline" or "not
	// installed" are answered without it (after the rate limits).
	var loginStart []byte
	var who LoginStart
	if login && (t.State == StateRunning || (t.Installed && (t.Sleep || t.State == StateStarting))) {
		pkt, err := ReadPacket(br, MaxLoginStart)
		if err != nil || pkt.ID != 0x00 {
			return
		}
		loginStart = Frame(pkt.ID, pkt.Data)
		who, _ = ParseLoginStart(hs.Protocol, pkt.Data)
		known := p.Guard.IsKnown(who)
		// rate limits before anything else is done for the login; a refused
		// login never wakes a server
		if reason := p.Guard.AllowLogin(t.ServerID, client.Addr(), known); reason != "" {
			p.log.Debug("login refused", "reason", reason, "server", t.ServerID)
			conn.Write(LoginDisconnect(RefusalMessage(reason)))
			return
		}
		v := p.Guard.CheckPlayer(t.ServerID, who, client.Addr(), known)
		if v.NeedWhitelist && !p.Guard.Whitelisted(ctx, t, who, bedrock) {
			v.Refused = RefusedUnknown
		}
		if v.Refused != "" {
			// Debug: under a flood this would be a line per bot
			p.log.Debug("login refused", "reason", v.Refused, "server", t.ServerID, "player", who.Name)
			conn.Write(LoginDisconnect(RefusalMessage(v.Refused)))
			return
		}
	}

	if login && loginStart == nil {
		if reason := p.Guard.AllowLogin(t.ServerID, client.Addr(), false); reason != "" {
			conn.Write(LoginDisconnect(RefusalMessage(reason)))
			return
		}
	}

	switch {
	case t.State == StateRunning:
		p.forward(conn, br, hs, t, client, bedrock, loginStart)
	case !login:
		p.answerStatus(conn, br, hs, statusMOTD(t), 0, 0)
	case !t.Installed:
		conn.Write(LoginDisconnect(t.Name + " is not installed yet."))
	case !t.Sleep && t.State != StateStarting:
		conn.Write(LoginDisconnect(t.Name + " is offline."))
	default:
		p.wake(ctx, conn, br, hs, t, client, bedrock, loginStart, who)
	}
}

// NoBedrockMessage is shown to a Bedrock player who joins a server without
// Floodgate.
func NoBedrockMessage(name string) string {
	return name + " does not accept Bedrock players.\n\nJoin with Minecraft: Java Edition, or ask an admin to turn on Bedrock players for it."
}

func banMessage(where, reason string) string {
	msg := "You are banned from " + where + "."
	if reason != "" {
		msg += "\n\n" + reason
	}
	return msg
}

var ampCodes = regexp.MustCompile(`&[0-9a-fk-orA-FK-OR]`)

func statusMOTD(t Target) string {
	switch {
	case t.State == StateStarting:
		return "§e" + t.Name + " is starting…"
	case t.OfflineMOTD != "":
		// people type &a; clients only understand §a
		return ampCodes.ReplaceAllStringFunc(t.OfflineMOTD, func(m string) string { return "§" + strings.ToLower(m[1:]) })
	case t.Sleep:
		return "§7" + t.Name + " is sleeping.\n§aJoin to wake it up."
	default:
		return "§c" + t.Name + " is offline."
	}
}

// answerStatus replies to a server list ping for a server that is not running.
func (p *Proxy) answerStatus(conn net.Conn, br *bufio.Reader, hs Handshake, motd string, online, max int) {
	req, err := ReadPacket(br, 64)
	if err != nil || req.ID != 0x00 {
		return
	}
	if _, err := conn.Write(StatusResponse(hs.Protocol, motd, online, max)); err != nil {
		return
	}
	ping, err := ReadPacket(br, 64)
	if err != nil || ping.ID != 0x01 || len(ping.Data) != 8 {
		return
	}
	conn.Write(Frame(0x01, ping.Data))
}

// forward connects the player to the backend and copies bytes both ways.
// loginStart is the Login Start frame when the caller already read it.
func (p *Proxy) forward(conn net.Conn, br *bufio.Reader, hs Handshake, t Target, client netip.AddrPort, bedrock bool, loginStart []byte) {
	// a login is followed by Login Start (name and UUID): read it for the
	// online list, then pass it on unchanged
	var who LoginStart
	if loginStart != nil {
		if pkt, err := ReadPacket(bufio.NewReader(bytes.NewReader(loginStart)), MaxLoginStart); err == nil {
			who, _ = ParseLoginStart(hs.Protocol, pkt.Data)
		}
	} else if hs.Intent != IntentStatus {
		pkt, err := ReadPacket(br, MaxLoginStart)
		if err != nil {
			return
		}
		loginStart = Frame(pkt.ID, pkt.Data)
		if pkt.ID == 0x00 {
			who, _ = ParseLoginStart(hs.Protocol, pkt.Data)
		}
	}
	backend, err := p.dial(t)
	if err != nil {
		if hs.Intent != IntentStatus {
			conn.Write(LoginDisconnect(t.Name + " is not reachable right now. Try again in a moment."))
		}
		p.log.Warn("backend unreachable", "server", t.ServerID, "err", err)
		return
	}
	defer backend.Close()

	var head []byte
	if t.ProxyProtocol {
		head = ProxyHeaderV2(client, addrOf(conn.LocalAddr()))
	}
	// the proxy did the transfer, so the backend sees a normal login and does not
	// need accepts-transfers=true
	if hs.Intent == IntentTransfer {
		hs.Intent = IntentLogin
	}
	head = append(head, hs.Encode()...)
	head = append(head, loginStart...)
	if n := br.Buffered(); n > 0 {
		b, _ := br.Peek(n)
		head = append(head, b...)
	}
	if _, err := backend.Write(head); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})

	if hs.Intent == IntentLogin {
		who.Bedrock = bedrock
		id := p.playerJoined(t.ServerID, who, hs.Protocol)
		defer p.playerLeft(t.ServerID, id)
		if p.OnPlayer != nil && who.Name != "" {
			p.OnPlayer(t.ServerID, who.Name, true)
			defer p.OnPlayer(t.ServerID, who.Name, false)
		}
		if who.Name != "" {
			defer p.watchSession(t.ServerID, who)()
		}
	}
	done := make(chan struct{}, 2)
	go func() { io.Copy(backend, conn); closeWrite(backend); done <- struct{}{} }()
	go func() { io.Copy(conn, backend); closeWrite(conn); done <- struct{}{} }()
	<-done
	// give the other direction a moment to flush a disconnect message
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

func closeWrite(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		tc.CloseWrite()
	} else {
		c.Close()
	}
}

// playerJoined counts a forwarded login and, when Login Start named the
// player, lists them as online. It returns the connection's id for playerLeft.
func (p *Proxy) playerJoined(id string, who LoginStart, protocol int32) uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.players[id]++
	delete(p.idleFrom, id)
	p.connID++
	if who.Name != "" {
		if p.online[id] == nil {
			p.online[id] = map[uint64]OnlinePlayer{}
		}
		p.online[id][p.connID] = OnlinePlayer{Name: who.Name, UUID: who.UUID, Since: p.now().UTC(), Protocol: protocol, Bedrock: who.Bedrock}
	}
	return p.connID
}

func (p *Proxy) playerLeft(id string, conn uint64) {
	p.mu.Lock()
	if m := p.online[id]; m != nil {
		delete(m, conn)
		if len(m) == 0 {
			delete(p.online, id)
		}
	}
	if p.players[id]--; p.players[id] <= 0 {
		delete(p.players, id)
		p.idleFrom[id] = p.now()
	}
	p.mu.Unlock()
}

// ---- waking ----

// startServer starts t once and returns a channel that gets nil when the server
// accepts connections, or an error. Several players joining at once share it.
func (p *Proxy) startServer(ctx context.Context, t Target) <-chan error {
	out := make(chan error, 1)
	if t.State != StateStarting && t.State != StateRunning {
		if err := p.dir.Start(t.ServerID); err != nil {
			// already starting (another player, or someone in the panel) is fine
			if cur, ok := p.dir.Get(t.ServerID); !ok || (cur.State != StateStarting && cur.State != StateRunning) {
				out <- err
				return out
			}
		}
		p.log.Info("waking server", "server", t.ServerID)
	}
	go func() {
		ctx, cancel := context.WithTimeout(ctx, startTimeout)
		defer cancel()
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for {
			cur, ok := p.dir.Get(t.ServerID)
			switch {
			case !ok:
				out <- errors.New("the server was deleted")
				return
			case cur.State == StateRunning:
				// "running" means the server logged "Done (…)!", which it only
				// does after binding its port; no probe connection needed (it
				// would show up as a dropped player in the server log)
				out <- nil
				return
			case cur.State != StateStarting:
				out <- fmt.Errorf("the server stopped while starting (%s)", cur.State)
				return
			}
			select {
			case <-ctx.Done():
				out <- errors.New("the server did not start in time")
				return
			case <-tick.C:
			}
		}
	}()
	return out
}

func (p *Proxy) wake(ctx context.Context, conn net.Conn, br *bufio.Reader, hs Handshake, t Target, client netip.AddrPort, bedrock bool, loginStart []byte, who LoginStart) {
	mode := WakeModeFor(t.WakeMode, bedrock)
	if mode == "limbo" && (p.Limbo == nil || hs.Protocol < MinTransferProtocol || (p.LimboSupports != nil && !p.LimboSupports(hs.Protocol))) {
		// no Transfer packet before 1.20.5; unknown packet ids for releases newer than the limbo's table
		mode = "hold"
	}
	// loginStart (read by serveConn) is passed on to the limbo or the server
	var check WakeCheck
	if t.Access != nil {
		actx, cancel := context.WithTimeout(ctx, 5*time.Second)
		on, online, err := t.Access.Whitelist(actx)
		cancel()
		if err != nil {
			p.log.Warn("whitelist unreadable, not waking", "server", t.ServerID, "err", err)
			conn.Write(LoginDisconnect(t.Name + " is sleeping, and its whitelist could not be read.\nTry again in a moment."))
			return
		}
		if on {
			if mode == "limbo" && online && !bedrock {
				// the limbo verifies the account with Mojang first: a name
				// alone is easy to claim
				access := t.Access
				check = func(ctx context.Context, name string, uuid [16]byte) (bool, error) {
					return access.Allowed(ctx, name, uuid, false)
				}
			} else {
				// hold and kick pass the login on to the server, which verifies
				// the account; here only the name can be checked
				actx, cancel := context.WithTimeout(ctx, 5*time.Second)
				ok, err := t.Access.Allowed(actx, who.Name, [16]byte{}, bedrock)
				cancel()
				if err != nil || !ok {
					if err != nil {
						p.log.Warn("whitelist unreadable, not waking", "server", t.ServerID, "err", err)
					}
					p.log.Info("wake refused: not on the whitelist", "server", t.ServerID, "player", who.Name)
					conn.Write(LoginDisconnect(NotWhitelisted(t.Name)))
					return
				}
			}
		}
	}

	var once sync.Once
	var ready <-chan error
	start := func() <-chan error {
		once.Do(func() { ready = p.startServer(ctx, t) })
		return ready
	}
	switch mode {
	case "kick":
		select {
		case err := <-start():
			if err != nil {
				conn.Write(LoginDisconnect(t.Name + " could not start: " + err.Error()))
				return
			}
			p.forwardFresh(conn, br, hs, t, client, bedrock, loginStart)
		default:
			conn.Write(LoginDisconnect(t.Name + " is starting up.\nJoin again in about 30 seconds."))
		}
	case "limbo":
		_ = conn.SetDeadline(time.Time{})
		// the limbo reads Login Start itself
		lbr := bufio.NewReader(io.MultiReader(bytes.NewReader(loginStart), br))
		p.Limbo(ctx, conn, lbr, hs, t, start, check)
	default: // hold
		ready := start()
		_ = conn.SetDeadline(time.Now().Add(holdTimeout + 5*time.Second))
		select {
		case err := <-ready:
			if err != nil {
				conn.Write(LoginDisconnect(t.Name + " could not start: " + err.Error()))
				return
			}
			p.forwardFresh(conn, br, hs, t, client, bedrock, loginStart)
		case <-time.After(holdTimeout):
			conn.Write(LoginDisconnect(t.Name + " is still starting.\nJoin again in a few seconds."))
		case <-ctx.Done():
		}
	}
}

// forwardFresh re-reads the target (its address and PROXY setting may have
// changed on start) and forwards.
func (p *Proxy) forwardFresh(conn net.Conn, br *bufio.Reader, hs Handshake, t Target, client netip.AddrPort, bedrock bool, loginStart []byte) {
	if cur, ok := p.dir.Get(t.ServerID); ok {
		t = cur
	}
	p.forward(conn, br, hs, t, client, bedrock, loginStart)
}

// WakeModeFor is the wake mode used for a player. Bedrock players never go
// to the limbo: Geyser does not follow a Transfer packet (it disconnects
// with "disconnect.transfer" unless an extension picks a Bedrock address,
// and the Java address would be the wrong one anyway), so they are held
// instead. Kick stays kick.
func WakeModeFor(mode string, bedrock bool) string {
	if bedrock && mode == "limbo" {
		return "hold"
	}
	return mode
}

// WakeModeForSoftware: Forge and NeoForge servers are held instead of sent
// to the limbo. The limbo is a vanilla server, and a Forge or NeoForge client
// with mods that need the loader on the server refuses to join one ("not
// running NeoForge"). Passing the loader's handshake would mean claiming
// every mod channel the client asks for and sending its registries, which
// differ per mod pack and loader version.
func WakeModeForSoftware(mode, software string) string {
	if mode == "limbo" && LimboUnsupported(software) {
		return "hold"
	}
	return mode
}

// LimboUnsupported: servers whose modded clients cannot join the limbo.
func LimboUnsupported(software string) bool {
	return software == "forge" || software == "neoforge"
}

// MinTransferProtocol is 1.20.5, the first version with the Transfer packet.
const MinTransferProtocol = 766

// watchSession records the player as known once the connection has lasted
// knownAfter, counts a session that ends within shortSession as suspicious,
// and hands a session of knownAfter or longer to OnSession when it ends. Call the returned func when the connection ends.
func (p *Proxy) watchSession(serverID string, who LoginStart) func() {
	start := p.now()
	timer := time.AfterFunc(p.knownAfter, func() {
		if p.Guard.Seen != nil {
			p.Guard.Seen(serverID, who)
		}
	})
	return func() {
		timer.Stop()
		end := p.now()
		if end.Sub(start) < shortSession {
			p.Guard.Suspicious()
		}
		if p.OnSession != nil && end.Sub(start) >= p.knownAfter {
			p.OnSession(serverID, who, start, end)
		}
	}
}

// guardLoop lets the bot protection switch off by itself when it is quiet.
func (p *Proxy) guardLoop(ctx context.Context) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			p.Guard.Tick()
		}
	}
}

// ---- idle stop ----

func (p *Proxy) idleLoop(ctx context.Context) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			p.stopIdle()
		}
	}
}

// stopIdle stops sleeping servers that had no players for their idle time.
func (p *Proxy) stopIdle() {
	now := p.now()
	for _, t := range p.dir.Targets() {
		p.mu.Lock()
		if t.State != StateRunning || !t.Sleep {
			delete(p.idleFrom, t.ServerID)
			p.mu.Unlock()
			continue
		}
		if p.players[t.ServerID] > 0 {
			p.mu.Unlock()
			continue
		}
		since, ok := p.idleFrom[t.ServerID]
		if !ok {
			p.idleFrom[t.ServerID] = now
			p.mu.Unlock()
			continue
		}
		p.mu.Unlock()
		if now.Sub(since) >= time.Duration(max(t.IdleMinutes, 1))*time.Minute {
			p.log.Info("stopping idle server", "server", t.ServerID, "idle_minutes", t.IdleMinutes)
			if err := p.dir.Stop(t.ServerID); err != nil {
				p.log.Warn("idle stop failed", "server", t.ServerID, "err", err)
			}
			p.mu.Lock()
			delete(p.idleFrom, t.ServerID)
			p.mu.Unlock()
		}
	}
}
