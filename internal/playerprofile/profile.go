// Package playerprofile builds one player's profile across the servers a
// user can see (docs/decisions.md, "Player profile"): who they are, where
// they are online, and per server whitelist, operator level, ban, when the
// proxy saw them and their play sessions.
//
// It only reads. Changes go through the players tab's API. The caller
// decides which servers the user may see; nothing about other servers is
// read or matched, so a restricted user cannot learn that a player exists
// elsewhere. Reading every server's lists is bounded: a few servers at
// once, a timeout per server, and a server that cannot be read is reported
// instead of failing the profile.
package playerprofile

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/players"
	"github.com/Craterium/Craterium/internal/privacy"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Source is what the builder needs of the players service (players.Service
// has it).
type Source interface {
	Lists(ctx context.Context, v *store.Server) (*players.Lists, error)
	ProxyOnline(serverID string) []gameproxy.OnlinePlayer
	HasProxy() bool
}

// Builder builds profiles.
type Builder struct {
	st  *store.Store
	src Source
	// Mojang looks up an account by name, for a name no visible server
	// knows (nil: no lookup). It should cache and rate limit.
	Mojang func(ctx context.Context, name string) (string, string, error)
	// Concurrency is how many servers are read at once.
	Concurrency int
	// PerServer bounds the reads of one server.
	PerServer time.Duration
	// MaxSessions bounds the sessions read from the store per profile.
	MaxSessions int
	// Recent is how many sessions the profile lists.
	Recent int
}

// New makes a builder with the default bounds.
func New(st *store.Store, src Source) *Builder {
	return &Builder{st: st, src: src, Concurrency: 8, PerServer: 6 * time.Second, MaxSessions: 10000, Recent: 50}
}

// ErrBadPlayer: the query is neither a name nor a UUID.
var ErrBadPlayer = privacy.ErrBadPlayer

// Input is one profile request.
type Input struct {
	Query string
	// Servers the user can see; nothing else is read.
	Servers []*store.Server
	// CanManage reports whether the user may change players on v (the
	// players right); nil: never.
	CanManage func(v *store.Server) bool
}

// Profile is the answer.
type Profile struct {
	Query string `json:"query"`
	// Found: some server the user can see knows the player.
	Found bool `json:"found"`
	// Name and UUID to show: the newest name seen, a Mojang UUID when
	// there is one.
	Name  string   `json:"name"`
	UUID  string   `json:"uuid"`
	Names []string `json:"names"`
	UUIDs []string `json:"uuids"`
	// Edition: "java" or "bedrock" (came through Geyser, or a Floodgate name).
	Edition string `json:"edition"`
	// FromMojang: no server knew the name; the UUID is Mojang's.
	FromMojang bool `json:"from_mojang,omitempty"`
	// MojangError: the lookup failed (not "no such account").
	MojangError string `json:"mojang_error,omitempty"`
	// Online: where the built-in proxy sees them now.
	Online []OnlineAt `json:"online"`
	// ProxyOnline: the online list comes from the built-in proxy (false:
	// the panel does not know who is online).
	ProxyOnline bool          `json:"proxy_online"`
	Servers     []ServerEntry `json:"servers"`
	// Sessions: the newest play sessions on the servers shown.
	Sessions []Session `json:"sessions"`
	// Unreadable: servers whose lists could not be read.
	Unreadable []Unreadable `json:"unreadable"`
}

// OnlineAt is one server the player is on now.
type OnlineAt struct {
	ServerID   string    `json:"server_id"`
	ServerName string    `json:"server_name"`
	Since      time.Time `json:"since"`
}

// ServerEntry is what one server knows about the player.
type ServerEntry struct {
	ServerID   string         `json:"server_id"`
	ServerName string         `json:"server_name"`
	Kind       string         `json:"kind"`
	State      serverrt.State `json:"state"`
	// Supported: the server has lists (not a proxy).
	Supported bool `json:"supported"`
	// Apply: how a change applies now ("console", "file", "" = not now).
	Apply     string `json:"apply"`
	ApplyNote string `json:"apply_note,omitempty"`
	// Name: how this server knows the player (for the players API).
	Name string `json:"name"`
	// Whitelisted, Op, Ban are nil/false when the lists could not be read
	// (Error says why).
	Whitelisted bool         `json:"whitelisted"`
	Op          *players.Op  `json:"op,omitempty"`
	Ban         *players.Ban `json:"ban,omitempty"`
	// InNameCache: the server's usercache.json has them.
	InNameCache bool       `json:"in_name_cache"`
	OnlineSince *time.Time `json:"online_since,omitempty"`
	// FirstSeen, LastSeen: joins through the built-in proxy (known
	// players; the last join is written at most once an hour).
	FirstSeen *time.Time `json:"first_seen,omitempty"`
	LastSeen  *time.Time `json:"last_seen,omitempty"`
	// Sessions, Played: play sessions the proxy recorded.
	Sessions  int        `json:"sessions"`
	PlayedSec int64      `json:"played_seconds"`
	LastLeft  *time.Time `json:"last_left,omitempty"`
	CanManage bool       `json:"can_manage"`
	Error     string     `json:"error,omitempty"`
}

// Session is one play session.
type Session struct {
	ServerID   string    `json:"server_id"`
	ServerName string    `json:"server_name"`
	Name       string    `json:"name"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
}

// Unreadable is a server whose lists could not be read.
type Unreadable struct {
	ServerID   string `json:"server_id"`
	ServerName string `json:"server_name"`
	Error      string `json:"error"`
}

type serverData struct {
	v      *store.Server
	lists  *players.Lists
	err    error
	online []gameproxy.OnlinePlayer
}

// Build reads the visible servers and assembles the profile.
func (b *Builder) Build(ctx context.Context, in Input) (*Profile, error) {
	id, err := privacy.ParseQuery(in.Query)
	if err != nil {
		return nil, err
	}
	data := b.read(ctx, in.Servers)
	ids := make([]string, len(in.Servers))
	for i, v := range in.Servers {
		ids[i] = v.ID
	}
	visible := func(serverID string) bool { return slices.Contains(ids, serverID) }

	known, err := b.resolve(ctx, &id, data, visible)
	if err != nil {
		return nil, err
	}
	p := &Profile{Query: strings.TrimSpace(in.Query), ProxyOnline: b.src.HasProxy(), Online: []OnlineAt{}, Servers: []ServerEntry{}, Sessions: []Session{}, Unreadable: []Unreadable{}}
	sessions, err := b.sessions(ctx, id, ids)
	if err != nil {
		return nil, err
	}
	b.assemble(p, id, data, known, sessions, in.CanManage)

	if !p.Found && b.Mojang != nil && players.ValidName(p.Query) {
		// a name no visible server knows: Mojang may know the account, and
		// a renamed player is in the lists under the old name with this UUID
		name, uuid, err := b.Mojang(ctx, p.Query)
		switch {
		case err == nil:
			id.AddName(name)
			id.AddUUID(uuid)
			if known, err = b.resolve(ctx, &id, data, visible); err != nil {
				return nil, err
			}
			if sessions, err = b.sessions(ctx, id, ids); err != nil {
				return nil, err
			}
			*p = Profile{Query: p.Query, ProxyOnline: p.ProxyOnline, Online: []OnlineAt{}, Servers: []ServerEntry{}, Sessions: []Session{}, Unreadable: []Unreadable{}}
			b.assemble(p, id, data, known, sessions, in.CanManage)
			p.FromMojang = true
			p.Name, p.UUID = name, uuid
		case errors.Is(err, players.ErrUnknownPlayer):
		default:
			p.MojangError = err.Error()
		}
	}
	return p, nil
}

// read reads every server's lists, a few at a time, each within PerServer.
func (b *Builder) read(ctx context.Context, servers []*store.Server) []*serverData {
	out := make([]*serverData, len(servers))
	sem := make(chan struct{}, max(b.Concurrency, 1))
	var wg sync.WaitGroup
	for i, v := range servers {
		d := &serverData{v: v, online: b.src.ProxyOnline(v.ID)}
		out[i] = d
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				d.err = errors.New("not read in time")
				return
			}
			defer func() { <-sem }()
			sctx, cancel := context.WithTimeout(ctx, b.PerServer)
			defer cancel()
			d.lists, d.err = b.src.Lists(sctx, v)
			if d.err != nil && sctx.Err() != nil {
				d.err = errors.New("the node did not answer in time")
			}
		}()
	}
	wg.Wait()
	return out
}

// listed is every list entry of a server.
func (d *serverData) entries() []players.Player {
	if d.lists == nil {
		return nil
	}
	n := len(d.lists.Whitelist) + len(d.lists.Ops) + len(d.lists.Bans) + len(d.lists.Cache)
	out := make([]players.Player, 0, n)
	out = append(out, d.lists.Whitelist...)
	for _, o := range d.lists.Ops {
		out = append(out, o.Player)
	}
	for _, x := range d.lists.Bans {
		out = append(out, x.Player)
	}
	return append(out, d.lists.Cache...)
}

// matches: a list entry is the player's by UUID or by name. Looser than the
// privacy tool's rule for list entries, so a whitelist entry typed in
// another case on an offline-mode server still shows.
func matches(id privacy.Identity, name, uuid string) bool {
	return uuid != "" && slices.Contains(id.UUIDs, players.NormalizeUUID(uuid)) ||
		name != "" && slices.ContainsFunc(id.Names, func(n string) bool { return strings.EqualFold(n, name) })
}

// resolve links names and UUIDs the way the privacy tool does (two rounds:
// a UUID leads to names, a name to UUIDs), from the visible servers' lists,
// the proxy's online lists and its known players. It returns the known
// players' rows of the player on visible servers.
func (b *Builder) resolve(ctx context.Context, id *privacy.Identity, data []*serverData, visible func(string) bool) ([]store.KnownPlayer, error) {
	var known []store.KnownPlayer
	for range 2 {
		rows, err := b.st.KnownPlayersMatching(ctx, id.StoreNames(), id.UUIDs)
		if err != nil {
			return nil, err
		}
		known = known[:0]
		for _, k := range rows {
			if !visible(k.ServerID) || !id.Owns(k.Name, k.UUID, k.Bedrock) {
				continue
			}
			known = append(known, k)
			if !k.Bedrock {
				// a Bedrock row may carry the name without its prefix,
				// which is a Java player's name too
				id.AddName(k.Name)
			}
			if k.UUID != "" {
				id.AddUUID(k.UUID)
			}
		}
		for _, d := range data {
			for _, o := range d.online {
				if id.Owns(o.Name, o.UUID, o.Bedrock) && o.UUID != "" {
					id.AddUUID(o.UUID)
				}
			}
			for _, e := range d.entries() {
				if e.UUID != "" && matches(*id, e.Name, e.UUID) {
					id.AddUUID(e.UUID)
					id.AddName(e.Name)
				}
			}
		}
	}
	return known, nil
}

// sessions reads the player's sessions on the visible servers, newest first.
func (b *Builder) sessions(ctx context.Context, id privacy.Identity, servers []string) ([]store.PlayerSession, error) {
	if len(servers) == 0 {
		return nil, nil
	}
	rows, err := b.st.PlayerSessionsMatching(ctx, id.StoreNames(), id.UUIDs, servers, b.MaxSessions)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(s store.PlayerSession) bool { return !id.Owns(s.Name, s.UUID, s.Bedrock) }), nil
}

func ptr[T any](v T) *T { return &v }

// assemble fills p from what was read.
func (b *Builder) assemble(p *Profile, id privacy.Identity, data []*serverData, known []store.KnownPlayer, sessions []store.PlayerSession, canManage func(*store.Server) bool) {
	p.Names, p.UUIDs = id.Names, id.UUIDs
	bedrock := false
	// the newest name: online now, then the newest session, the newest join
	var newest string
	var newestAt time.Time
	seen := func(name string, at time.Time) {
		if name != "" && at.After(newestAt) {
			newest, newestAt = name, at
		}
	}
	for _, d := range data {
		v := d.v
		e := ServerEntry{ServerID: v.ID, ServerName: v.Name, Kind: v.Kind, State: serverrt.StateUnknown}
		hit := false
		if d.err != nil {
			e.Error = d.err.Error()
			p.Unreadable = append(p.Unreadable, Unreadable{ServerID: v.ID, ServerName: v.Name, Error: e.Error})
		} else {
			l := d.lists
			e.State, e.Supported, e.Apply, e.ApplyNote = l.State, l.Supported, l.Apply, l.ApplyNote
			for _, w := range l.Whitelist {
				if matches(id, w.Name, w.UUID) {
					e.Whitelisted, e.Name, hit = true, w.Name, true
				}
			}
			for _, o := range l.Ops {
				if matches(id, o.Name, o.UUID) {
					e.Op, e.Name, hit = ptr(o), o.Name, true
				}
			}
			for _, x := range l.Bans {
				if matches(id, x.Name, x.UUID) {
					e.Ban, e.Name, hit = ptr(x), x.Name, true
				}
			}
			for _, c := range l.Cache {
				if matches(id, c.Name, c.UUID) {
					e.InNameCache, hit = true, true
					if e.Name == "" {
						e.Name = c.Name
					}
				}
			}
			if len(l.Problems) > 0 {
				e.Error = "Could not read " + strings.Join(l.Problems, "; ")
			}
		}
		for _, o := range d.online {
			if id.Owns(o.Name, o.UUID, o.Bedrock) {
				e.OnlineSince, hit = ptr(o.Since), true
				e.Name = o.Name
				bedrock = bedrock || o.Bedrock
				p.Online = append(p.Online, OnlineAt{ServerID: v.ID, ServerName: v.Name, Since: o.Since})
				seen(o.Name, time.Now())
			}
		}
		for _, k := range known {
			if k.ServerID != v.ID {
				continue
			}
			hit = true
			bedrock = bedrock || k.Bedrock
			if e.FirstSeen == nil || k.FirstSeen.Before(*e.FirstSeen) {
				e.FirstSeen = ptr(k.FirstSeen)
			}
			if e.LastSeen == nil || k.LastSeen.After(*e.LastSeen) {
				e.LastSeen = ptr(k.LastSeen)
			}
			seen(k.Name, k.LastSeen)
			if e.Name == "" {
				e.Name = k.Name
			}
		}
		for _, s := range sessions {
			if s.ServerID != v.ID {
				continue
			}
			hit = true
			e.Sessions++
			e.PlayedSec += int64(s.End.Sub(s.Start) / time.Second)
			if e.LastLeft == nil || s.End.After(*e.LastLeft) {
				e.LastLeft = ptr(s.End)
			}
			// a session starts with a join the known players may not
			// have written yet (once an hour)
			if e.LastSeen == nil || s.Start.After(*e.LastSeen) {
				e.LastSeen = ptr(s.Start)
			}
			if e.FirstSeen == nil || s.Start.Before(*e.FirstSeen) {
				e.FirstSeen = ptr(s.Start)
			}
			seen(s.Name, s.End)
			bedrock = bedrock || s.Bedrock
			if e.Name == "" {
				e.Name = s.Name
			}
		}
		if !hit {
			continue
		}
		p.Found = true
		e.CanManage = canManage != nil && canManage(v) && e.Supported
		p.Servers = append(p.Servers, e)
	}
	names := map[string]string{}
	for _, d := range data {
		names[d.v.ID] = d.v.Name
	}
	for i, s := range sessions {
		if i >= b.Recent {
			break
		}
		p.Sessions = append(p.Sessions, Session{ServerID: s.ServerID, ServerName: names[s.ServerID], Name: s.Name, Start: s.Start, End: s.End})
	}
	slices.SortStableFunc(p.Servers, func(a, b ServerEntry) int {
		if (a.OnlineSince != nil) != (b.OnlineSince != nil) {
			if a.OnlineSince != nil {
				return -1
			}
			return 1
		}
		at, bt := lastActive(a), lastActive(b)
		if c := bt.Compare(at); c != 0 {
			return c
		}
		return strings.Compare(strings.ToLower(a.ServerName), strings.ToLower(b.ServerName))
	})

	p.Name = newest
	if p.Name == "" {
		for _, e := range p.Servers {
			if e.Name != "" {
				p.Name = e.Name
				break
			}
		}
	}
	if p.Name == "" && len(id.Names) > 0 {
		p.Name = id.Names[0]
	}
	p.UUID = pickUUID(id.UUIDs, p.Name)
	if bedrock || floodgateName(p.Name) {
		p.Edition = "bedrock"
	} else {
		p.Edition = "java"
	}
}

func lastActive(e ServerEntry) time.Time {
	var t time.Time
	for _, x := range []*time.Time{e.LastSeen, e.LastLeft} {
		if x != nil && x.After(t) {
			t = *x
		}
	}
	return t
}

// pickUUID prefers a Mojang account's UUID (version 4), then Floodgate's
// (version 0, Bedrock), then the offline-mode UUID of the name shown.
func pickUUID(uuids []string, name string) string {
	for _, want := range []byte{'4', '0'} {
		for _, u := range uuids {
			if len(u) == 36 && u[14] == want {
				return u
			}
		}
	}
	if name != "" {
		off := privacy.OfflineUUID(name)
		if slices.Contains(uuids, off) {
			return off
		}
	}
	if len(uuids) > 0 {
		return uuids[0]
	}
	return ""
}

// floodgateName: Floodgate's prefix (punctuation) before the gamertag.
func floodgateName(n string) bool {
	return n != "" && strings.ContainsRune(".*-+!", rune(n[0]))
}
