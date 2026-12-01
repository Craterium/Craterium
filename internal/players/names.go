// Package players manages the players of a Minecraft server: who is online
// (from the built-in proxy, or the console's "list" as a fallback), the
// whitelist, operators and bans.
//
// While a server runs, changes go through console commands so the server
// applies them at once; while it is stopped, whitelist.json, ops.json,
// banned-players.json, banned-ips.json and server.properties are edited
// directly through the node's file operations (pkg/fileops: in-process for
// the local node, through the agent for remote ones).
//
// Every value that ends up in a console command is validated first: player
// names are 3 to 16 characters of [A-Za-z0-9_], addresses must parse as IPs
// and reasons are one line of printable text.
package players

import (
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var nameRe = regexp.MustCompile(`^[A-Za-z0-9_]{3,16}$`)

// ValidName reports whether s is a Minecraft Java player name. Only names that
// pass may ever be put into a console command.
func ValidName(s string) bool { return nameRe.MatchString(s) }

// ErrName is returned for a name that is not valid.
var ErrName = errors.New("player names are 3 to 16 letters, digits or underscores")

// MaxReason bounds kick and ban reasons.
const MaxReason = 256

// CleanReason trims a kick or ban reason and checks that it is one line of
// printable text, so it cannot end the console command early or inject a
// second one.
func CleanReason(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !utf8.ValidString(s) {
		return "", errors.New("the reason is not valid text")
	}
	if utf8.RuneCountInString(s) > MaxReason {
		return "", fmt.Errorf("reasons are at most %d characters", MaxReason)
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == ' ' || r == ' ' {
			return "", errors.New("the reason must be one line without control characters")
		}
	}
	return s, nil
}

// ParseIP accepts an IPv4 or IPv6 address (no ranges: Minecraft bans single
// addresses) and returns it in canonical form.
func ParseIP(s string) (string, error) {
	a, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil || a.Zone() != "" {
		return "", errors.New("that is not an IP address")
	}
	return a.Unmap().String(), nil
}

// OfflineUUID is the UUID an offline-mode server gives a player: a version 3
// UUID of "OfflinePlayer:<name>" (Java's UUID.nameUUIDFromBytes).
func OfflineUUID(name string) string {
	h := md5.Sum([]byte("OfflinePlayer:" + name))
	h[6] = h[6]&0x0f | 0x30
	h[8] = h[8]&0x3f | 0x80
	return formatUUID(h[:])
}

func formatUUID(b []byte) string {
	s := hex.EncodeToString(b)
	return s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]
}

// NormalizeUUID turns a UUID with or without dashes into the dashed, lower
// case form; "" when it is not a UUID.
func NormalizeUUID(s string) string {
	s = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "-", ""))
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 16 {
		return ""
	}
	return formatUUID(b)
}
