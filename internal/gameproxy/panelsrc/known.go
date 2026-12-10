package panelsrc

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/store"
)

// Settings keys of the bot protection.
const (
	SettingProtection      = "proxy_protection"
	SettingProtectionState = "proxy_protection_state" // "under attack" switched on by hand
)

// LoadProtection reads the bot protection settings (gameproxy.DefaultProtection
// when never saved; fields a saved value lacks keep their default).
func LoadProtection(ctx context.Context, st *store.Store) (gameproxy.ProtectionConfig, error) {
	kv, err := st.Settings(ctx)
	if err != nil {
		return gameproxy.ProtectionConfig{}, err
	}
	c := gameproxy.DefaultProtection
	c.Servers = map[string]string{}
	if raw := kv[SettingProtection]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &c); err != nil {
			c = gameproxy.DefaultProtection
		}
	}
	if c.Validate() != nil {
		c = gameproxy.DefaultProtection
		c.Servers = map[string]string{}
	}
	return c, nil
}

// SaveProtection validates and stores the settings.
func SaveProtection(ctx context.Context, st *store.Store, c gameproxy.ProtectionConfig) error {
	if err := c.Validate(); err != nil {
		return err
	}
	b, _ := json.Marshal(c)
	return st.SetSettings(ctx, map[string]string{SettingProtection: string(b)})
}

// LoadProtectionState returns "under attack" mode as an admin left it on by
// hand, or false. Automatic mode is not kept over a restart.
func LoadProtectionState(ctx context.Context, st *store.Store) (gameproxy.ProtectionState, bool) {
	kv, err := st.Settings(ctx)
	if err != nil || kv[SettingProtectionState] == "" {
		return gameproxy.ProtectionState{}, false
	}
	var s gameproxy.ProtectionState
	if json.Unmarshal([]byte(kv[SettingProtectionState]), &s) != nil || !s.On || s.Auto {
		return gameproxy.ProtectionState{}, false
	}
	return s, true
}

// SaveProtectionState keeps a mode switched on by hand, and forgets it otherwise.
func SaveProtectionState(ctx context.Context, st *store.Store, s gameproxy.ProtectionState) error {
	v := ""
	if s.On && !s.Auto {
		b, _ := json.Marshal(s)
		v = string(b)
	}
	return st.SetSettings(ctx, map[string]string{SettingProtectionState: v})
}

// KnownPlayers is the proxy's memory of players who joined before
// (gameproxy.Guard.Known and Seen), kept in the store (known_players) and
// cached in memory. It reloads by itself after an erase or a purge.
type KnownPlayers struct {
	st  *store.Store
	log *slog.Logger

	mu      sync.RWMutex
	byName  map[string]map[string]bool // lower-case name → UUIDs ("" for old clients)
	written map[string]time.Time       // server|name|uuid → last write
	gen     int64
	loading atomic.Bool

	queue chan store.KnownPlayer
	now   func() time.Time
}

// rewriteEvery: last_seen of a known player is written at most this often.
const rewriteEvery = time.Hour

// NewKnownPlayers loads the known players and writes new ones in the
// background until ctx ends.
func NewKnownPlayers(ctx context.Context, st *store.Store, log *slog.Logger) (*KnownPlayers, error) {
	k := &KnownPlayers{st: st, log: log, written: map[string]time.Time{}, queue: make(chan store.KnownPlayer, 512), now: time.Now}
	if err := k.reload(ctx); err != nil {
		return nil, err
	}
	go k.writer(ctx)
	return k, nil
}

func (k *KnownPlayers) reload(ctx context.Context) error {
	gen := store.KnownPlayersGen()
	list, err := k.st.KnownPlayers(ctx)
	if err != nil {
		return err
	}
	byName := make(map[string]map[string]bool, len(list))
	written := make(map[string]time.Time, len(list))
	for _, p := range list {
		n := strings.ToLower(p.Name)
		if byName[n] == nil {
			byName[n] = map[string]bool{}
		}
		byName[n][p.UUID] = true
		written[p.ServerID+"|"+n+"|"+p.UUID] = p.LastSeen
	}
	k.mu.Lock()
	k.byName, k.written, k.gen = byName, written, gen
	k.mu.Unlock()
	return nil
}

// Known implements gameproxy.Guard.Known: the name (any case) with the same
// UUID joined any server before. A client that sends no UUID (before
// 1.19.1) matches a record without one.
func (k *KnownPlayers) Known(name, uuid string) bool {
	k.maybeReload()
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.byName[strings.ToLower(name)][strings.ToLower(uuid)]
}

// maybeReload starts a reload in the background when rows were deleted
// (an erase, a purge); until it is done the old cache answers.
func (k *KnownPlayers) maybeReload() {
	k.mu.RLock()
	stale := k.gen != store.KnownPlayersGen()
	k.mu.RUnlock()
	if !stale || !k.loading.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer k.loading.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := k.reload(ctx); err != nil {
			k.log.Warn("proxy: reloading known players failed", "err", err)
		}
	}()
}

// Seen implements gameproxy.Guard.Seen.
func (k *KnownPlayers) Seen(serverID string, who gameproxy.LoginStart) {
	if who.Name == "" {
		return
	}
	n, u := strings.ToLower(who.Name), strings.ToLower(who.UUID)
	key := serverID + "|" + n + "|" + u
	now := k.now()
	k.mu.Lock()
	last, ok := k.written[key]
	if ok && now.Sub(last) < rewriteEvery {
		k.mu.Unlock()
		return
	}
	k.written[key] = now
	if k.byName[n] == nil {
		k.byName[n] = map[string]bool{}
	}
	k.byName[n][u] = true
	k.mu.Unlock()
	select {
	case k.queue <- store.KnownPlayer{ServerID: serverID, Name: who.Name, UUID: u, Bedrock: who.Bedrock, LastSeen: now}:
	default:
		// the database is behind; the player stays known in memory and is
		// written on their next join
		k.mu.Lock()
		delete(k.written, key)
		k.mu.Unlock()
	}
}

func (k *KnownPlayers) writer(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case p := <-k.queue:
			wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			if err := k.st.SeeKnownPlayer(wctx, p); err != nil && ctx.Err() == nil {
				// a deleted server (foreign key) or a busy database
				k.log.Debug("proxy: recording a known player failed", "server", p.ServerID, "err", err)
			}
			cancel()
		}
	}
}

// Count is how many different players (name and UUID) are known.
func (k *KnownPlayers) Count() int {
	k.mu.RLock()
	defer k.mu.RUnlock()
	n := 0
	for _, u := range k.byName {
		n += len(u)
	}
	return n
}
