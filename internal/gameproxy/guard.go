package gameproxy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Bot protection (docs/decisions.md, "Bot protection"): rate limits on logins
// and status pings, a check of how many different names one address uses,
// and "under attack" mode, which lets only players seen before log in. It is
// turned on by hand or automatically when too many logins by unknown players
// (or logins over a rate limit) arrive, and off again after a quiet period.
// Everything is kept in memory and is bounded; nothing here stores addresses.

// Refusal reasons, as counted and shown in the panel and on /metrics.
const (
	RefusedRateNetwork = "rate_network" // logins over the network-wide rate
	RefusedRateServer  = "rate_server"  // logins over one server's rate
	RefusedRateAddress = "rate_address" // logins over one address's rate
	RefusedRateSubnet  = "rate_subnet"  // logins over one /24 or /48's rate
	RefusedNames       = "names"        // too many different names from one address
	RefusedUnknown     = "unknown"      // under attack: a player not seen before
	RefusedPings       = "pings"        // status pings over a rate (dropped silently)
)

// RefusedReasons lists every reason in display order.
var RefusedReasons = []string{RefusedRateNetwork, RefusedRateServer, RefusedRateAddress, RefusedRateSubnet, RefusedNames, RefusedUnknown, RefusedPings}

// Messages players see when a login is refused. Short, plain and they say
// what to do.
const (
	MsgBusy         = "Too many players are joining right now. Try again in a few seconds."
	MsgAddressBusy  = "Too many logins from your address. Wait a minute, then try again."
	MsgTooManyNames = "Too many different players joined from your address. Wait a few minutes, then try again."
	MsgKnownOnly    = "This server only lets in known players right now. Try again later."
)

// Limit is a token bucket: Burst logins (or pings) at once, refilled at
// PerMinute. Burst 0 turns the limit off.
type Limit struct {
	Burst     int `json:"burst"`
	PerMinute int `json:"per_minute"`
}

func (l Limit) on() bool { return l.Burst > 0 }

// Per-server overrides of "under attack" mode.
const (
	ServerAttackAlways = "always" // only known players, whatever the mode
	ServerAttackNever  = "never"  // never limited to known players
)

// ProtectionConfig are the bot protection settings.
type ProtectionConfig struct {
	Logins        Limit `json:"logins"`         // the whole network
	ServerLogins  Limit `json:"server_logins"`  // each server
	AddressLogins Limit `json:"address_logins"` // each IPv4 address or IPv6 /64
	SubnetLogins  Limit `json:"subnet_logins"`  // each IPv4 /24 or IPv6 /48
	Pings         Limit `json:"pings"`          // status pings, the whole network
	AddressPings  Limit `json:"address_pings"`  // status pings, each address
	// NamesPerAddress: an address may log in with this many different
	// unknown names within NamesWindow; 0 turns the check off.
	NamesPerAddress int `json:"names_per_address"`
	// Auto turns "under attack" mode on when AutoThreshold suspicious logins
	// (unknown players, logins over a rate limit) arrive within AutoSeconds,
	// and off after QuietMinutes below that.
	Auto          bool `json:"auto"`
	AutoThreshold int  `json:"auto_threshold"`
	AutoSeconds   int  `json:"auto_seconds"`
	QuietMinutes  int  `json:"quiet_minutes"`
	// AllowWhitelisted lets players on a server's whitelist or ops list in
	// while it only takes known players.
	AllowWhitelisted bool `json:"allow_whitelisted"`
	// Servers overrides the mode per server id: ServerAttackAlways or
	// ServerAttackNever.
	Servers map[string]string `json:"servers"`
}

// DefaultProtection: generous enough that a restart where every player
// rejoins at once, a LAN party behind one address or a server list site
// never notice, tight enough that a bot flood is cut to a trickle.
var DefaultProtection = ProtectionConfig{
	Logins:           Limit{Burst: 200, PerMinute: 1200}, // 20 a second
	ServerLogins:     Limit{Burst: 100, PerMinute: 600},  // 10 a second
	AddressLogins:    Limit{Burst: 10, PerMinute: 20},
	SubnetLogins:     Limit{Burst: 50, PerMinute: 120},
	Pings:            Limit{Burst: 500, PerMinute: 6000},
	AddressPings:     Limit{Burst: 30, PerMinute: 120},
	NamesPerAddress:  12,
	Auto:             true,
	AutoThreshold:    40,
	AutoSeconds:      30,
	QuietMinutes:     10,
	AllowWhitelisted: true,
}

