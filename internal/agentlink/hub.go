// Package agentlink accepts WebSocket connections from node agents and keeps track
// of which nodes are online. See pkg/protocol for the wire format.
package agentlink

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

const (
	helloTimeout = 10 * time.Second
	pingEvery    = 25 * time.Second
	maxFrame     = 4 << 20
)

type Hub struct {
	store   *store.Store
	log     *slog.Logger
	version string

	mu      sync.RWMutex
	conns   map[string]*conn
	local   map[string]time.Time // in-process nodes (the panel host)
	remotes map[string]*Remote
	streams map[string]pendingStream // by one-time token

	apiURL      func(context.Context) string
	behindProxy bool

	usage usageCache // see ServerUsage

	// notifications (see SetListeners); fixed before agents connect
	onNode  func(nodeID string, online bool)
	onState func(nodeID, serverID string, state serverrt.State)
	onLine  func(serverID, line string) // SetLineListener
}

// SetListeners gets agent connects and disconnects, and every state change
// of a remote server as mirrored from its agent. Both must not block. Set
// them before the HTTP server starts.
func (h *Hub) SetListeners(node func(nodeID string, online bool), state func(nodeID, serverID string, st serverrt.State)) {
	h.mu.Lock()
	h.onNode, h.onState = node, state
	h.mu.Unlock()
}

// SetLineListener gets every new console line of remote servers (not the
// history an agent sends on reconnect). It must not block. Set it before the
// HTTP server starts.
func (h *Hub) SetLineListener(f func(serverID, line string)) {
	h.mu.Lock()
	h.onLine = f
	h.mu.Unlock()
}

type pendingStream struct {
	nodeID string
	ch     chan net.Conn
}

// SetAPIURL tells the hub which Craterium API agents download software from.
func (h *Hub) SetAPIURL(f func(context.Context) string) { h.apiURL = f }

// SetBehindProxy: game traffic reaches remote servers through the panel's
// proxy, which sends a PROXY v2 header.
func (h *Hub) SetBehindProxy(on bool) {
	h.mu.Lock()
	h.behindProxy = on
	h.mu.Unlock()
}

// Remote returns the runtime of a remote node (also while its agent is away).
func (h *Hub) Remote(nodeID string) *Remote {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.local[nodeID]; ok {
		return nil
	}
	r, ok := h.remotes[nodeID]
	if !ok {
		r = &Remote{hub: h, nodeID: nodeID, log: h.log.With("node_id", nodeID), insts: map[string]*mirror{}, held: map[string]string{}}
		h.remotes[nodeID] = r
	}
	return r
}

type conn struct {
	ws        *websocket.Conn
	nodeID    string
	docker    bool
	features  []string // AgentHello.Features
	since     time.Time
	cancel    context.CancelFunc
	writeLock sync.Mutex
}

func New(st *store.Store, log *slog.Logger, version string) *Hub {
	return &Hub{store: st, log: log, version: version, conns: map[string]*conn{}, local: map[string]time.Time{},
		remotes: map[string]*Remote{}, streams: map[string]pendingStream{}}
}

// Online reports whether a node currently has an agent connected, and since when.
func (h *Hub) Online(nodeID string) (bool, time.Time) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if since, ok := h.local[nodeID]; ok {
		return true, since
	}
	c, ok := h.conns[nodeID]
	if !ok {
		return false, time.Time{}
	}
	return true, c.since
}

// SetLocal marks an in-process node as online for the lifetime of the panel.
func (h *Hub) SetLocal(nodeID string) {
	h.mu.Lock()
	h.local[nodeID] = time.Now()
	h.mu.Unlock()
}

// Disconnect drops the agent of a node, e.g. after its token was rotated or the node deleted.
func (h *Hub) Disconnect(nodeID, reason string) {
	h.mu.RLock()
	c, ok := h.conns[nodeID]
	h.mu.RUnlock()
	if ok {
		c.ws.Close(websocket.StatusPolicyViolation, reason)
		c.cancel()
	}
}

