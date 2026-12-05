package players

// Bedrock players (Geyser + Floodgate) join with a Java name of Floodgate's
// username-prefix (default ".") plus their gamertag, spaces as underscores,
// and a UUID made of their XUID. The whitelist takes them as such: the panel
// looks the XUID up like Floodgate's fwhitelist does (GeyserMC's API) and
// writes the entry to whitelist.json, then reloads it on a running server.
// The name never reaches a console command.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/store"
)

// XboxAPI finds the XUID of a gamertag through GeyserMC's global API. It
// knows players who joined any server through Geyser.
type XboxAPI struct {
	Base   string // tests point it at a fake
	Client *http.Client

	mu    sync.Mutex
	cache map[string]xboxHit
}

type xboxHit struct {
	xuid uint64
	at   time.Time
}

// ErrUnknownGamertag: GeyserMC's API does not know the gamertag.
var ErrUnknownGamertag = errors.New("unknown gamertag")

func NewXboxAPI() *XboxAPI {
	return &XboxAPI{Base: "https://api.geysermc.org/v2/xbox/xuid/", Client: &http.Client{Timeout: MojangTimeout}, cache: map[string]xboxHit{}}
}

// XUID returns the Xbox user ID of a gamertag.
func (x *XboxAPI) XUID(ctx context.Context, gamertag string) (uint64, error) {
	key := strings.ToLower(gamertag)
	x.mu.Lock()
	if h, ok := x.cache[key]; ok && time.Since(h.at) < time.Hour {
		x.mu.Unlock()
		return h.xuid, nil
	}
	x.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, MojangTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, x.Base+url.PathEscape(gamertag), nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := x.Client.Do(req)
	if err != nil {
		return 0, errors.New("GeyserMC's API is not reachable from the panel")
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	// a gamertag it has not seen answers 503 "Unable to find user in our cache"
	if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusNoContent || strings.Contains(string(raw), "Unable to find user") {
		return 0, ErrUnknownGamertag
	}
	if res.StatusCode != http.StatusOK {
		var msg struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &msg) == nil && msg.Message != "" {
			return 0, fmt.Errorf("GeyserMC's API answered %d: %s", res.StatusCode, msg.Message)
		}
		return 0, fmt.Errorf("GeyserMC's API answered %d", res.StatusCode)
	}
	var body struct {
		XUID json.Number `json:"xuid"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		return 0, errors.New("GeyserMC's API sent an answer the panel cannot read")
	}
	if body.XUID == "" {
		return 0, ErrUnknownGamertag // {} for a gamertag it has not seen
	}
	n, err := strconv.ParseUint(body.XUID.String(), 10, 64)
	if err != nil || n == 0 {
		return 0, errors.New("GeyserMC's API sent an answer the panel cannot read")
	}
	x.mu.Lock()
	x.cache[key] = xboxHit{xuid: n, at: time.Now()}
	x.mu.Unlock()
	return n, nil
}

// FloodgateUUID is the UUID Floodgate gives a Bedrock player: the XUID in
// the low 64 bits.
func FloodgateUUID(xuid uint64) string {
	h := fmt.Sprintf("%016x", xuid)
	return "00000000-0000-0000-" + h[:4] + "-" + h[4:]
}

// bedrockNameRe: a short punctuation prefix plus a gamertag as Floodgate
// spells it (letters, digits, underscores for spaces). Validate lets these
// through for the whitelist; Apply decides with the server's real prefix.
var bedrockNameRe = regexp.MustCompile(`^[!-/:-@\[-^` + "`" + `{-~]{1,3}[A-Za-z0-9_]{1,16}$`)

var prefixRe = regexp.MustCompile(`(?m)^username-prefix:\s*(?:"([^"]*)"|'([^']*)'|(\S*))\s*(?:#.*)?$`)

// floodgatePrefix reads Floodgate's username-prefix ("." when unset).
func floodgatePrefix(ctx context.Context, rt Runtime, id string) string {
	for _, p := range []string{"plugins/floodgate/config.yml", "config/floodgate/config.yml"} {
		f, err := readFile(ctx, rt, id, p)
		if err != nil || !f.exists {
			continue
		}
		if m := prefixRe.FindStringSubmatch(f.content); m != nil {
			return m[1] + m[2] + m[3]
		}
		return "."
	}
	return "."
}

// bedrockTarget says whether a whitelist name is a Bedrock player on this
// server; it returns the gamertag. An error explains a name that looks like
// one but cannot be.
func bedrockTarget(ctx context.Context, rt Runtime, v *store.Server, name string) (string, bool, error) {
	if ValidName(name) && !bedrockNameRe.MatchString(name) {
		return "", false, nil
	}
	prefix := floodgatePrefix(ctx, rt, v.ID)
	if prefix == "" || !strings.HasPrefix(name, prefix) {
		if ValidName(name) {
			return "", false, nil
		}
		return "", false, userErr(statusUnprocessed, "%s is not a Java name, and Floodgate's prefix on this server is %q", name, prefix)
	}
	if !v.Bedrock {
		return "", false, userErr(statusConflict, "names starting with %q are Bedrock players. Turn on Bedrock players in this server's Settings first", prefix)
	}
	tag := strings.TrimPrefix(name, prefix)
	if tag == "" || len(tag) > 16 || strings.Trim(tag, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_") != "" {
		return "", false, userErr(statusUnprocessed, "a gamertag is letters, digits and spaces (written as _)")
	}
	return strings.ReplaceAll(tag, "_", " "), true, nil
}

// applyBedrockWhitelist adds or removes a Bedrock player in whitelist.json
// and reloads the list on a running server.
func (s *Service) applyBedrockWhitelist(ctx context.Context, rt Runtime, v *store.Server, c Change, mode, gamertag string) (Result, error) {
	res := Result{Via: "file", Name: c.Name}
	switch c.Action {
	case "whitelist.add":
		xuid, err := s.Xbox.XUID(ctx, gamertag)
		if errors.Is(err, ErrUnknownGamertag) {
			return res, userErr(statusUnprocessed, "GeyserMC does not know the gamertag %q yet. It learns gamertags when the player joins any server through Geyser: let them join once (they are refused by the whitelist), then add them again", gamertag)
		}
		if err != nil {
			return res, userErr(statusBadGateway, "could not look up %q: %v", gamertag, err)
		}
		res.UUID = FloodgateUUID(xuid)
		name := c.Name
		if len(name) > 16 {
			name = name[:16] // Floodgate cuts the Java name to 16 characters
		}
		res.Name = name
		err = editList(ctx, rt, v.ID, FileWhitelist, func(l []WhitelistEntry) ([]WhitelistEntry, bool, error) {
			l, ok := AddWhitelist(l, WhitelistEntry{UUID: res.UUID, Name: name})
			if !ok {
				res.Reply = name + " is already on the whitelist."
			}
			return l, ok, nil
		})
		if err != nil {
			return res, err
		}
	case "whitelist.remove":
		err := editList(ctx, rt, v.ID, FileWhitelist, func(l []WhitelistEntry) ([]WhitelistEntry, bool, error) {
			l, ok := RemoveWhitelist(l, c.Name)
			if !ok {
				return l, false, userErr(statusUnprocessed, "%s is not on the whitelist", c.Name)
			}
			return l, true, nil
		})
		if err != nil {
			return res, err
		}
	}
	if mode == "console" {
		// the running server keeps the list in memory
		if _, err := s.command(rt, v.ID, "whitelist reload", func(string, []string) bool { return true }); err != nil {
			return res, userErr(statusConflict, "whitelist.json is updated, but the console did not take \"whitelist reload\": %v", err)
		}
		res.Via = "console"
	}
	return res, nil
}
