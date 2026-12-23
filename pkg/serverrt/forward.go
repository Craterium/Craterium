package serverrt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

// Plugin ports. A plugin or mod that opens its own port (a web map such as
// BlueMap or Dynmap, Simple Voice Chat, RCON, the query) listens inside the
// server's container, and Docker publishes only the ports it was told about
// when it created the container. So while a Docker server runs, the manager
// looks at the container's sockets every few seconds and forwards every port
// it listens on from the same number on the host, TCP or UDP, as if the
// server ran on the host itself. Ports listed as extra ports are published by
// Docker instead (which keeps the players' addresses); an admin can turn the
// forwarding off per server (Server.NoPluginPorts).

const (
	portScanFirst = 3 * time.Second
	portScanEvery = 5 * time.Second  // while the server starts its plugins
	portScanLater = 15 * time.Second // after portScanFast
	portScanFast  = 5 * time.Minute
	// a port missing from this many scans in a row is closed on the host (a
	// plugin was disabled or reloaded)
	portGoneScans = 2
	maxForwards   = 32
	udpIdle       = 2 * time.Minute
	maxUDPClients = 1024
)

// clientPort reports whether an unconnected UDP socket is on a port the
// kernel hands out to clients (Linux's default ip_local_port_range): a plugin
// talking to an API or a resolver, not a port players connect to.
func clientPort(l Listener) bool {
	return l.Protocol == "udp" && l.Port >= 32768 && l.Port <= 60999
}

// pluginListener reports whether a listener of s is a plugin's port: not
// the game port, not privileged, not a client's.
func pluginListener(s *Server, l Listener) bool {
	return l.Port >= 1024 && l.Port != s.Port && !clientPort(l)
}

// forwardable reports whether a listener of s is a plugin port to forward:
// one Docker does not publish already (published: "8100/tcp").
func forwardable(s *Server, l Listener, published map[string]bool) bool {
	return pluginListener(s, l) && !published[portKey(l.Port, l.Protocol)]
}

// pluginPorts reports whether the manager forwards s's plugin ports: a
// Docker server on a network the panel reaches from the host's ports.
func (m *Manager) pluginPorts(s *Server) bool {
	dc, h := m.dockerClient()
	return dc != nil && !h.Shared && s.DockerNetwork == "" && s.Kind != KindGeyser && !s.NoPluginPorts
}

// watchPorts forwards s's plugin ports until done is closed (the container
// ended).
func (m *Manager) watchPorts(s *Server, i *instance, container string, done <-chan struct{}) {
	w := &portWatch{m: m, s: s, i: i, container: container,
		open: map[string]io.Closer{}, gone: map[string]int{}, told: map[string]bool{}, published: map[string]bool{},
		learned: m.loadLearned(s.ID)}
	defer w.closeAll()
	start := time.Now()
	w.started = start
	t := time.NewTimer(portScanFirst)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		if !w.scan(done) {
			return
		}
		next := portScanEvery
		if time.Since(start) > portScanFast {
			next = portScanLater
		}
		t.Reset(next)
	}
}

type portWatch struct {
	m         *Manager
	s         *Server
	i         *instance
	container string
	target    string               // the container's IP address
	open      map[string]io.Closer // "8100/tcp" → its forwarder
	gone      map[string]int       // scans an open port was missing from
	told      map[string]bool      // console notes already given
	published map[string]bool      // ports Docker publishes for the container
	learned   []learnedPort        // see learn
	started   time.Time
	pruned    bool // see forget
	saved     time.Time
	failures  int
}

func portKey(port int, proto string) string { return fmt.Sprintf("%d/%s", port, proto) }

