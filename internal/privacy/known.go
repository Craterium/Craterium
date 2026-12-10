package privacy

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/Craterium/Craterium/internal/store"
)

// Players the built-in proxy saw join (store.KnownPlayer): the panel's own
// record, so it is exported and erased with the player's other data, on
// every server alike and whether a server runs or not.

// StoreNames are the names to look the player up by in the proxy's records
// (known players, play sessions): every name, and Bedrock names also without
// a leading Floodgate prefix ("." by default), since the proxy sees a Bedrock
// player's name as Geyser sends it, before Floodgate adds the prefix.
func (id Identity) StoreNames() []string {
	names := slices.Clone(id.Names)
	for _, n := range id.Names {
		if v := strings.TrimLeft(n, ".*-+!"); v != "" && !strings.EqualFold(v, n) {
			names = append(names, v)
		}
	}
	return names
}

// Owns reports whether a record of the proxy (name, UUID as the client sent
// it, Bedrock flag) belongs to the player: by UUID, by name (any case), and
// a Bedrock record by the name without the Floodgate prefix. A Java player
// of the plain name is a different person and is not matched that way.
func (id Identity) Owns(name, uuid string, bedrock bool) bool {
	if slices.ContainsFunc(id.Names, func(n string) bool { return strings.EqualFold(n, name) }) || uuid != "" && slices.Contains(id.UUIDs, strings.ToLower(uuid)) {
		return true
	}
	if !bedrock {
		return false
	}
	return slices.ContainsFunc(id.Names, func(n string) bool {
		v := strings.TrimLeft(n, ".*-+!")
		return v != "" && !strings.EqualFold(v, n) && strings.EqualFold(v, name)
	})
}

// knownRows returns the known players' rows of the player (Identity.Owns).
func (s *Service) knownRows(ctx context.Context, id Identity) ([]store.KnownPlayer, error) {
	rows, err := s.st.KnownPlayersMatching(ctx, id.StoreNames(), id.UUIDs)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(p store.KnownPlayer) bool { return !id.Owns(p.Name, p.UUID, p.Bedrock) }), nil
}

// resolveKnown adds the names and UUIDs known players' rows link to the identity.
func (s *Service) resolveKnown(ctx context.Context, id *Identity, addName, addUUID func(string)) {
	rows, err := s.knownRows(ctx, *id)
	if err != nil {
		return
	}
	for _, p := range rows {
		if !p.Bedrock {
			// a Bedrock row may carry the name without its prefix, which
			// is a Java player's name too
			addName(p.Name)
		}
		if p.UUID != "" {
			addUUID(p.UUID)
		}
	}
}

// exportKnown writes known_players.json with the rows of the chosen servers.
func (s *Service) exportKnown(ctx context.Context, zw *stampedZip, servers []*store.Server, id Identity) error {
	rows, err := s.knownRows(ctx, id)
	if err != nil {
		return err
	}
	names := map[string]string{}
	for _, v := range servers {
		names[v.ID] = v.Name
	}
	type row struct {
		Server string `json:"server"`
		store.KnownPlayer
	}
	out := []row{}
	for _, p := range rows {
		if n, ok := names[p.ServerID]; ok {
			out = append(out, row{Server: n, KnownPlayer: p})
		}
	}
	if len(out) == 0 {
		return nil
	}
	f, err := zw.Create("known_players.json")
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// EraseKnown deletes every known player row of the identity, on all servers
// (the bot protection would otherwise still let the player in by name).
func (s *Service) EraseKnown(ctx context.Context, id Identity) (int64, error) {
	rows, err := s.knownRows(ctx, id)
	if err != nil {
		return 0, err
	}
	uuids := slices.Clone(id.UUIDs)
	for _, p := range rows {
		if p.UUID != "" {
			uuids = append(uuids, p.UUID)
		}
	}
	return s.st.DeleteKnownPlayers(ctx, id.Names, uuids)
}
