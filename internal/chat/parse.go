// Package chat reads in-game chat out of a Minecraft server's console and
// builds the command that sends a panel user's message to the players.
//
// The console stream is the only source: it works the same for local and
// remote nodes and needs nothing installed on the server. Parsing is a best
// effort and errs on the side of missing a line rather than showing a log
// line as chat:
//
//   - the log prefix must be one of the known layouts (Paper/Spigot/Purpur,
//     vanilla, Fabric/Quilt, Forge/NeoForge), at INFO level, from the server
//     thread, a chat thread or the Minecraft logger (not a mod's logger);
//   - "<Name> text", "[Not Secure] <Name> text", "* Name action" (/me),
//     joins, leaves, deaths and advancements need a valid player name;
//   - "[Name] text" (/say) counts for [Server], [Rcon] and [@] (command
//     blocks), and for players this parser has seen; plugin log lines look
//     the same ("[LuckPerms] Loading...") and are skipped;
//   - "Name: text" (chat plugins such as EssentialsChat) only counts on
//     Spigot's "Async Chat Thread", where nothing but chat is logged.
package chat

import (
	"regexp"
	"strings"
)

// Kinds of messages.
const (
	KindChat        = "chat"        // <Name> text
	KindSay         = "say"         // [Name] text (/say)
	KindMe          = "me"          // * Name action (/me)
	KindJoin        = "join"        // Name joined the game
	KindLeave       = "leave"       // Name left the game
	KindDeath       = "death"       // Name was slain by Zombie
	KindAdvancement = "advancement" // Name has made the advancement [X]
	KindPanel       = "panel"       // sent from the panel's chat tab
)

// Message is one chat line.
type Message struct {
	Kind string `json:"kind"`
	// Name is the player (or [Server], or the panel user for KindPanel).
	Name string `json:"name"`
	// Text is what was said; for system rows the whole sentence.
	Text string `json:"text"`
	// Time is the log's own "HH:MM:SS" (the server's clock), "" if the line
	// had none.
	Time string `json:"time,omitempty"`
	// Unsigned: logged as "[Not Secure]" (the chat message was not signed).
	Unsigned bool `json:"unsigned,omitempty"`
}

var (
	ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	// legacy color codes some servers leave in the log
	sectionRe = regexp.MustCompile(`§[0-9A-Za-z]`)

	// The log prefix, in these layouts:
	//   Paper, Spigot console:  [12:34:56 INFO]: text
	//   vanilla, Spigot:        [12:34:56] [Server thread/INFO]: text
	//   Fabric, Quilt:          [12:34:56] [Server thread/INFO] (Minecraft) text
	//   Forge:                  [12:34:56] [Server thread/INFO] [minecraft/MinecraftServer]: text
	//   NeoForge:               [05Dec2026 12:34:56.789] [Server thread/INFO] [net.minecraft.server.MinecraftServer/]: text
	prefixRe = regexp.MustCompile(`^\[(?:\d{1,2}[A-Za-z]{3}\d{4} )?(\d{1,2}:\d{2}:\d{2})(?:[.,]\d{1,3})?(?: ([A-Z]+))?\]` +
		`(?: \[([^\]/]+)/([A-Z]+)\])?` +
		`(?:: | \[([^\]]+)\]: | \(([^)]+)\) )`)

	nameExpr = `[.*!~+\-]?[A-Za-z0-9_]{2,16}`
	nameRe   = regexp.MustCompile(`^` + nameExpr + `$`)

	joinRe        = regexp.MustCompile(`^(` + nameExpr + `)(?: \(formerly known as ` + nameExpr + `\))? joined the game$`)
	leaveRe       = regexp.MustCompile(`^(` + nameExpr + `) left the game$`)
	advancementRe = regexp.MustCompile(`^(` + nameExpr + `) has (?:made the advancement|completed the challenge|reached the goal) \[.+\]$`)
	meRe          = regexp.MustCompile(`^\* (` + nameExpr + `) (.+)$`)
	// the start of vanilla's death messages (death.* in en_us.json)
	deathRe = regexp.MustCompile(`^(` + nameExpr + `) (?:` +
		`was (?:slain|shot|killed|blown up|fireballed|pummeled|pricked|squashed|squished|impaled|stung|poked|struck by lightning|` +
		`frozen to death|obliterated|skewered|doomed to fall|roasted|burnt|burned|spitballed|knocked into the void|smashed|` +
		`too soft for this world|fatally)` +
		`|drowned|died|blew up|burned to death|experienced kinetic energy|fell (?:from|off|out|while|too far)|hit the ground too hard|` +
		`starved to death|suffocated|tried to swim in lava|went up in flames|went off with a bang|walked into|withered away|` +
		`froze to death|discovered the floor was lava|didn't want to live|left the confines of this world)` +
		`(?:[ ,.!].*)?$`)

	// a panel message as EchoLine prints it into the console
	panelRe = regexp.MustCompile(`^` + regexp.QuoteMeta(echoTime) + `\[(\d{2}:\d{2}:\d{2})\] ` + regexp.QuoteMeta(echoTag) + ` <([^>]{1,48})> (.+)` + regexp.QuoteMeta(echoReset) + `$`)
)

// Parser turns console lines into chat messages. It remembers the players it
// saw (joins, chat) so "[Name] text" from /say is told apart from a plugin's
// log line. Not safe for concurrent use.
type Parser struct {
	known map[string]bool
}