// ServeHTTP authenticates the agent by its bearer token and runs the connection.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		http.Error(w, "missing agent token", http.StatusUnauthorized)
		return
	}
	node, err := h.store.NodeByTokenHash(r.Context(), auth.HashToken(token))
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "unknown agent token", http.StatusUnauthorized)
		return
	}
	if err != nil {
		h.log.Error("agent auth", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols: []string{protocol.SubProtocol},
		// agents are not browsers; they send no Origin header
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}
	if ws.Subprotocol() != protocol.SubProtocol {
		ws.Close(websocket.StatusPolicyViolation, "unsupported protocol, update the agent or panel")
		return
	}
	ws.SetReadLimit(maxFrame)

	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	defer cancel()
	c := &conn{ws: ws, nodeID: node.ID, since: time.Now(), cancel: cancel}
	log := h.log.With("node", node.Name, "node_id", node.ID)

	if err := h.handshake(ctx, c, node); err != nil {
		log.Warn("agent handshake failed", "err", err)
		ws.Close(websocket.StatusPolicyViolation, truncate(err.Error(), 120))
		return
	}

	h.mu.Lock()
	if old, ok := h.conns[node.ID]; ok {
		old.ws.Close(websocket.StatusGoingAway, "replaced by a newer connection")
		old.cancel()
	}
	h.conns[node.ID] = c
	onNode := h.onNode
	h.mu.Unlock()
	log.Info("agent connected")
	if onNode != nil {
		onNode(node.ID, true)
	}

	defer func() {
		h.mu.Lock()
		gone := h.conns[node.ID] == c
		if gone {
			delete(h.conns, node.ID)
		}
		h.mu.Unlock()
		_ = h.store.TouchNode(context.Background(), node.ID)
		log.Info("agent disconnected")
		if gone && onNode != nil {
			onNode(node.ID, false)
		}
	}()

	go h.keepalive(ctx, c)

	peer := protocol.NewPeer(ws)
	remote := h.Remote(node.ID)
	peer.OnNotify(remote.notified)
	peer.Handle(protocol.TypeError, func(_ context.Context, data json.RawMessage) (any, error) { return nil, nil })
	done := make(chan error, 1)
	go func() { done <- peer.Run(ctx) }()
	defer remote.detach(peer)

	servers, err := h.store.ServersOnNode(ctx, node.ID)
	if err != nil {
		log.Error("agent: list servers", "err", err)
		return
	}
	h.mu.RLock()
	behind := h.behindProxy
	h.mu.RUnlock()
	if err := remote.attach(ctx, peer, c.docker, c.features, nodeapi.Restore{Servers: store.Specs(servers), BehindProxy: behind}); err != nil {
		log.Warn("agent: restore failed", "err", err)
		ws.Close(websocket.StatusInternalError, truncate(err.Error(), 120))
		return
	}
	if err := <-done; websocket.CloseStatus(err) == -1 && ctx.Err() == nil {
		log.Debug("agent read", "err", err)
	}
}

// expectStream registers a one-time stream token for a node's agent.
func (h *Hub) expectStream(token, nodeID string) <-chan net.Conn {
	ch := make(chan net.Conn, 1)
	h.mu.Lock()
	h.streams[token] = pendingStream{nodeID: nodeID, ch: ch}
	h.mu.Unlock()
	return ch
}

func (h *Hub) forgetStream(token string) {
	h.mu.Lock()
	delete(h.streams, token)
	h.mu.Unlock()
}

