// Package agentlink accepts WebSocket connections from node agents and keeps track
// of which nodes are online. See pkg/protocol for the wire format.
package agentlink

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/protocol"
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

	mu    sync.RWMutex
	conns map[string]*conn
	local map[string]time.Time // in-process nodes (the panel host)
}

type conn struct {
	ws        *websocket.Conn
	nodeID    string
	since     time.Time
	cancel    context.CancelFunc
	writeLock sync.Mutex
}

func New(st *store.Store, log *slog.Logger, version string) *Hub {
	return &Hub{store: st, log: log, version: version, conns: map[string]*conn{}, local: map[string]time.Time{}}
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
	h.mu.Unlock()
	log.Info("agent connected")

	defer func() {
		h.mu.Lock()
		if h.conns[node.ID] == c {
			delete(h.conns, node.ID)
		}
		h.mu.Unlock()
		_ = h.store.TouchNode(context.Background(), node.ID)
		log.Info("agent disconnected")
	}()

	go h.keepalive(ctx, c)
	h.readLoop(ctx, c, log)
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
	info, _ := json.Marshal(hello)
	if err := h.store.NodeSeen(ctx, node.ID, hello.AgentVersion, info); err != nil {
		return err
	}
	return c.send(hctx, protocol.TypeWelcome, env.ID, protocol.Welcome{
		Protocol: protocol.Version, NodeID: node.ID, NodeName: node.Name, PanelVersion: h.version,
	})
}

func (h *Hub) readLoop(ctx context.Context, c *conn, log *slog.Logger) {
	for {
		var env protocol.Envelope
		if err := wsjson.Read(ctx, c.ws, &env); err != nil {
			if websocket.CloseStatus(err) == -1 && ctx.Err() == nil {
				log.Debug("agent read", "err", err)
			}
			return
		}
		switch env.Type {
		case protocol.TypeError:
			var e protocol.Error
			_ = env.Decode(&e)
			log.Warn("agent reported error", "code", e.Code, "message", e.Message)
		default:
			log.Debug("unhandled agent message", "type", env.Type)
		}
	}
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