// scan looks at the container's sockets once; false stops the watch.
func (w *portWatch) scan(done <-chan struct{}) bool {
	dc, h := w.m.dockerClient()
	if dc == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { // a container that ends stops the scan at once
		select {
		case <-done:
			cancel()
		case <-ctx.Done():
		}
	}()

	if w.target == "" {
		info, err := dc.Inspect(ctx, w.container)
		if err != nil {
			return w.failed(err)
		}
		w.target = endpointIP(info.NetworkSettings.Networks, h.Network)
		for k, binds := range info.NetworkSettings.Ports {
			if len(binds) > 0 {
				w.published[k] = true // extra ports, and plugin ports learned in an earlier run
			}
		}
		if w.target == "" {
			return w.failed(errors.New("the container has no address on its network"))
		}
	}
	ls, err := containerSockets(ctx, dc, w.container)
	if err != nil {
		select {
		case <-done:
			return false // the container ended while it was read
		default:
		}
		return w.failed(err)
	}
	w.failures = 0
	defer w.saveLearned()
	defer w.forget()

	want := map[string]Listener{}
	for _, l := range ls {
		if !pluginListener(w.s, l) {
			continue
		}
		k := portKey(l.Port, l.Protocol)
		if what := w.m.reservedFor(l.Port, l.Protocol); what != "" && !w.published[k] {
			if !w.told["reserved "+k] {
				w.told["reserved "+k] = true
				w.i.note("\x1b[33mPort %d/%s\x1b[0m, which a plugin opened, is not reachable from outside: the panel keeps it for %s. Pick another port in the plugin's config, or remove the plugin.", l.Port, strings.ToUpper(l.Protocol), what)
			}
			continue
		}
		if !l.Loopback {
			w.learn(l)
		}
		if w.published[k] {
			continue
		}
		if l.Loopback {
			if !w.told["loop "+k] {
				w.told["loop "+k] = true
				w.i.note("Port %d/%s, which a plugin opened, listens on 127.0.0.1 inside the container only, so nobody else reaches it. Set the plugin's bind address to 0.0.0.0 (or leave it empty).", l.Port, strings.ToUpper(l.Protocol))
			}
			continue
		}
		want[k] = l
	}

	for k, c := range w.open {
		if _, ok := want[k]; ok {
			w.gone[k] = 0
			continue
		}
		if w.gone[k]++; w.gone[k] >= portGoneScans {
			c.Close()
			w.m.forwards.Delete(k)
			delete(w.open, k)
			delete(w.gone, k)
			w.m.log.Info("plugin port closed", "server", w.s.Name, "port", k)
		}
	}
	for k, l := range want {
		if _, ok := w.open[k]; ok {
			continue
		}
		if len(w.open) >= maxForwards {
			if !w.told["max"] {
				w.told["max"] = true
				w.i.note("The server opened more than %d ports; only the first %d are reachable from outside.", maxForwards, maxForwards)
			}
			break
		}
		target := net.JoinHostPort(w.target, fmt.Sprint(l.Port))
		var (
			c   io.Closer
			err error
		)
		if l.Protocol == "tcp" {
			c, err = forwardTCP(l.Port, target)
		} else {
			c, err = forwardUDP(l.Port, target)
		}
		proto := strings.ToUpper(l.Protocol)
		if err != nil {
			// tried again at every scan: the other program may let go of it
			if !w.told["busy "+k] {
				w.told["busy "+k] = true
				w.i.note("\x1b[33mPort %d/%s\x1b[0m, which a plugin opened, cannot be reached from outside: the port is already in use on the host (another server or program). Pick another port in the plugin's config.", l.Port, proto)
				w.m.log.Warn("plugin port in use on the host", "server", w.s.Name, "port", k, "err", err)
			}
			continue
		}
		w.open[k] = c
		w.m.forwards.Store(k, w.s.ID)
		w.m.log.Info("plugin port open", "server", w.s.Name, "port", k, "target", target)
		if !w.told["open "+k] {
			w.told["open "+k] = true
			w.i.note("Port %d/%s, which a plugin opened, is reachable on the host's port %d.", l.Port, proto, l.Port)
		}
	}
	return true
}

// failed counts a scan that could not read the sockets; after a few in a row
// the watch gives up and says so.
func (w *portWatch) failed(err error) bool {
	w.failures++
	if w.failures < 3 {
		return true
	}
	w.i.note("Ports that plugins open are not forwarded: %v. List them under Settings → Extra ports instead.", err)
	w.m.log.Warn("cannot watch plugin ports", "server", w.s.Name, "err", err)
	return false
}

func (w *portWatch) closeAll() {
	for k, c := range w.open {
		c.Close()
		w.m.forwards.Delete(k)
		delete(w.open, k)
	}
}

