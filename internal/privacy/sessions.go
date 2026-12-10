package privacy

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/Craterium/Craterium/internal/store"
)

// Play sessions the built-in proxy saw (store.PlayerSession, the player
// profile): panel data like known players, so they are exported and erased
// with the player's other data on every server alike.

// sessionRows returns the sessions of the player on servers (nil: all).
func (s *Service) sessionRows(ctx context.Context, id Identity, servers []string) ([]store.PlayerSession, error) {
	rows, err := s.st.PlayerSessionsMatching(ctx, id.StoreNames(), id.UUIDs, servers, 0)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(p store.PlayerSession) bool { return !id.Owns(p.Name, p.UUID, p.Bedrock) }), nil
}

// exportSessions writes sessions.json with the sessions on the chosen servers.
func (s *Service) exportSessions(ctx context.Context, zw *stampedZip, servers []*store.Server, id Identity) error {
	names := map[string]string{}
	ids := make([]string, 0, len(servers))
	for _, v := range servers {
		names[v.ID] = v.Name
		ids = append(ids, v.ID)
	}
	rows, err := s.sessionRows(ctx, id, ids)
	if err != nil || len(rows) == 0 {
		return err
	}
	type row struct {
		Server string `json:"server"`
		store.PlayerSession
	}
	out := make([]row, 0, len(rows))
	for _, p := range rows {
		out = append(out, row{Server: names[p.ServerID], PlayerSession: p})
	}
	f, err := zw.Create("sessions.json")
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// EraseSessions deletes every play session of the identity, on all servers.
func (s *Service) EraseSessions(ctx context.Context, id Identity) (int64, error) {
	rows, err := s.sessionRows(ctx, id, nil)
	if err != nil {
		return 0, err
	}
	ids := make([]int64, len(rows))
	for i, p := range rows {
		ids[i] = p.ID
	}
	return s.st.DeletePlayerSessions(ctx, ids)
}
