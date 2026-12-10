package players

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// MojangAPI looks up the UUID of an online-mode account. It runs on the panel
// (never in the browser) when a stopped online-mode server's files are edited
// (a running server looks names up itself), and for a player profile of a
// name no visible server knows.
type MojangAPI struct {
	// Base is the profile endpoint; tests point it at a fake.
	Base   string
	Client *http.Client

	mu    sync.Mutex
	cache map[string]mojangHit
}

type mojangHit struct {
	name, uuid string
	at         time.Time
}

// mojangMissTTL: how long "no such account" is remembered; maxMojangCache
// bounds the cache (it is cleared when full, like the skin heads').
const (
	mojangMissTTL  = 10 * time.Minute
	maxMojangCache = 4096
)

// MojangTimeout bounds one lookup.
const MojangTimeout = 6 * time.Second

// ErrUnknownPlayer: Mojang has no account with that name.
var ErrUnknownPlayer = errors.New("there is no Minecraft account with that name")

func NewMojangAPI() *MojangAPI {
	return &MojangAPI{
		Base:   "https://api.mojang.com/users/profiles/minecraft/",
		Client: &http.Client{Timeout: MojangTimeout},
		cache:  map[string]mojangHit{},
	}
}

// Lookup returns the account's name as Mojang spells it and its UUID.
func (m *MojangAPI) Lookup(ctx context.Context, name string) (string, string, error) {
	if !ValidName(name) {
		return "", "", ErrName
	}
	key := strings.ToLower(name)
	m.mu.Lock()
	if h, ok := m.cache[key]; ok && (h.uuid != "" && time.Since(h.at) < time.Hour || h.uuid == "" && time.Since(h.at) < mojangMissTTL) {
		m.mu.Unlock()
		if h.uuid == "" {
			return "", "", ErrUnknownPlayer
		}
		return h.name, h.uuid, nil
	}
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, MojangTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.Base+name, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Accept", "application/json")
	res, err := m.Client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", "", errors.New("Mojang's API did not answer in time")
		}
		return "", "", errors.New("Mojang's API is not reachable from the panel")
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusNoContent:
		m.remember(key, mojangHit{at: time.Now()})
		return "", "", ErrUnknownPlayer
	case res.StatusCode == http.StatusTooManyRequests:
		return "", "", errors.New("Mojang's API is rate limiting the panel; try again in a minute")
	case res.StatusCode != http.StatusOK:
		return "", "", fmt.Errorf("Mojang's API answered %d", res.StatusCode)
	}
	var body struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&body); err != nil {
		return "", "", errors.New("Mojang's API sent an answer the panel cannot read")
	}
	uuid := NormalizeUUID(body.ID)
	if uuid == "" || !ValidName(body.Name) {
		return "", "", errors.New("Mojang's API sent an answer the panel cannot read")
	}
	m.remember(key, mojangHit{name: body.Name, uuid: uuid, at: time.Now()})
	return body.Name, uuid, nil
}

// remember caches a hit or a miss (empty uuid), within a bound.
func (m *MojangAPI) remember(key string, h mojangHit) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.cache) >= maxMojangCache {
		clear(m.cache)
	}
	m.cache[key] = h
}
