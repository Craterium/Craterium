package httpapi

import (
	"context"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// ---- max players ----
//
// The limit comes from the server's own config file (server.properties, or
// velocity.toml / config.yml for proxies), read through the node runtime so it
// works for remote nodes too. That is one small file read per server and minute
// with no traffic to the game server itself; a status ping would show the
// running value but needs the server up and costs a connection each time.
// The file value takes effect on the next start, so it can be ahead of the
// running server for a while. -1 means unknown.

const (
	limitTTL     = time.Minute
	limitFailTTL = 15 * time.Second
	// limitWait bounds how long a server list waits for files not read yet.
	limitWait = 1500 * time.Millisecond
)

type limitEntry struct {
	n    int
	at   time.Time
	ttl  time.Duration
	busy bool // a refresh is running
}

type playerLimits struct {
	mu sync.Mutex
	m  map[string]*limitEntry
}

// peek returns the cached limit, or -1.
func (p *playerLimits) peek(id string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.m[id]; e != nil && !e.at.IsZero() {
		return e.n
	}
	return -1
}

// forget drops a server's limit (after its config was edited).
func (p *playerLimits) forget(id string) {
	p.mu.Lock()
	delete(p.m, id)
	p.mu.Unlock()
}

// loadPlayerLimits refreshes the cached limits of list. Servers never read
// before are read now (in parallel, for at most limitWait); stale ones are
// refreshed in the background, so a slow node never slows the list down twice.
func (s *Server) loadPlayerLimits(ctx context.Context, list []*store.Server) {
	p := &s.netw.limits
	now := time.Now()
	var wg sync.WaitGroup
	done := make(chan struct{})
	for _, v := range list {
		if v.InstallState != store.InstallInstalled {
			continue
		}
		p.mu.Lock()
		e := p.m[v.ID]
		if e == nil {
			e = &limitEntry{n: -1}
			p.m[v.ID] = e
		}
		if e.busy || (!e.at.IsZero() && now.Sub(e.at) < e.ttl) {
			p.mu.Unlock()
			continue
		}
		first := e.at.IsZero()
		e.busy = true
		p.mu.Unlock()

		v := v
		read := func() {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			n, err := s.readMaxPlayers(rctx, v)
			p.mu.Lock()
			if cur := p.m[v.ID]; cur == e { // not forgotten meanwhile
				e.n, e.at, e.ttl, e.busy = n, time.Now(), limitTTL, false
				if err != nil {
					e.ttl = limitFailTTL
				}
			}
			p.mu.Unlock()
		}
		if first {
			wg.Add(1)
			go func() { defer wg.Done(); read() }()
		} else {
			go read()
		}
	}
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(limitWait):
	case <-ctx.Done():
	}
}

// limitFile names the file that holds the player limit and how to read it.
func limitFile(v *store.Server) (string, func(string) int) {
	switch {
	case v.Software == "velocity":
		return "velocity.toml", velocityMaxPlayers
	case v.Kind == "proxy" && (v.Software == "bungeecord" || v.Software == "waterfall"):
		return "config.yml", bungeeMaxPlayers
	case v.Kind == "proxy":
		return "", nil
	default:
		return "server.properties", propertiesMaxPlayers
	}
}

func (s *Server) readMaxPlayers(ctx context.Context, v *store.Server) (int, error) {
	file, parse := limitFile(v)
	if file == "" {
		return -1, nil
	}
	rt := s.nodes.For(v.NodeID)
	if rt == nil {
		return -1, errors.New("no runtime")
	}
	var tf fileops.TextFile
	if err := rt.FileOp(ctx, v.ID, fileops.OpRead, fileops.PathParams{Path: file}, &tf); err != nil {
		return -1, err
	}
	return parse(tf.Content), nil
}

// propertiesMaxPlayers reads max-players from server.properties (default 20,
// as the server writes it on first start).
func propertiesMaxPlayers(content string) int {
	for line := range strings.Lines(content) {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' || line[0] == '!' {
			continue
		}
		k, val, ok := strings.Cut(line, "=")
		if !ok {
			k, val, ok = strings.Cut(line, ":")
		}
		if ok && strings.TrimSpace(k) == "max-players" {
			return atoiOr(strings.TrimSpace(val), -1)
		}
	}
	return 20
}

var (
	velocityMaxRe = regexp.MustCompile(`(?m)^\s*show-max-players\s*=\s*(-?\d+)`)
	bungeeMaxRe   = regexp.MustCompile(`(?m)^\s*-?\s*max_players\s*:\s*(-?\d+)`)
)

func velocityMaxPlayers(content string) int {
	if m := velocityMaxRe.FindStringSubmatch(content); m != nil {
		return atoiOr(m[1], -1)
	}
	return 500 // Velocity's default
}

