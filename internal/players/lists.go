package players

import (
	"context"
	"encoding/json"

	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// FileUserCache is where Minecraft keeps the names and UUIDs it saw.
const FileUserCache = "usercache.json"

// Lists is what the player profile reads of one server: the lists of the
// players tab (without server.properties and IP bans) plus the name cache.
// Fewer file reads than Overview, since a profile reads every server.
type Lists struct {
	State serverrt.State `json:"state"`
	// Supported: false for proxies and servers not installed (no such files)
	Supported bool `json:"supported"`
	// Apply and ApplyNote as in Overview: how a change takes effect now.
	Apply     string   `json:"apply"`
	ApplyNote string   `json:"apply_note,omitempty"`
	Whitelist []Player `json:"whitelist"`
	Ops       []Op     `json:"ops"`
	Bans      []Ban    `json:"bans"`
	// Cache is usercache.json: everyone the server looked up or saw join.
	Cache    []Player `json:"cache"`
	Problems []string `json:"problems"`
}

// Lists reads the lists of v (see Lists). A file that cannot be read is a
// problem, not an error; a node without a runtime is an error.
func (s *Service) Lists(ctx context.Context, v *store.Server) (*Lists, error) {
	rt, err := s.runtime(v)
	if err != nil {
		return nil, err
	}
	st, _ := rt.Status(v.ID)
	l := &Lists{State: st, Whitelist: []Player{}, Ops: []Op{}, Bans: []Ban{}, Cache: []Player{}, Problems: []string{}}
	if v.Kind == "proxy" || v.InstallState != store.InstallInstalled {
		// no lists: a proxy has none, an uninstalled server no files yet
		return l, nil
	}
	if st == serverrt.StateUnknown {
		return nil, userErr(statusConflict, "the node is offline")
	}
	l.Supported = true
	l.Apply, l.ApplyNote = applyMode(rt, v.ID)
	expiry, err := s.st.BanExpiries(ctx, v.ID)
	if err != nil {
		return nil, err
	}
	failed := 0
	problem := func(file string, err error) {
		failed++
		l.Problems = append(l.Problems, file+": "+fileops.Classify(err).Message)
	}
	l.Whitelist, l.Ops, l.Bans = readLists(ctx, rt, v.ID, expiry, problem)
	if f, err := readFile(ctx, rt, v.ID, FileUserCache); err != nil {
		problem(FileUserCache, err)
	} else if f.content != "" {
		var list []Player
		if json.Unmarshal([]byte(f.content), &list) != nil {
			problem(FileUserCache, errBadJSON)
		} else {
			l.Cache = list
		}
	}
	if failed == 4 {
		// nothing could be read: the node or its connection is the problem
		if err := ctx.Err(); err != nil {
			return nil, userErr(statusBadGateway, "the node did not answer in time")
		}
		return nil, userErr(statusBadGateway, "%s", l.Problems[0])
	}
	return l, nil
}

var errBadJSON = &fileops.Error{Code: fileops.CodeUnprocessable, Message: "Not a JSON list."}

// ProxyOnline is the built-in proxy's list of who is on serverID right now
// (nil when the proxy is off). No file reads: it is in memory.
func (s *Service) ProxyOnline(serverID string) []gameproxy.OnlinePlayer {
	if s.online == nil {
		return nil
	}
	return s.online(serverID)
}

// HasProxy reports whether the built-in proxy's online lists are wired.
func (s *Service) HasProxy() bool { return s.online != nil }