// endpointIP is a container's address on network ("" = Docker's default
// bridge), or on any network when it has none there.
func endpointIP(nets map[string]dockerapi.Endpoint, network string) string {
	if network == "" {
		network = "bridge"
	}
	if e, ok := nets[network]; ok && e.IPAddress != "" {
		return e.IPAddress
	}
	for _, e := range nets {
		if e.IPAddress != "" {
			return e.IPAddress
		}
	}
	return ""
}

// ---- TCP ----

type tcpForward struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	conns  map[net.Conn]struct{}
	closed bool
}

// forwardTCP accepts connections on the host's port and relays each to target.
func forwardTCP(port int, target string) (io.Closer, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, err
	}
	f := &tcpForward{ln: ln, target: target, conns: map[net.Conn]struct{}{}}
	go f.serve()
	return f, nil
}

func (f *tcpForward) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond) // out of file descriptors and the like
			continue
		}
		go f.relay(c)
	}
}

func (f *tcpForward) track(cs ...net.Conn) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return false
	}
	for _, c := range cs {
		f.conns[c] = struct{}{}
	}
	return true
}

func (f *tcpForward) untrack(cs ...net.Conn) {
	f.mu.Lock()
	for _, c := range cs {
		delete(f.conns, c)
	}
	f.mu.Unlock()
}

func (f *tcpForward) relay(c net.Conn) {
	defer c.Close()
	d, err := net.DialTimeout("tcp", f.target, 5*time.Second)
	if err != nil {
		return
	}
	defer d.Close()
	if !f.track(c, d) {
		return
	}
	defer f.untrack(c, d)
	half := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if tc, ok := dst.(*net.TCPConn); ok {
			_ = tc.CloseWrite() // pass the end on; the other way may still talk
		}
		half <- struct{}{}
	}
	go pipe(d, c)
	go pipe(c, d)
	<-half
	<-half
}

func (f *tcpForward) Close() error {
	f.mu.Lock()
	f.closed = true
	for c := range f.conns {
		c.Close()
	}
	f.mu.Unlock()
	return f.ln.Close()
}

// ---- UDP ----

// udpForward relays datagrams: each client gets its own socket towards the
// server, so the server's answers find their way back.
type udpForward struct {
	pc      net.PacketConn
	target  string
	mu      sync.Mutex
	clients map[string]*udpClient
	closed  bool
}

type udpClient struct {
	addr net.Addr
	up   net.Conn
	seen atomic.Int64 // unix nanoseconds of the last datagram either way
}

func forwardUDP(port int, target string) (io.Closer, error) {
	pc, err := net.ListenPacket("udp", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, err
	}
	f := &udpForward{pc: pc, target: target, clients: map[string]*udpClient{}}
	go f.serve()
	return f, nil
}

func (f *udpForward) serve() {
	buf := make([]byte, 64<<10)
	for {
		n, addr, err := f.pc.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		c := f.client(addr)
		if c == nil {
			continue
		}
		c.seen.Store(time.Now().UnixNano())
		_, _ = c.up.Write(buf[:n])
	}
}

// client returns addr's relay, made on its first datagram; nil when there
// are too many or the forwarder is closed.
func (f *udpForward) client(addr net.Addr) *udpClient {
	k := addr.String()
	f.mu.Lock()
	defer f.mu.Unlock()
	if c := f.clients[k]; c != nil {
		return c
	}
	if f.closed || len(f.clients) >= maxUDPClients {
		return nil
	}
	up, err := net.Dial("udp", f.target)
	if err != nil {
		return nil
	}
	c := &udpClient{addr: addr, up: up}
	f.clients[k] = c
	go f.answers(k, c)
	return c
}

// answers sends what the server says back to the client, until neither has
// sent anything for udpIdle.
func (f *udpForward) answers(k string, c *udpClient) {
	defer func() {
		f.mu.Lock()
		if f.clients[k] == c {
			delete(f.clients, k)
		}
		f.mu.Unlock()
		c.up.Close()
	}()
	buf := make([]byte, 64<<10)
	for {
		_ = c.up.SetReadDeadline(time.Now().Add(udpIdle))
		n, err := c.up.Read(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() && time.Since(time.Unix(0, c.seen.Load())) < udpIdle {
				continue // the client still talks; the server just has nothing to say
			}
			return // idle, closed, or nothing listens there any more
		}
		c.seen.Store(time.Now().UnixNano())
		if _, err := f.pc.WriteTo(buf[:n], c.addr); errors.Is(err, net.ErrClosed) {
			return
		}
	}
}