func bungeeMaxPlayers(content string) int {
	if m := bungeeMaxRe.FindStringSubmatch(content); m != nil {
		return atoiOr(m[1], -1)
	}
	return -1
}

func atoiOr(s string, def int) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return def
	}
	return n
}

// ---- DNS check ----

// Resolver is what the DNS check needs (net.DefaultResolver; tests replace it).
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

const dnsTTL = 30 * time.Second

type dnsEntry struct {
	ips []netip.Addr
	err error
	at  time.Time
}

type networkState struct {
	limits   playerLimits
	resolver Resolver
	localIPs func() []netip.Addr

	mu  sync.Mutex
	dns map[string]dnsEntry
}

func newNetworkState() *networkState {
	return &networkState{
		limits:   playerLimits{m: map[string]*limitEntry{}},
		resolver: net.DefaultResolver,
		localIPs: interfaceIPs,
		dns:      map[string]dnsEntry{},
	}
}

// interfaceIPs are this machine's addresses, without loopback and link-local.
func interfaceIPs() []netip.Addr {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, a := range addrs {
		pf, err := netip.ParsePrefix(a.String())
		if err != nil {
			continue
		}
		ip := pf.Addr().Unmap()
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
			continue
		}
		out = append(out, ip)
	}
	return out
}

// resolve looks up hosts in parallel, with a short cache.
func (n *networkState) resolve(ctx context.Context, hosts []string) map[string]dnsEntry {
	out := map[string]dnsEntry{}
	seen := map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	now := time.Now()
	for _, h := range hosts {
		if seen[h] {
			continue
		}
		seen[h] = true
		n.mu.Lock()
		e, ok := n.dns[h]
		n.mu.Unlock()
		if ok && now.Sub(e.at) < dnsTTL {
			mu.Lock()
			out[h] = e
			mu.Unlock()
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			lctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			ips, err := n.resolver.LookupNetIP(lctx, "ip", h)
			for i := range ips {
				ips[i] = ips[i].Unmap()
			}
			slices.SortFunc(ips, func(a, b netip.Addr) int { return a.Compare(b) })
			ips = slices.Compact(ips)
			e := dnsEntry{ips: ips, err: err, at: time.Now()}
			n.mu.Lock()
			n.dns[h] = e
			n.mu.Unlock()
			mu.Lock()
			out[h] = e
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

// isPublicIP: reachable from the internet (not private, CGNAT, loopback, ...).
func isPublicIP(a netip.Addr) bool {
	a = a.Unmap()
	cgnat := netip.MustParsePrefix("100.64.0.0/10")
	return a.IsGlobalUnicast() && !a.IsPrivate() && !cgnat.Contains(a)
}

// DNS check results.
const (
	dnsOK         = "ok"         // every address is one of the panel's
	dnsPartial    = "partial"    // some are
	dnsOther      = "other"      // none are, and the panel's public address is known
	dnsUnknown    = "unknown"    // resolves, but the panel's public address is not known
	dnsUnresolved = "unresolved" // no address (no record, or the lookup failed)
)

type dnsCheck struct {
	Status string   `json:"status"`
	IPs    []string `json:"ips"`
	Error  string   `json:"error,omitempty"`
}

// panelAddrs is what the DNS check compares against.
type panelAddrs struct {
	// PublicHost is the host of the panel's public URL ("" if it is localhost or unset).
	PublicHost    string   `json:"public_host"`
	PublicHostIPs []string `json:"public_host_ips"`
	LocalIPs      []string `json:"local_ips"`
	// Known: at least one of these is a public address, so "points elsewhere" means something.
	Known bool `json:"known"`
	set   map[netip.Addr]bool
	first string // a public address players could type
}

func strs(ips []netip.Addr) []string {
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

func checkDNS(e dnsEntry, p panelAddrs) dnsCheck {
	c := dnsCheck{IPs: strs(e.ips)}
	if e.err != nil || len(e.ips) == 0 {
		c.Status = dnsUnresolved
		var de *net.DNSError
		switch {
		case errors.As(e.err, &de) && de.IsNotFound:
			c.Error = "No DNS record for this name."
		case errors.As(e.err, &de) && de.IsTimeout:
			c.Error = "The DNS lookup timed out."
		case e.err != nil:
			c.Error = "The DNS lookup failed."
		default:
			c.Error = "No DNS record for this name."
		}
		return c
	}
	hits := 0
	for _, ip := range e.ips {
		if p.set[ip] {
			hits++
		}
	}
	switch {
	case hits == len(e.ips):
		c.Status = dnsOK
	case hits > 0:
		c.Status = dnsPartial
	case p.Known:
		c.Status = dnsOther
	default:
		c.Status = dnsUnknown
	}
	return c
}

// ---- GET /network ----

type routeServer struct {
	ID         string         `json:"id"`
	Name       string         `json:"name"`
	Kind       string         `json:"kind"`
	NodeID     string         `json:"node_id"`
	NodeName   string         `json:"node_name"`
	State      serverrt.State `json:"state"`
	Installed  bool           `json:"installed"`
	Sleep      bool           `json:"sleep"`
	WakeMode   string         `json:"wake_mode"`
	Players    int            `json:"players"`
	MaxPlayers int            `json:"max_players"`
	Bedrock    bool           `json:"bedrock"` // takes Bedrock players (Floodgate)
}

type networkRoute struct {
	// Hostname the proxy matches; "" is the catch-all route of the default
	// server (players who connect by IP or an unknown name).
	Hostname string `json:"hostname"`
	// Address is what players type ("" when not known).
	Address string      `json:"address"`
	Default bool        `json:"default"`
	Server  routeServer `json:"server"`
	DNS     *dnsCheck   `json:"dns"`
}

type networkView struct {
	ProxyEnabled bool   `json:"proxy_enabled"`
	Listen       string `json:"listen"`
	Port         int    `json:"port"`
	// DefaultPort is proxy.addr's port; Port differs when an admin chose
	// another in the web interface.
	DefaultPort int    `json:"default_port"`
	PortWarning string `json:"port_warning,omitempty"`
	// Players is the total over every server (-1 when the proxy is off).
	Players  int            `json:"players"`
	Panel    panelAddrs     `json:"panel"`
	Routes   []networkRoute `json:"routes"`
	Unrouted []routeServer  `json:"unrouted"` // servers without a hostname that are not the default
}

// withPort adds the proxy's port to host unless it is the default 25565.
func withPort(host string, port int) string {
	if host == "" || port == 25565 || port == 0 {
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func (s *Server) panelAddrs(ctx context.Context, publicURL string) panelAddrs {
	p := panelAddrs{set: map[netip.Addr]bool{}, PublicHostIPs: []string{}}
	local := s.netw.localIPs()
	p.LocalIPs = strs(local)
	for _, ip := range local {
		p.set[ip] = true
	}
	if u, err := url.Parse(publicURL); err == nil {
		h := u.Hostname()
		if ip, err := netip.ParseAddr(h); err == nil {
			if !ip.IsLoopback() {
				p.PublicHost = h
				p.PublicHostIPs = []string{ip.Unmap().String()}
				p.set[ip.Unmap()] = true
			}
		} else if h != "" && h != "localhost" && !strings.HasSuffix(h, ".localhost") {
			p.PublicHost = h
			e := s.netw.resolve(ctx, []string{h})[h]
			p.PublicHostIPs = strs(e.ips)
			for _, ip := range e.ips {
				if !ip.IsLoopback() {
					p.set[ip] = true
				}
			}
		}
	}
	all := slices.SortedFunc(maps.Keys(p.set), func(a, b netip.Addr) int { return a.Compare(b) })
	for _, ip := range all {
		if isPublicIP(ip) {
			p.Known = true
			if p.first == "" || ip.Is4() && !netip.MustParseAddr(p.first).Is4() {
				p.first = ip.String()
			}
		}
	}
	return p
}

func (s *Server) network(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	list, err := s.store.Servers(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	list = s.visibleServers(r, list)
	e, err := s.settings(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	names := s.nodeNames(ctx)
	defID := s.defaultServer()
	s.loadPlayerLimits(ctx, list)

	out := networkView{ProxyEnabled: s.proxy != nil, Listen: s.proxyAddr(), Port: s.proxyPort(), Players: -1, Routes: []networkRoute{}, Unrouted: []routeServer{}}
	if s.proxyLn != nil {
		out.DefaultPort, out.PortWarning = s.proxyLn.DefaultPort(), s.proxyLn.Warning()
	}
	if out.ProxyEnabled {
		out.Players = 0
	}
	publicURL := e.PublicURL
	if publicURL == "" {
		publicURL = requestOrigin(r)
	}
	var hosts []string
	for _, v := range list {
		if v.Hostname != "" {
			hosts = append(hosts, v.Hostname)
		}
	}
	// the panel's own name and the route names resolve together
	resolved := make(chan map[string]dnsEntry, 1)
	go func() { resolved <- s.netw.resolve(ctx, hosts) }()
	out.Panel = s.panelAddrs(ctx, publicURL)
	dns := <-resolved

	defaultAddr := out.Panel.PublicHost
	if defaultAddr == "" {
		defaultAddr = out.Panel.first
	}
	for _, v := range list {
		rs := routeServer{
			ID: v.ID, Name: v.Name, Kind: v.Kind, NodeID: v.NodeID, NodeName: names[v.NodeID],
			State: serverrt.StateStopped, Installed: v.InstallState == store.InstallInstalled,
			Sleep: v.Sleep, WakeMode: v.WakeMode, Players: -1, MaxPlayers: s.netw.limits.peek(v.ID), Bedrock: v.Bedrock,
		}
		if rt := s.nodes.For(v.NodeID); rt != nil {
			rs.State, _ = rt.Status(v.ID)
		} else {
			rs.State = serverrt.StateUnknown
		}
		if out.ProxyEnabled {
			rs.Players = s.players(v.ID)
			out.Players += rs.Players
		}
		isDefault := v.ID == defID
		if v.Hostname != "" {
			c := checkDNS(dns[v.Hostname], out.Panel)
			out.Routes = append(out.Routes, networkRoute{Hostname: v.Hostname, Address: withPort(v.Hostname, out.Port), Default: isDefault, Server: rs, DNS: &c})
		}
		if isDefault {
			out.Routes = append(out.Routes, networkRoute{Address: withPort(defaultAddr, out.Port), Default: true, Server: rs})
		}
		if v.Hostname == "" && !isDefault {
			out.Unrouted = append(out.Unrouted, rs)
		}
	}
	slices.SortStableFunc(out.Routes, func(a, b networkRoute) int {
		// the catch-all route last
		if (a.Hostname == "") != (b.Hostname == "") {
			if a.Hostname == "" {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Hostname, b.Hostname)
	})
	writeJSON(w, http.StatusOK, out)
}

// ---- GET /events ----

// eventActions are the audit entries the dashboard shows: what happened to
// servers, not who signed in or which file changed.
var eventActions = []string{
	"server.created", "server.deleted", "server.reinstall",
	"server.start", "server.stop", "server.restart", "server.kill",
	"server.wake", "server.sleep",
	"backup.created", "backup.uploaded", "backup.restore", "schedule.run",
}

// eventTypes are the filters of GET /events?type=: groups of eventActions.
var eventTypes = map[string][]string{
	"power":     {"server.start", "server.stop", "server.restart", "server.kill"},
	"sleep":     {"server.wake", "server.sleep"},
	"lifecycle": {"server.created", "server.deleted", "server.reinstall"},
	"backup":    {"backup.created", "backup.uploaded", "backup.restore"},
	"schedule":  {"schedule.run"},
}

type eventView struct {
	At         time.Time `json:"at"`
	Action     string    `json:"action"`
	UserName   string    `json:"user_name"` // "" = the panel itself
	ServerID   string    `json:"server_id"`
	ServerName string    `json:"server_name"` // "" when the server is gone
	Detail     string    `json:"detail"`
	// Cursor identifies the event; before=<cursor> lists the older ones.
	Cursor string `json:"cursor"`
}

// GET /events?limit=&before=&server=&type=: newest first; "next" is the
// cursor for the page after this one ("" at the end).
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	qv := r.URL.Query()
	limit := atoiOr(qv.Get("limit"), 20)
	limit = min(max(limit, 1), 100)
	q := store.AuditQuery{Actions: eventActions, Target: qv.Get("server"), Before: qv.Get("before"), Limit: limit + 1}
	if t := qv.Get("type"); t != "" {
		if q.Actions = eventTypes[t]; q.Actions == nil {
			problem(w, http.StatusUnprocessableEntity, "Type must be power, sleep, lifecycle, backup or schedule.")
			return
		}
	}
	if q.Before != "" && !store.ValidAuditCursor(q.Before) {
		problem(w, http.StatusUnprocessableEntity, "Bad cursor.")
		return
	}
	if s.limited(r) {
		// only the servers this user can see; deleted ones are gone for them
		all, err := s.store.Servers(r.Context())
		if err != nil {
			s.internal(w, r, err)
			return
		}
		q.Targets = []string{}
		for _, v := range s.visibleServers(r, all) {
			q.Targets = append(q.Targets, v.ID)
		}
	}
	list, err := s.store.QueryAudit(r.Context(), q)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	next := ""
	if len(list) > limit {
		list = list[:limit]
		next = list[limit-1].Cursor
	}
	servers, err := s.store.Servers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	names := map[string]string{}
	for _, v := range servers {
		names[v.ID] = v.Name
	}
	out := make([]eventView, 0, len(list))
	for _, e := range list {
		ev := eventView{At: e.At, Cursor: e.Cursor, Action: e.Action, UserName: e.UserName, ServerID: e.Target, ServerName: names[e.Target]}
		switch e.Action {
		case "server.deleted":
			if ev.ServerName == "" {
				ev.ServerName = e.Detail // the name at the time
			}
		case "server.wake", "server.sleep":
			ev.Detail = e.Detail
		}
		out = append(out, ev)
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": out, "next": next})
}