const maxKnown = 2000

func NewParser() *Parser { return &Parser{known: map[string]bool{}} }

func (p *Parser) remember(name string) {
	if len(p.known) >= maxKnown {
		clear(p.known)
	}
	p.known[strings.ToLower(name)] = true
}

// All parses lines in order and returns the chat among them.
func (p *Parser) All(lines []string) []Message {
	out := []Message{}
	for _, l := range lines {
		if m, ok := p.Parse(l); ok {
			out = append(out, m)
		}
	}
	return out
}

// Parse reads one console line.
func (p *Parser) Parse(raw string) (Message, bool) {
	if m := panelRe.FindStringSubmatch(raw); m != nil {
		return Message{Kind: KindPanel, Time: m[1], Name: m[2], Text: m[3]}, true
	}
	line := strings.TrimSpace(sectionRe.ReplaceAllString(ansiRe.ReplaceAllString(raw, ""), ""))
	pm := prefixRe.FindStringSubmatch(line)
	if pm == nil {
		return Message{}, false
	}
	t, level, thread, tlevel, logger, flogger := pm[1], pm[2], pm[3], pm[4], pm[5], pm[6]
	if level == "" {
		level = tlevel
	}
	if level != "INFO" {
		return Message{}, false
	}
	chatThread := strings.HasPrefix(thread, "Async Chat Thread")
	if thread != "" && thread != "Server thread" && !chatThread {
		return Message{}, false
	}
	if logger == "" {
		logger = flogger
	}
	if logger != "" && !strings.Contains(strings.ToLower(logger), "minecraft") {
		return Message{}, false // a mod's or plugin's logger
	}
	body := strings.TrimSpace(line[len(pm[0]):])
	// 26.x logs "System chat: Steve joined the game"
	for _, pre := range []string{"System chat: ", "Player chat: "} {
		body = strings.TrimPrefix(body, pre)
	}
	m := Message{Time: t}
	if rest, ok := strings.CutPrefix(body, "[Not Secure] "); ok {
		m.Unsigned, body = true, rest
	}
	switch {
	case strings.HasPrefix(body, "<"):
		end := strings.Index(body, "> ")
		if end < 0 {
			return Message{}, false
		}
		name, ok := lastName(body[1:end])
		text := strings.TrimSpace(body[end+2:])
		if !ok || text == "" {
			return Message{}, false
		}
		p.remember(name)
		m.Kind, m.Name, m.Text = KindChat, name, text
		return m, true
	case strings.HasPrefix(body, "["):
		if name, text, ok := strings.Cut(body[1:], "] "); ok && p.sayName(name) && strings.TrimSpace(text) != "" {
			m.Kind, m.Name, m.Text = KindSay, name, strings.TrimSpace(text)
			m.Unsigned = m.Unsigned && !isConsole(name)
			return m, true
		}
	}
	if mm := meRe.FindStringSubmatch(body); mm != nil {
		if !isConsole(mm[1]) {
			p.remember(mm[1])
		}
		m.Kind, m.Name, m.Text = KindMe, mm[1], mm[2]
		m.Unsigned = m.Unsigned && !isConsole(mm[1])
		return m, true
	}
	if mm := joinRe.FindStringSubmatch(body); mm != nil {
		p.remember(mm[1])
		m.Kind, m.Name, m.Text = KindJoin, mm[1], body
		return m, true
	}
	if mm := leaveRe.FindStringSubmatch(body); mm != nil {
		m.Kind, m.Name, m.Text = KindLeave, mm[1], body
		return m, true
	}
	if mm := advancementRe.FindStringSubmatch(body); mm != nil {
		m.Kind, m.Name, m.Text = KindAdvancement, mm[1], body
		return m, true
	}
	if mm := deathRe.FindStringSubmatch(body); mm != nil {
		m.Kind, m.Name, m.Text = KindDeath, mm[1], body
		return m, true
	}
	// chat plugins' "Rank Name: text": only on Spigot's chat thread, where
	// nothing else is logged
	if chatThread {
		if head, text, ok := strings.Cut(body, ": "); ok {
			if name, ok := lastName(head); ok && strings.TrimSpace(text) != "" {
				p.remember(name)
				m.Kind, m.Name, m.Text = KindChat, name, strings.TrimSpace(text)
				return m, true
			}
		}
	}
	return Message{}, false
}

// sayName reports whether "[name] text" is /say: from the console, RCON, a
// command block, or a player seen before.
func (p *Parser) sayName(name string) bool {
	return isConsole(name) || nameRe.MatchString(name) && p.known[strings.ToLower(name)]
}

// isConsole: /say and /me from the console, RCON or a command block. They are
// never signed, so "[Not Secure]" says nothing about them.
func isConsole(name string) bool { return name == "Server" || name == "Rcon" || name == "@" }

// lastName takes the player name out of a chat display name: the last word,
// so ranks before it ("[Admin] Steve", "Owner Steve") are dropped.
func lastName(s string) (string, bool) {
	f := strings.Fields(s)
	if len(f) == 0 {
		return "", false
	}
	n := f[len(f)-1]
	// "[Admin]Steve"
	if i := strings.LastIndexByte(n, ']'); i >= 0 {
		n = n[i+1:]
	}
	return n, nameRe.MatchString(n)
}
