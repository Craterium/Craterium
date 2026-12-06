package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/protocol"
)

const nodeTokenPrefix = "crtn_"

type nodeView struct {
	*store.Node
	Online         bool       `json:"online"`
	ConnectedSince *time.Time `json:"connected_since"`
}

func (s *Server) viewNode(n *store.Node) nodeView {
	v := nodeView{Node: n}
	if on, since := s.hub.Online(n.ID); on {
		v.Online = true
		v.ConnectedSince = &since
	}
	return v
}

// connectInfo is shown once, together with the token, so the admin can install the agent.
type connectInfo struct {
	PanelURL string `json:"panel_url"`
	Token    string `json:"token"`
	Docker   string `json:"docker"`
	Binary   string `json:"binary"`
}

func (s *Server) connectInfo(r *http.Request, token string) connectInfo {
	pub := s.publicURL(r)
	return connectInfo{
		PanelURL: pub,
		Token:    token,
		// host networking: game servers publish their ports on the host's
		// loopback, which the agent must reach. The data folder has the same
		// path inside and outside, since server containers mount host paths.
		Docker: "docker run -d --name craterium-agent --restart unless-stopped --network host \\\n" +
			"  -v /var/run/docker.sock:/var/run/docker.sock \\\n" +
			"  -v /var/lib/craterium-agent:/var/lib/craterium-agent \\\n" +
			"  -e CRATERIUM_AGENT_PANEL_URL=" + pub + " \\\n" +
			"  -e CRATERIUM_AGENT_TOKEN=" + token + " \\\n" +
			"  ghcr.io/craterium/agent:latest",
		// installs the binary, a craterium-agent user, the config (0640 root:craterium-agent) and a systemd unit
		Binary: "curl -fsSL https://github.com/Craterium/Agent/releases/latest/download/install.sh -o install.sh\n" +
			"less install.sh   # read it first\n" +
			"sudo sh install.sh --panel " + pub + " --token " + token,
	}
}

func validNodeName(name string) bool {
	return name != "" && utf8.RuneCountInString(name) <= 48
}

func (s *Server) listNodes(w http.ResponseWriter, r *http.Request) {
	nodes, err := s.store.Nodes(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]nodeView, 0, len(nodes))
	for _, n := range nodes {
		if !s.nodeVisible(r, n.ID) {
			continue
		}
		out = append(out, s.viewNode(n))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getNode(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.Node(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, store.ErrNotFound) || err == nil && !s.nodeVisible(r, n.ID) {
		problem(w, http.StatusNotFound, "Node not found.")
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.viewNode(n))
}

func (s *Server) createNode(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !validNodeName(in.Name) {
		problem(w, http.StatusUnprocessableEntity, "Node names are 1 to 48 characters.")
		return
	}
	token, hash := auth.NewToken(nodeTokenPrefix)
	n, err := s.store.CreateNode(r.Context(), in.Name, hash)
	if errors.Is(err, store.ErrConflict) {
		problem(w, http.StatusConflict, "A node with this name already exists.")
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "node.created", n.ID, n.Name)
	writeJSON(w, http.StatusCreated, map[string]any{
		"node":    s.viewNode(n),
		"connect": s.connectInfo(r, token),
		"path":    protocol.ConnectPath,
	})
}

func (s *Server) renameNode(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !validNodeName(in.Name) {
		problem(w, http.StatusUnprocessableEntity, "Node names are 1 to 48 characters.")
		return
	}
	id := chi.URLParam(r, "id")
	switch err := s.store.RenameNode(r.Context(), id, in.Name); {
	case errors.Is(err, store.ErrNotFound):
		problem(w, http.StatusNotFound, "Node not found.")
		return
	case errors.Is(err, store.ErrConflict):
		problem(w, http.StatusConflict, "A node with this name already exists.")
		return
	case err != nil:
		s.internal(w, r, err)
		return
	}
	s.getNode(w, r)
}

// rotateNodeToken invalidates the old token and disconnects the running agent.
func (s *Server) rotateNodeToken(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if s.isLocalNode(w, r, id, "The local node runs inside the panel and has no agent token.") {
		return
	}
	token, hash := auth.NewToken(nodeTokenPrefix)
	if err := s.store.RotateNodeToken(r.Context(), id, hash); errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusNotFound, "Node not found.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	s.hub.Disconnect(id, "token rotated")
	s.store.Audit(r.Context(), userFrom(r).ID, "node.token_rotated", id, "")
	writeJSON(w, http.StatusOK, map[string]any{"connect": s.connectInfo(r, token)})
}

func (s *Server) deleteNode(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if s.isLocalNode(w, r, id, "The local node is the panel host. Turn it off with local_node.enabled = false.") {
		return
	}
	switch err := s.store.DeleteNode(r.Context(), id); {
	case errors.Is(err, store.ErrNotFound):
		problem(w, http.StatusNotFound, "Node not found.")
		return
	case errors.Is(err, store.ErrConflict):
		problem(w, http.StatusConflict, "Move or delete the servers on this node first.")
		return
	case err != nil:
		s.internal(w, r, err)
		return
	}
	s.hub.Disconnect(id, "node deleted")
	s.store.Audit(r.Context(), userFrom(r).ID, "node.deleted", id, "")
	w.WriteHeader(http.StatusNoContent)
}

// isLocalNode writes a 409 and returns true if id is the in-process node.
func (s *Server) isLocalNode(w http.ResponseWriter, r *http.Request, id, msg string) bool {
	n, err := s.store.Node(r.Context(), id)
	if err == nil && n.Local {
		problem(w, http.StatusConflict, msg)
		return true
	}
	return false
}

var metricRanges = map[string]struct {
	d    time.Duration
	step int64
}{
	"15m": {15 * time.Minute, 10},
	"1h":  {time.Hour, 30},
	"6h":  {6 * time.Hour, 120},
	"24h": {24 * time.Hour, 600},
}

func (s *Server) nodeMetrics(w http.ResponseWriter, r *http.Request) {
	if !s.nodeVisible(r, chi.URLParam(r, "id")) {
		problem(w, http.StatusNotFound, "Node not found.")
		return
	}
	rg, ok := metricRanges[r.URL.Query().Get("range")]
	if !ok {
		rg = metricRanges["1h"]
	}
	list, err := s.store.NodeMetrics(r.Context(), chi.URLParam(r, "id"), time.Now().Add(-rg.d), rg.step)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"step": rg.step, "points": list})
}

// nodeVisible reports whether the signed-in user may see node id: everyone
// who sees every server; a restricted user (or server-limited token) only the
// nodes their servers run on.
func (s *Server) nodeVisible(r *http.Request, id string) bool {
	if !s.limited(r) {
		return true
	}
	list, err := s.store.ServersOnNode(r.Context(), id)
	if err != nil {
		s.log.Warn("list servers of node", "node", id, "err", err)
		return false
	}
	return len(s.visibleServers(r, list)) > 0
}