func (f *udpForward) Close() error {
	f.mu.Lock()
	f.closed = true
	for _, c := range f.clients {
		c.up.Close()
	}
	f.mu.Unlock()
	return f.pc.Close()
}

// ---- learned ports ----

// Ports a plugin opened are remembered (on the node, next to the console
// log) and published by Docker at the server's next start: Docker keeps the
// players' addresses, which the forwarder above cannot (a plugin sees the
// host's address on the container network instead).

const learnedFor = 14 * 24 * time.Hour // a port not seen for longer is forgotten

type learnedPort struct {
	Port     int       `json:"port"`
	Protocol string    `json:"protocol"`
	Seen     time.Time `json:"seen"`
}

func (m *Manager) learnedPath(id string) string {
	return filepath.Join(m.meta(id), "plugin-ports.json")
}

func (m *Manager) loadLearned(id string) []learnedPort {
	b, err := os.ReadFile(m.learnedPath(id))
	if err != nil {
		return nil
	}
	var all, out []learnedPort
	_ = json.Unmarshal(b, &all)
	for _, p := range all {
		if time.Since(p.Seen) < learnedFor && p.Port >= 1024 && p.Port <= 65535 && (p.Protocol == "tcp" || p.Protocol == "udp") {
			out = append(out, p)
		}
	}
	return out
}

// learn notes that the server listens on l now.
func (w *portWatch) learn(l Listener) {
	for k := range w.learned {
		if w.learned[k].Port == l.Port && w.learned[k].Protocol == l.Protocol {
			w.learned[k].Seen = time.Now()
			return
		}
	}
	if len(w.learned) >= maxForwards {
		return
	}
	w.learned = append(w.learned, learnedPort{Port: l.Port, Protocol: l.Protocol, Seen: time.Now()})
	w.saved = time.Time{} // a new one: save now
}

// forget drops remembered ports nothing opened in this run, once the plugins
// had time to start: their plugin was removed or uses another port now.
// Otherwise Docker would keep publishing them, and hold them on the host, at
// every start for learnedFor.
func (w *portWatch) forget() {
	if w.pruned || time.Since(w.started) < portScanFast {
		return
	}
	w.pruned = true
	n := len(w.learned)
	w.learned = slices.DeleteFunc(w.learned, func(p learnedPort) bool { return p.Seen.Before(w.started) })
	if len(w.learned) == n {
		return
	}
	if len(w.learned) == 0 {
		_ = os.Remove(w.m.learnedPath(w.s.ID))
		return
	}
	w.saved = time.Time{}
}

// saveLearned writes the learned ports, at most every ten minutes unless one
// is new.
func (w *portWatch) saveLearned() {
	if len(w.learned) == 0 || time.Since(w.saved) < 10*time.Minute {
		return
	}
	w.saved = time.Now()
	b, _ := json.Marshal(w.learned)
	_ = os.WriteFile(w.m.learnedPath(w.s.ID), b, 0o640)
}

// learnedToPublish are the ports s's plugins opened in earlier runs that are
// free on the host now, for Docker to publish at this start.
func (m *Manager) learnedToPublish(s *Server) []Port {
	var out []Port
	for _, p := range m.loadLearned(s.ID) {
		if p.Port == s.Port || slices.ContainsFunc(s.ExtraPorts, func(x Port) bool { return x.Port == p.Port && x.Protocol == p.Protocol }) {
			continue
		}
		if !hostPortFree(p.Port, p.Protocol) {
			continue // another server or program has it; the forwarder will say so
		}
		if m.reservedFor(p.Port, p.Protocol) != "" {
			continue // the panel's Geyser is about to open it
		}
		out = append(out, Port{Port: p.Port, Protocol: p.Protocol, Name: "plugin"})
	}
	return out
}

func hostPortFree(port int, proto string) bool {
	addr := fmt.Sprintf(":%d", port)
	var c io.Closer
	var err error
	if proto == "tcp" {
		c, err = net.Listen("tcp", addr)
	} else {
		c, err = net.ListenPacket("udp", addr)
	}
	if err != nil {
		return false
	}
	c.Close()
	return true
}
