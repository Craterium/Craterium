package players

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// The list files of a vanilla (and Paper, Spigot, Fabric, ...) server, in the
// server folder. The server reads them on start and rewrites them on every
// change it makes itself, so the panel only edits them while it is stopped.
const (
	FileWhitelist  = "whitelist.json"
	FileOps        = "ops.json"
	FileBanned     = "banned-players.json"
	FileBannedIPs  = "banned-ips.json"
	FileProperties = "server.properties"
)

// TimeLayout is how the ban lists store dates (Java's "yyyy-MM-dd HH:mm:ss Z").
const TimeLayout = "2006-01-02 15:04:05 -0700"

// Forever is the "expires" value of a permanent ban.
const Forever = "forever"

// Source is what the panel writes as the source of bans it adds to a file.
const Source = "Craterium"

// WhitelistEntry is one row of whitelist.json.
type WhitelistEntry struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

// OpEntry is one row of ops.json.
type OpEntry struct {
	UUID                string `json:"uuid"`
	Name                string `json:"name"`
	Level               int    `json:"level"`
	BypassesPlayerLimit bool   `json:"bypassesPlayerLimit"`
}

// BanEntry is one row of banned-players.json.
type BanEntry struct {
	UUID    string `json:"uuid"`
	Name    string `json:"name"`
	Created string `json:"created"`
	Source  string `json:"source"`
	Expires string `json:"expires"`
	Reason  string `json:"reason"`
}

// IPBanEntry is one row of banned-ips.json.
type IPBanEntry struct {
	IP      string `json:"ip"`
	Created string `json:"created"`
	Source  string `json:"source"`
	Expires string `json:"expires"`
	Reason  string `json:"reason"`
}

// ParseList decodes one of the list files. A missing or empty file is an
// empty list (servers create them on first start).
func ParseList[T any](content string) ([]T, error) {
	out := []T{}
	if strings.TrimSpace(content) == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		return nil, fmt.Errorf("the file is not a valid list: %v", err)
	}
	if out == nil {
		out = []T{}
	}
	return out, nil
}

// EncodeList writes a list the way Minecraft does (two-space indent).
func EncodeList[T any](list []T) string {
	if list == nil {
		list = []T{}
	}
	b, _ := json.MarshalIndent(list, "", "  ")
	return string(b) + "\n"
}

func sameName(a, b string) bool { return strings.EqualFold(a, b) }

// AddWhitelist adds a player unless the name or UUID is already listed.
func AddWhitelist(list []WhitelistEntry, e WhitelistEntry) ([]WhitelistEntry, bool) {
	for _, x := range list {
		if sameName(x.Name, e.Name) || (e.UUID != "" && strings.EqualFold(x.UUID, e.UUID)) {
			return list, false
		}
	}
	return append(list, e), true
}

// RemoveWhitelist removes a player by name.
func RemoveWhitelist(list []WhitelistEntry, name string) ([]WhitelistEntry, bool) {
	return removeBy(list, func(x WhitelistEntry) bool { return sameName(x.Name, name) })
}

// SetOp adds an operator or updates the level and bypass flag of an existing one.
func SetOp(list []OpEntry, e OpEntry) ([]OpEntry, bool) {
	for i, x := range list {
		if sameName(x.Name, e.Name) || (e.UUID != "" && strings.EqualFold(x.UUID, e.UUID)) {
			if x.Level == e.Level && x.BypassesPlayerLimit == e.BypassesPlayerLimit {
				return list, false
			}
			list[i].Level, list[i].BypassesPlayerLimit = e.Level, e.BypassesPlayerLimit
			return list, true
		}
	}
	return append(list, e), true
}

// RemoveOp removes an operator by name.
func RemoveOp(list []OpEntry, name string) ([]OpEntry, bool) {
	return removeBy(list, func(x OpEntry) bool { return sameName(x.Name, name) })
}

// SetBan adds a ban or replaces the existing ban of that player.
func SetBan(list []BanEntry, e BanEntry) []BanEntry {
	list, _ = RemoveBan(list, e.Name)
	return append(list, e)
}

// RemoveBan removes the ban of a player by name.
func RemoveBan(list []BanEntry, name string) ([]BanEntry, bool) {
	return removeBy(list, func(x BanEntry) bool { return sameName(x.Name, name) })
}

// SetIPBan adds a ban or replaces the existing ban of that address.
func SetIPBan(list []IPBanEntry, e IPBanEntry) []IPBanEntry {
	list, _ = RemoveIPBan(list, e.IP)
	return append(list, e)
}

// RemoveIPBan removes the ban of an address.
func RemoveIPBan(list []IPBanEntry, ip string) ([]IPBanEntry, bool) {
	return removeBy(list, func(x IPBanEntry) bool { return sameIP(x.IP, ip) })
}

func sameIP(a, b string) bool {
	ca, err1 := ParseIP(a)
	cb, err2 := ParseIP(b)
	if err1 != nil || err2 != nil {
		return a == b
	}
	return ca == cb
}

func removeBy[T any](list []T, match func(T) bool) ([]T, bool) {
	out := list[:0:0]
	for _, x := range list {
		if !match(x) {
			out = append(out, x)
		}
	}
	return out, len(out) != len(list)
}

// BanTimes builds the created and expires fields of a new ban.
func BanTimes(now time.Time, expires *time.Time) (created, exp string) {
	created = now.Format(TimeLayout)
	exp = Forever
	if expires != nil {
		exp = expires.Format(TimeLayout)
	}
	return created, exp
}

// ParseBanTime reads a "created" or "expires" value; nil for "forever" or a
// value it cannot read.
func ParseBanTime(s string) *time.Time {
	if s == "" || strings.EqualFold(s, Forever) {
		return nil
	}
	t, err := time.Parse(TimeLayout, s)
	if err != nil {
		return nil
	}
	t = t.UTC()
	return &t
}
