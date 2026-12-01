package players

import (
	"regexp"
	"strconv"
	"strings"
)

// Console commands. Each builder validates its arguments again, so a value
// that did not pass ValidName, ParseIP or CleanReason can never reach the
// console, whatever the caller checked before.

func nameCmd(verb, name string) (string, error) {
	if !ValidName(name) {
		return "", ErrName
	}
	return verb + " " + name, nil
}

func withReason(cmd, reason string) (string, error) {
	r, err := CleanReason(reason)
	if err != nil {
		return "", err
	}
	if r != "" {
		cmd += " " + r
	}
	return cmd, nil
}

func WhitelistAddCmd(name string) (string, error)    { return nameCmd("whitelist add", name) }
func WhitelistRemoveCmd(name string) (string, error) { return nameCmd("whitelist remove", name) }
func OpCmd(name string) (string, error)              { return nameCmd("op", name) }
func DeopCmd(name string) (string, error)            { return nameCmd("deop", name) }
func PardonCmd(name string) (string, error)          { return nameCmd("pardon", name) }

// WhitelistToggleCmd turns the whitelist on or off.
func WhitelistToggleCmd(on bool) string {
	if on {
		return "whitelist on"
	}
	return "whitelist off"
}

// KickCmd kicks an online player with an optional reason.
func KickCmd(name, reason string) (string, error) {
	cmd, err := nameCmd("kick", name)
	if err != nil {
		return "", err
	}
	return withReason(cmd, reason)
}

// BanCmd bans a player with an optional reason. Vanilla has no expiry; the
// panel lifts timed bans itself (see Service.liftExpired).
func BanCmd(name, reason string) (string, error) {
	cmd, err := nameCmd("ban", name)
	if err != nil {
		return "", err
	}
	return withReason(cmd, reason)
}

// BanIPCmd bans an address. Only literal addresses: "ban-ip <player>" would
// make the server store the player's IP, which the panel avoids.
func BanIPCmd(ip, reason string) (string, error) {
	c, err := ParseIP(ip)
	if err != nil {
		return "", err
	}
	return withReason("ban-ip "+c, reason)
}

// PardonIPCmd lifts the ban of an address.
func PardonIPCmd(ip string) (string, error) {
	c, err := ParseIP(ip)
	if err != nil {
		return "", err
	}
	return "pardon-ip " + c, nil
}

// ---- reading the console ----

var (
	ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	// "[12:00:00 INFO]: ", "[12:00:00] [Server thread/INFO]: ", "[Server thread/INFO] [minecraft/DedicatedServer]: "
	logPrefixRe = regexp.MustCompile(`^(\[[^\]]*\]\s*)+:?\s*(\[[^\]]*\]:\s*)?`)
	// 1.13+: "There are 2 of a max of 20 players online: Alice, Bob"
	// 1.12 and older: "There are 2/20 players online:" and the names on the next line
	listRe = regexp.MustCompile(`There are (\d+)(?: of a max of |/)(\d+) players online:?\s*(.*)$`)
)

// CleanLine strips ANSI codes and the log prefix from a console line.
func CleanLine(line string) string {
	line = ansiRe.ReplaceAllString(line, "")
	line = strings.TrimSpace(line)
	line = strings.TrimSpace(logPrefixRe.ReplaceAllString(line, ""))
	// 26.x logs command feedback as "System chat: Added Steve to the whitelist"
	return strings.TrimPrefix(line, "System chat: ")
}

// ListResult is the answer to the "list" command.
type ListResult struct {
	Count int
	Max   int
	Names []string
	// NeedNames: the count is above zero but the names come on the next line
	NeedNames bool
}

// ParseListLine reads the answer to "list" from one console line.
func ParseListLine(line string) (ListResult, bool) {
	line = CleanLine(line)
	m := listRe.FindStringSubmatch(line)
	if m == nil {
		return ListResult{}, false
	}
	var r ListResult
	r.Count, _ = strconv.Atoi(m[1])
	r.Max, _ = strconv.Atoi(m[2])
	r.Names = ParseNames(m[3])
	r.NeedNames = r.Count > 0 && len(r.Names) == 0
	return r, true
}

// ParseNames reads a comma-separated list of player names; anything that is
// not a valid name (prefixes like "[AFK]", colors) is dropped.
func ParseNames(s string) []string {
	out := []string{}
	for _, f := range strings.Split(CleanLine(s), ",") {
		f = strings.TrimSpace(f)
		// "Alice (uuid)" with list uuids; ranks before the name
		if i := strings.IndexByte(f, ' '); i >= 0 {
			parts := strings.Fields(f)
			f = ""
			for _, p := range parts {
				if ValidName(p) {
					f = p
				}
			}
		}
		if ValidName(f) {
			out = append(out, f)
		}
	}
	return out
}