// ServeStream accepts a stream an agent opens for a stream.open call: the
// node token authenticates the agent, the one-time token picks the waiting
// caller, who gets the WebSocket as a net.Conn.
func (h *Hub) ServeStream(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		http.Error(w, "missing agent token", http.StatusUnauthorized)
		return
	}
	node, err := h.store.NodeByTokenHash(r.Context(), auth.HashToken(token))
	if err != nil {
		http.Error(w, "unknown agent token", http.StatusUnauthorized)
		return
	}
	st := r.URL.Query().Get("token")
	h.mu.Lock()
	p, ok := h.streams[st]
	if ok && p.nodeID == node.ID {
		delete(h.streams, st)
	}
	h.mu.Unlock()
	if !ok || p.nodeID != node.ID {
		http.Error(w, "unknown stream", http.StatusNotFound)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{protocol.SubProtocol}, InsecureSkipVerify: true})
	if err != nil {
		return
	}
	ws.SetReadLimit(maxFrame)
	// the stream lives on after this handler returns
	nc := websocket.NetConn(context.Background(), ws, websocket.MessageBinary)
	select {
	case p.ch <- nc:
	default:
		nc.Close()
	}
}

// storeMetrics keeps a load sample of a remote node.
func (h *Hub) storeMetrics(nodeID string, m nodeapi.Metrics) {
	h.usage.put(nodeID, m.Servers)
	if r := h.Remote(nodeID); r != nil && m.DiskTotal > 0 {
		r.setDisk(int64(m.DiskTotal)-int64(m.DiskUsed), time.Unix(m.At, 0))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.store.AddNodeMetric(ctx, nodeID, store.NodeMetric{At: m.At, CPU: m.CPU, MemUsed: m.MemUsed, MemTotal: m.MemTotal, DiskUsed: m.DiskUsed, DiskTotal: m.DiskTotal}); err != nil {
		h.log.Warn("store node metrics", "node_id", nodeID, "err", err)
	}
}

func (h *Hub) handshake(ctx context.Context, c *conn, node *store.Node) error {
	hctx, cancel := context.WithTimeout(ctx, helloTimeout)
	defer cancel()
	var env protocol.Envelope
	if err := wsjson.Read(hctx, c.ws, &env); err != nil {
		return err
	}
	if env.Type != protocol.TypeHello {
		return errors.New("expected hello")
	}
	var hello protocol.AgentHello
	if err := env.Decode(&hello); err != nil {
		return err
	}
	if hello.Protocol != protocol.Version {
		_ = c.send(hctx, protocol.TypeError, "", protocol.Error{Code: "protocol_mismatch", Message: "panel speaks protocol " + strconv.Itoa(protocol.Version), Fatal: true})
		return errors.New("protocol mismatch")
	}
	c.docker = hello.Docker.Available
	c.features = hello.Features
	info, _ := json.Marshal(hello)
	if err := h.store.NodeSeen(ctx, node.ID, hello.AgentVersion, info); err != nil {
		return err
	}
	return c.send(hctx, protocol.TypeWelcome, env.ID, protocol.Welcome{
		Protocol: protocol.Version, NodeID: node.ID, NodeName: node.Name, PanelVersion: h.version,
	})
}

func (h *Hub) keepalive(ctx context.Context, c *conn) {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := c.ws.Ping(pctx)
			cancel()
			if err != nil {
				c.ws.Close(websocket.StatusGoingAway, "ping timeout")
				c.cancel()
				return
			}
			_ = h.store.TouchNode(ctx, c.nodeID)
		}
	}
}

func (c *conn) send(ctx context.Context, typ, id string, data any) error {
	env, err := protocol.New(typ, id, data)
	if err != nil {
		return err
	}
	c.writeLock.Lock()
	defer c.writeLock.Unlock()
	return wsjson.Write(ctx, c.ws, env)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Update asks a remote node's agent to check for or install an update.
func (h *Hub) Update(ctx context.Context, nodeID string, in nodeapi.AgentUpdate) (nodeapi.AgentUpdateResult, error) {
	r := h.Remote(nodeID)
	if r == nil {
		return nodeapi.AgentUpdateResult{}, errors.New("not a remote node")
	}
	return r.Update(ctx, in)
}