// Bounds of the settings.
const (
	MaxLimitBurst   = 100000
	MaxLimitPerMin  = 1000000
	MaxAutoSeconds  = 300
	MaxQuietMinutes = 24 * 60
	// NamesWindow is how far back NamesPerAddress looks.
	NamesWindow = 10 * time.Minute
)

// Validate checks the settings and fills an empty Servers map.
func (c *ProtectionConfig) Validate() error {
	for _, l := range []Limit{c.Logins, c.ServerLogins, c.AddressLogins, c.SubnetLogins, c.Pings, c.AddressPings} {
		if l.Burst < 0 || l.Burst > MaxLimitBurst || l.PerMinute < 0 || l.PerMinute > MaxLimitPerMin {
			return fmt.Errorf("limits are 0 (off) to %d at once and 0 to %d a minute", MaxLimitBurst, MaxLimitPerMin)
		}
		if l.Burst > 0 && l.PerMinute == 0 {
			return errors.New("a limit that is on needs a rate per minute above 0")
		}
	}
	if c.NamesPerAddress < 0 || c.NamesPerAddress > 1000 {
		return errors.New("names per address is 0 (off) to 1000")
	}
	if c.AutoThreshold < 1 || c.AutoThreshold > 100000 {
		return errors.New("the automatic threshold is 1 to 100000 logins")
	}
	if c.AutoSeconds < 5 || c.AutoSeconds > MaxAutoSeconds {
		return fmt.Errorf("the automatic window is 5 to %d seconds", MaxAutoSeconds)
	}
	if c.QuietMinutes < 1 || c.QuietMinutes > MaxQuietMinutes {
		return fmt.Errorf("the quiet period is 1 to %d minutes", MaxQuietMinutes)
	}
	if c.Servers == nil {
		c.Servers = map[string]string{}
	}
	for id, v := range c.Servers {
		switch v {
		case ServerAttackAlways, ServerAttackNever:
		case "":
			delete(c.Servers, id)
		default:
			return fmt.Errorf("server override %q: use %q or %q", v, ServerAttackAlways, ServerAttackNever)
		}
	}
	return nil
}

// ProtectionState is whether "under attack" mode is on.
type ProtectionState struct {
	On bool `json:"on"`
	// Auto: turned on automatically (it then also turns off by itself).
	Auto   bool      `json:"auto"`
	Since  time.Time `json:"since,omitzero"`
	Reason string    `json:"reason"`
	// By is the user who switched by hand ("" when automatic).
	By string `json:"by,omitempty"`
}

// ---- token buckets ----

type bucket struct {
	tokens float64
	last   time.Time
}

// level refills b to now under l and returns its tokens.
func (b *bucket) level(l Limit, now time.Time) float64 {
	if b.last.IsZero() {
		b.tokens, b.last = float64(l.Burst), now
		return b.tokens
	}
	if d := now.Sub(b.last); d > 0 {
		b.tokens = min(float64(l.Burst), b.tokens+d.Minutes()*float64(l.PerMinute))
		b.last = now
	}
	return b.tokens
}

type bucketKind uint8

const (
	bkLogins bucketKind = iota
	bkServer
	bkAddress
	bkSubnet
	bkPings
	bkAddressPings
)

type bucketKey struct {
	kind   bucketKind
	addr   netip.Addr
	server string
	// known: the network and server limits count known players apart, so a
	// flood of unknown names cannot use up the logins of real players
	known bool
}

// maxTracked bounds the per-address state (buckets, names). Past it, idle
// entries are swept; if that is not enough, new addresses are not tracked
// one by one (the network and server limits still hold).
const maxTracked = 100000

// ---- the guard ----

// Guard holds the bot protection state of one proxy.
type Guard struct {
	// Known reports whether a player joined any server before (name in any
	// case, UUID as the client sent it, "" for clients before 1.19.1). nil:
	// everyone counts as known, so "under attack" mode only takes effect
	// with a source of known players.
	Known func(name, uuid string) bool
	// Seen records that a player stayed connected to a server (see knownAfter).
	Seen func(serverID string, who LoginStart)
	// OnChange is told when the mode switches; it must not block.
	OnChange func(ProtectionState)

	mu      sync.Mutex
	cfg     ProtectionConfig
	buckets map[bucketKey]*bucket
	names   map[netip.Addr]*nameSet
	// suspicious logins per second, a ring over MaxAutoSeconds
	sig     [MaxAutoSeconds]int
	sigAt   [MaxAutoSeconds]int64 // the unix second each slot holds
	state   ProtectionState
	over    time.Time // when the suspicious count was last at the threshold
	refused map[string]*minuteRing
	totals  map[string]uint64
	logins  minuteRing // logins let through, for the panel
	swept   time.Time
	pending []ProtectionState // switches to tell OnChange once g.mu is released

	wlSlots chan struct{}        // concurrent whitelist reads
	wlCache map[string]time.Time // server|name allowed until

	now func() time.Time
}

type nameSet struct {
	seen map[string]time.Time // lower-case name → last login
}

// minuteRing counts events per minute over the last hour.
type minuteRing struct {
	n  [60]int
	at [60]int64 // the unix minute each slot holds
}

func (r *minuteRing) add(now time.Time, k int) {
	m := now.Unix() / 60
	i := m % 60
	if r.at[i] != m {
		r.at[i], r.n[i] = m, 0
	}
	r.n[i] += k
}

func (r *minuteRing) sum(now time.Time) int {
	m := now.Unix() / 60
	t := 0
	for i := range r.n {
		if m-r.at[i] < 60 {
			t += r.n[i]
		}
	}
	return t
}

// NewGuard returns a guard with DefaultProtection.
func NewGuard() *Guard {
	g := &Guard{
		buckets: map[bucketKey]*bucket{},
		names:   map[netip.Addr]*nameSet{},
		refused: map[string]*minuteRing{},
		totals:  map[string]uint64{},
		wlSlots: make(chan struct{}, 4),
		wlCache: map[string]time.Time{},
		now:     time.Now,
	}
	g.cfg = DefaultProtection
	g.cfg.Servers = map[string]string{}
	return g
}

// Config returns the current settings.
func (g *Guard) Config() ProtectionConfig {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := g.cfg
	c.Servers = maps.Clone(c.Servers)
	return c
}

// SetConfig applies validated settings. Buckets keep their level; a lower
// burst takes effect on their next use.
func (g *Guard) SetConfig(c ProtectionConfig) error {
	if err := c.Validate(); err != nil {
		return err
	}
	c.Servers = maps.Clone(c.Servers)
	g.mu.Lock()
	g.cfg = c
	if !c.Auto && g.state.On && g.state.Auto {
		g.switchLocked(false, false, "Automatic switching was turned off.", "")
	}
	g.unlock()
	return nil
}

// State returns the current mode.
func (g *Guard) State() ProtectionState {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.state
}

// SetUnderAttack switches the mode by hand. A mode switched on by hand stays
// on until switched off by hand; switching off also forgets the suspicious
// logins counted so far, so automatic mode starts over.
func (g *Guard) SetUnderAttack(on bool, by, reason string) ProtectionState {
	g.mu.Lock()
	if !on {
		g.sig, g.sigAt = [MaxAutoSeconds]int{}, [MaxAutoSeconds]int64{}
	}
	if on != g.state.On || (on && g.state.Auto) {
		g.switchLocked(on, false, reason, by)
	}
	st := g.state
	g.unlock()
	return st
}

// switchLocked changes the state; OnChange hears of it in unlock.
func (g *Guard) switchLocked(on, auto bool, reason, by string) {
	g.state = ProtectionState{On: on, Auto: auto, Since: g.now().UTC(), Reason: reason, By: by}
	g.pending = append(g.pending, g.state)
}

// unlock releases g.mu and then tells OnChange about switches, in order.
func (g *Guard) unlock() {
	evs := g.pending
	g.pending = nil
	g.mu.Unlock()
	if g.OnChange != nil {
		for _, st := range evs {
			g.OnChange(st)
		}
	}
}

// RestoreState sets the mode without telling OnChange (the mode an admin
// switched on by hand, after a panel restart).
func (g *Guard) RestoreState(st ProtectionState) {
	g.mu.Lock()
	g.state = st
	g.mu.Unlock()
}

// subnetKey is the /24 of an IPv4 address or the /48 of an IPv6 address.
func subnetKey(a netip.Addr) netip.Addr {
	a = a.Unmap()
	bits := 24
	if a.Is6() {
		bits = 48
	}
	if pf, err := a.Prefix(bits); err == nil {
		return pf.Addr()
	}
	return a
}

// shared reports addresses that stand for many players: loopback (tunnels
// such as playit or frp, a reverse proxy on the host) and private networks
// (a LAN, a container bridge). Per-address limits do not apply to them.
func shared(a netip.Addr) bool {
	a = a.Unmap()
	return !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsUnspecified()
}

// take checks every bucket of keys against limits and, if all have a token,
// takes one from each. It returns the index of the first empty bucket, or -1.
func (g *Guard) take(now time.Time, keys []bucketKey, limits []Limit) int {
	bs := make([]*bucket, len(keys))
	for i, k := range keys {
		b := g.buckets[k]
		if b == nil {
			if len(g.buckets) >= maxTracked && k.addr.IsValid() {
				g.sweepLocked(now)
				if len(g.buckets) >= maxTracked {
					continue // not tracked one by one under a flood from everywhere
				}
			}
			b = &bucket{}
			g.buckets[k] = b
		}
		if b.level(limits[i], now) < 1 {
			return i
		}
		bs[i] = b
	}
	for _, b := range bs {
		if b != nil {
			b.tokens--
		}
	}
	return -1
}

// sweepLocked drops buckets that are full again and name sets with nothing
// recent, at most once a second.
func (g *Guard) sweepLocked(now time.Time) {
	if now.Sub(g.swept) < time.Second {
		return
	}
	g.swept = now
	for k, b := range g.buckets {
		if b.level(g.limitOf(k.kind), now) >= float64(g.limitOf(k.kind).Burst) {
			delete(g.buckets, k)
		}
	}
	for a, ns := range g.names {
		for n, at := range ns.seen {
			if now.Sub(at) > NamesWindow {
				delete(ns.seen, n)
			}
		}
		if len(ns.seen) == 0 {
			delete(g.names, a)
		}
	}
	for k, until := range g.wlCache {
		if now.After(until) {
			delete(g.wlCache, k)
		}
	}
}

func (g *Guard) limitOf(k bucketKind) Limit {
	switch k {
	case bkLogins:
		return g.cfg.Logins
	case bkServer:
		return g.cfg.ServerLogins
	case bkAddress:
		return g.cfg.AddressLogins
	case bkSubnet:
		return g.cfg.SubnetLogins
	case bkPings:
		return g.cfg.Pings
	default:
		return g.cfg.AddressPings
	}
}

// AllowPing reports whether a status ping from addr may be answered. A
// refused ping is dropped without an answer (cheapest for both sides).
func (g *Guard) AllowPing(addr netip.Addr) bool {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	var keys []bucketKey
	var limits []Limit
	if g.cfg.Pings.on() {
		keys, limits = append(keys, bucketKey{kind: bkPings}), append(limits, g.cfg.Pings)
	}
	if g.cfg.AddressPings.on() && !shared(addr) {
		keys, limits = append(keys, bucketKey{kind: bkAddressPings, addr: limitKey(addr)}), append(limits, g.cfg.AddressPings)
	}
	if g.take(now, keys, limits) >= 0 {
		g.refuseLocked(now, RefusedPings)
		return false
	}
	return true
}

// IsKnown reports whether the player joined before (always true without a
// Known source).
func (g *Guard) IsKnown(who LoginStart) bool {
	return g.Known == nil || (who.Name != "" && g.Known(who.Name, who.UUID))
}

// AllowLogin checks the login rate limits for a login to serverID ("" when
// no server matched) from addr. known (IsKnown) puts the login into the
// network and server buckets of known players, which have the same limits
// as the others but are not used up by them. It returns the refusal reason,
// or "". A refused login counts as suspicious.
func (g *Guard) AllowLogin(serverID string, addr netip.Addr, known bool) string {
	now := g.now()
	g.mu.Lock()
	defer g.unlock()
	var keys []bucketKey
	var limits []Limit
	var reasons []string
	add := func(k bucketKey, l Limit, reason string) {
		if l.on() {
			keys, limits, reasons = append(keys, k), append(limits, l), append(reasons, reason)
		}
	}
	add(bucketKey{kind: bkLogins, known: known}, g.cfg.Logins, RefusedRateNetwork)
	if serverID != "" {
		add(bucketKey{kind: bkServer, server: serverID, known: known}, g.cfg.ServerLogins, RefusedRateServer)
	}
	if !shared(addr) {
		add(bucketKey{kind: bkAddress, addr: limitKey(addr)}, g.cfg.AddressLogins, RefusedRateAddress)
		add(bucketKey{kind: bkSubnet, addr: subnetKey(addr)}, g.cfg.SubnetLogins, RefusedRateSubnet)
	}
	if i := g.take(now, keys, limits); i >= 0 {
		g.refuseLocked(now, reasons[i])
		g.signalLocked(now, 1)
		return reasons[i]
	}
	return ""
}

// RefusalMessage is what a player refused for reason sees.
func RefusalMessage(reason string) string {
	switch reason {
	case RefusedRateNetwork, RefusedRateServer:
		return MsgBusy
	case RefusedRateAddress, RefusedRateSubnet:
		return MsgAddressBusy
	case RefusedNames:
		return MsgTooManyNames
	default:
		return MsgKnownOnly
	}
}

// restrictedLocked reports whether serverID takes only known players now.
func (g *Guard) restrictedLocked(serverID string) bool {
	switch g.cfg.Servers[serverID] {
	case ServerAttackAlways:
		return true
	case ServerAttackNever:
		return false
	}
	return g.state.On
}

// Verdict is CheckPlayer's answer.
type Verdict struct {
	// Refused is the reason the login must be refused ("" = let in).
	Refused string
	// Known: the player joined before.
	Known bool
	// NeedWhitelist: the player is unknown and the server takes only known
	// players, but whitelisted players may come in; the caller checks the
	// whitelist (Whitelisted) and refuses with RefusedUnknown otherwise.
	NeedWhitelist bool
}

// CheckPlayer decides about a login by who (Login Start) to serverID from
// addr, after the rate limits passed; known is IsKnown(who).
func (g *Guard) CheckPlayer(serverID string, who LoginStart, addr netip.Addr, known bool) Verdict {
	now := g.now()
	g.mu.Lock()
	defer g.unlock()
	g.logins.add(now, 1)
	if known {
		return Verdict{Known: true}
	}
	g.signalLocked(now, 1)
	if n := g.cfg.NamesPerAddress; n > 0 && who.Name != "" && !shared(addr) {
		key := limitKey(addr)
		ns := g.names[key]
		if ns == nil {
			if len(g.names) >= maxTracked {
				g.sweepLocked(now)
			}
			if len(g.names) < maxTracked {
				ns = &nameSet{seen: map[string]time.Time{}}
				g.names[key] = ns
			}
		}
		if ns != nil {
			name := strings.ToLower(who.Name)
			if _, ok := ns.seen[name]; !ok {
				recent := 0
				for _, at := range ns.seen {
					if now.Sub(at) <= NamesWindow {
						recent++
					}
				}
				if recent >= n {
					g.refuseLocked(now, RefusedNames)
					return Verdict{Refused: RefusedNames}
				}
			}
			ns.seen[name] = now
		}
	}
	if !g.restrictedLocked(serverID) {
		return Verdict{}
	}
	if g.cfg.AllowWhitelisted {
		return Verdict{NeedWhitelist: true}
	}
	g.refuseLocked(now, RefusedUnknown)
	return Verdict{Refused: RefusedUnknown}
}

// Whitelisted asks t's whitelist whether an unknown player may come in while
// only known players may (CheckPlayer said NeedWhitelist). At most four reads
// run at once and a yes is remembered for ten minutes, so a flood of made-up
// names cannot turn into a flood of file reads on the node. A refusal is
// counted as RefusedUnknown.
func (g *Guard) Whitelisted(ctx context.Context, t Target, who LoginStart, bedrock bool) bool {
	ok := g.whitelisted(ctx, t, who, bedrock)
	if !ok {
		now := g.now()
		g.mu.Lock()
		g.refuseLocked(now, RefusedUnknown)
		g.mu.Unlock()
	}
	return ok
}

func (g *Guard) whitelisted(ctx context.Context, t Target, who LoginStart, bedrock bool) bool {
	if t.Access == nil || who.Name == "" {
		return false
	}
	key := t.ServerID + "|" + strings.ToLower(who.Name)
	now := g.now()
	g.mu.Lock()
	until, hit := g.wlCache[key]
	g.mu.Unlock()
	if hit && now.Before(until) {
		return true
	}
	select {
	case g.wlSlots <- struct{}{}:
	default:
		return false // busy: under a flood the whitelist is not read for everyone
	}
	defer func() { <-g.wlSlots }()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	ok, err := t.Access.Allowed(ctx, who.Name, [16]byte{}, bedrock)
	if err != nil || !ok {
		return false
	}
	g.mu.Lock()
	if len(g.wlCache) < maxTracked {
		g.wlCache[key] = now.Add(10 * time.Minute)
	}
	g.mu.Unlock()
	return true
}

// Suspicious counts a suspicious event that is not a login (a forwarded
// login of a known player that ended right away).
func (g *Guard) Suspicious() {
	now := g.now()
	g.mu.Lock()
	g.signalLocked(now, 1)
	g.unlock()
}

func (g *Guard) refuseLocked(now time.Time, reason string) {
	r := g.refused[reason]
	if r == nil {
		r = &minuteRing{}
		g.refused[reason] = r
	}
	r.add(now, 1)
	g.totals[reason]++
}

// signalLocked counts k suspicious logins and switches the mode on when the
// threshold is reached.
func (g *Guard) signalLocked(now time.Time, k int) {
	sec := now.Unix()
	i := sec % MaxAutoSeconds
	if g.sigAt[i] != sec {
		g.sigAt[i], g.sig[i] = sec, 0
	}
	g.sig[i] += k
	g.evaluateLocked(now)
}

// suspiciousLocked sums the suspicious logins of the last AutoSeconds.
func (g *Guard) suspiciousLocked(now time.Time) int {
	sec := now.Unix()
	w := int64(g.cfg.AutoSeconds)
	t := 0
	for i := range g.sig {
		if d := sec - g.sigAt[i]; d >= 0 && d < w {
			t += g.sig[i]
		}
	}
	return t
}

// evaluateLocked switches automatically (OnChange hears of it in unlock).
func (g *Guard) evaluateLocked(now time.Time) {
	n := g.suspiciousLocked(now)
	if n >= g.cfg.AutoThreshold {
		g.over = now
		if g.cfg.Auto && !g.state.On {
			g.switchLocked(true, true, fmt.Sprintf("%d logins by unknown players or over the rate limits within %d seconds.", n, g.cfg.AutoSeconds), "")
		}
		return
	}
	if g.state.On && g.state.Auto && now.Sub(g.over) >= time.Duration(g.cfg.QuietMinutes)*time.Minute {
		g.switchLocked(false, true, fmt.Sprintf("Quiet for %d minutes.", g.cfg.QuietMinutes), "")
	}
}

// Tick re-evaluates the automatic mode (switching off needs no login) and
// sweeps idle entries. The proxy calls it every few seconds.
func (g *Guard) Tick() {
	now := g.now()
	g.mu.Lock()
	g.evaluateLocked(now)
	g.sweepLocked(now)
	g.unlock()
}

// ProtectionStats is what the panel shows.
type ProtectionStats struct {
	State ProtectionState `json:"state"`
	// Refused per reason in the last hour.
	Refused map[string]int `json:"refused"`
	// Logins that passed the rate limits in the last hour.
	Logins int `json:"logins"`
	// Suspicious logins in the current automatic window, and the threshold.
	Suspicious int `json:"suspicious"`
	Threshold  int `json:"threshold"`
	Window     int `json:"window"`
}

// Stats returns the mode and the counters.
func (g *Guard) Stats() ProtectionStats {
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	out := ProtectionStats{State: g.state, Refused: map[string]int{}, Logins: g.logins.sum(now),
		Suspicious: g.suspiciousLocked(now), Threshold: g.cfg.AutoThreshold, Window: g.cfg.AutoSeconds}
	for _, r := range RefusedReasons {
		out.Refused[r] = 0
		if x := g.refused[r]; x != nil {
			out.Refused[r] = x.sum(now)
		}
	}
	return out
}

// RefusedTotals counts refusals per reason since the start (Prometheus).
func (g *Guard) RefusedTotals() map[string]uint64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[string]uint64{}
	for _, r := range RefusedReasons {
		out[r] = g.totals[r]
	}
	return out
}

// Restricted reports whether serverID takes only known players right now.
func (g *Guard) Restricted(serverID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.restrictedLocked(serverID)
}
