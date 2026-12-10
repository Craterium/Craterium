package chat

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	type M = Message
	cases := []struct {
		line string
		want *Message // nil: not chat
	}{
		// Paper, Spigot, Purpur console
		{"[12:34:56 INFO]: <Steve> hello there", &M{Kind: KindChat, Name: "Steve", Text: "hello there", Time: "12:34:56"}},
		{"\x1b[0m[12:34:56 INFO]: <Steve> \x1b[33mhello\x1b[0m\x1b[m", &M{Kind: KindChat, Name: "Steve", Text: "hello", Time: "12:34:56"}},
		{"[12:34:56 INFO]: [Not Secure] <Alex_99> hi <3", &M{Kind: KindChat, Name: "Alex_99", Text: "hi <3", Time: "12:34:56", Unsigned: true}},
		{"[12:34:56 INFO]: <[Admin] Steve> ranks are dropped", &M{Kind: KindChat, Name: "Steve", Text: "ranks are dropped", Time: "12:34:56"}},
		{"[12:34:56 INFO]: <Owner Steve> word ranks too", &M{Kind: KindChat, Name: "Steve", Text: "word ranks too", Time: "12:34:56"}},
		{"[12:34:56 INFO]: <.BedrockGuy> floodgate prefix", &M{Kind: KindChat, Name: ".BedrockGuy", Text: "floodgate prefix", Time: "12:34:56"}},
		{"[12:34:56 INFO]: <Steve> <Alex> quoting is fine", &M{Kind: KindChat, Name: "Steve", Text: "<Alex> quoting is fine", Time: "12:34:56"}},
		{"[12:34:56 INFO]: [Server] Restart in 5 minutes", &M{Kind: KindSay, Name: "Server", Text: "Restart in 5 minutes", Time: "12:34:56"}},
		{"[12:34:56 INFO]: [Rcon] backup done", &M{Kind: KindSay, Name: "Rcon", Text: "backup done", Time: "12:34:56"}},
		{"[12:34:56 INFO]: [@] command block says hi", &M{Kind: KindSay, Name: "@", Text: "command block says hi", Time: "12:34:56"}},
		{"[12:34:56 INFO]: * Steve waves", &M{Kind: KindMe, Name: "Steve", Text: "waves", Time: "12:34:56"}},
		// Paper 1.21.10 logs the console's /say and /me as not secure (seen in a real run)
		{"[16:34:02 INFO]: [Not Secure] [Server] Hello from console", &M{Kind: KindSay, Name: "Server", Text: "Hello from console", Time: "16:34:02"}},
		{"[16:34:02 INFO]: [Not Secure] * Server waves", &M{Kind: KindMe, Name: "Server", Text: "waves", Time: "16:34:02"}},
		{"[16:34:02 INFO]: [Not Secure] * Steve waves", &M{Kind: KindMe, Name: "Steve", Text: "waves", Time: "16:34:02", Unsigned: true}},
		{"[12:34:56 INFO]: Steve joined the game", &M{Kind: KindJoin, Name: "Steve", Text: "Steve joined the game", Time: "12:34:56"}},
		{"[12:34:56 INFO]: Steve (formerly known as Steve2) joined the game", &M{Kind: KindJoin, Name: "Steve", Text: "Steve (formerly known as Steve2) joined the game", Time: "12:34:56"}},
		{"[12:34:56 INFO]: Steve left the game", &M{Kind: KindLeave, Name: "Steve", Text: "Steve left the game", Time: "12:34:56"}},
		{"[12:34:56 INFO]: Steve was slain by Zombie", &M{Kind: KindDeath, Name: "Steve", Text: "Steve was slain by Zombie", Time: "12:34:56"}},
		{"[12:34:56 INFO]: Steve fell from a high place", &M{Kind: KindDeath, Name: "Steve", Text: "Steve fell from a high place", Time: "12:34:56"}},
		{"[12:34:56 INFO]: Steve drowned", &M{Kind: KindDeath, Name: "Steve", Text: "Steve drowned", Time: "12:34:56"}},
		{"[12:34:56 INFO]: Steve tried to swim in lava to escape Creeper", &M{Kind: KindDeath, Name: "Steve", Text: "Steve tried to swim in lava to escape Creeper", Time: "12:34:56"}},
		{"[12:34:56 INFO]: Steve has made the advancement [Stone Age]", &M{Kind: KindAdvancement, Name: "Steve", Text: "Steve has made the advancement [Stone Age]", Time: "12:34:56"}},
		{"[12:34:56 INFO]: Steve has completed the challenge [Monsters Hunted]", &M{Kind: KindAdvancement, Name: "Steve", Text: "Steve has completed the challenge [Monsters Hunted]", Time: "12:34:56"}},

		// vanilla, Spigot (vanilla layout)
		{"[12:34:56] [Server thread/INFO]: <Steve> vanilla", &M{Kind: KindChat, Name: "Steve", Text: "vanilla", Time: "12:34:56"}},
		{"[12:34:56] [Server thread/INFO]: [Not Secure] <Steve> unsigned", &M{Kind: KindChat, Name: "Steve", Text: "unsigned", Time: "12:34:56", Unsigned: true}},
		{"[12:34:56] [Server thread/INFO]: Steve joined the game", &M{Kind: KindJoin, Name: "Steve", Text: "Steve joined the game", Time: "12:34:56"}},
		{"[12:34:56] [Async Chat Thread - #0/INFO]: <Steve> spigot chat", &M{Kind: KindChat, Name: "Steve", Text: "spigot chat", Time: "12:34:56"}},
		{"[12:34:56] [Async Chat Thread - #3/INFO]: [Member] Steve: essentials format", &M{Kind: KindChat, Name: "Steve", Text: "essentials format", Time: "12:34:56"}},
		// 26.x system messages
		{"[14:34:19] [Server thread/INFO]: System chat: Steve joined the game", &M{Kind: KindJoin, Name: "Steve", Text: "Steve joined the game", Time: "14:34:19"}},

		// Fabric, Quilt
		{"[12:34:56] [Server thread/INFO] (Minecraft) <Steve> fabric", &M{Kind: KindChat, Name: "Steve", Text: "fabric", Time: "12:34:56"}},
		{"[12:34:56] [Server thread/INFO] (Minecraft) Steve left the game", &M{Kind: KindLeave, Name: "Steve", Text: "Steve left the game", Time: "12:34:56"}},

		// Forge, NeoForge
		{"[12:34:56] [Server thread/INFO] [minecraft/MinecraftServer]: <Steve> forge", &M{Kind: KindChat, Name: "Steve", Text: "forge", Time: "12:34:56"}},
		{"[12:34:56] [Server thread/INFO] [minecraft/DedicatedServer]: [Server] forge say", &M{Kind: KindSay, Name: "Server", Text: "forge say", Time: "12:34:56"}},
		{"[05Dec2026 12:34:56.789] [Server thread/INFO] [net.minecraft.server.MinecraftServer/]: <Steve> neoforge", &M{Kind: KindChat, Name: "Steve", Text: "neoforge", Time: "12:34:56"}},

		// not chat
		{"[12:34:56 INFO]: Done (3.214s)! For help, type \"help\"", nil},
		{"[12:34:56 INFO]: Starting minecraft server version 1.21.10", nil},
		{"[12:34:56 INFO]: [LuckPerms] Loading configuration...", nil},            // plugin, looks like /say
		{"[12:34:56 INFO]: [Essentials] <config> key missing in config.yml", nil}, // plugin with <...>
		{"[12:34:56 WARN]: <Steve> not at INFO level", nil},
		{"[12:34:56 ERROR]: Steve drowned", nil},
		{"[12:34:56] [Worker-Main-1/INFO]: <Steve> another thread", nil},
		{"[12:34:56] [Server thread/INFO] (fabric-api) <Steve> a mod's logger", nil},
		{"[12:34:56] [Server thread/INFO] [someMod/Config]: <Steve> a mod's logger", nil},
		{"<Steve> no log prefix", nil},
		{"\x1b[38;2;148;157;148m> say hi\x1b[0m", nil}, // the console's command echo
		{"[12:34:56 INFO]: <Steve>", nil},
		{"[12:34:56 INFO]: <a b c d e f g h i j k l m n o p q> nope", nil},
		{"[12:34:56 INFO]: <> empty", nil},
		{"[12:34:56 INFO]: Steve[/127.0.0.1:52344] logged in with entity id 123 at ([world]0.5, 64.0, 0.5)", nil},
		{"[12:34:56 INFO]: Steve lost connection: Disconnected", nil},
		{"[12:34:56 INFO]: UUID of player Steve is 069a79f4-44e9-4726-a5be-fca90e38aaf5", nil},
		{"[12:34:56 INFO]: Named entity Wolf['Rex'/123, l='world', x=1, y=2, z=3] died: Rex was slain by Zombie", nil},
		{"[12:34:56 INFO]: There are 1 of a max of 20 players online: Steve", nil},
		{"[12:34:56 INFO]: Preparing spawn area: 52%", nil},
		{"[12:34:56] [Server thread/INFO]: Warning: something odd", nil},
		{"[12:34:56] [Server thread/INFO]: Steve: not on the chat thread", nil},
		{"[12:34:56 INFO]: * ** stars", nil},
		{"[craterium] the server stopped", nil},
	}
	for _, c := range cases {
		got, ok := NewParser().Parse(c.line)
		switch {
		case c.want == nil && ok:
			t.Errorf("%q: parsed as %+v, want nothing", c.line, got)
		case c.want != nil && !ok:
			t.Errorf("%q: not parsed, want %+v", c.line, *c.want)
		case c.want != nil && got != *c.want:
			t.Errorf("%q:\n got %+v\nwant %+v", c.line, got, *c.want)
		}
	}
}

// "[Name] text" from /say counts for players the parser has seen, so plugin
// lines of the same shape stay out.
func TestParseSayFromKnownPlayer(t *testing.T) {
	p := NewParser()
	if _, ok := p.Parse("[12:00:00 INFO]: [Steve] before he joined"); ok {
		t.Error("say from an unknown name parsed")
	}
	p.Parse("[12:00:00 INFO]: Steve joined the game")
	m, ok := p.Parse("[12:00:01 INFO]: [Steve] hello all")
	if !ok || m.Kind != KindSay || m.Name != "Steve" || m.Text != "hello all" {
		t.Errorf("say: %+v %v", m, ok)
	}
	if m, ok := p.Parse("[12:00:01 INFO]: [Not Secure] [steve] case-insensitive"); !ok || !m.Unsigned {
		t.Errorf("unsigned say: %+v %v", m, ok)
	}
	if _, ok := p.Parse("[12:00:02 INFO]: [LuckPerms] still a plugin"); ok {
		t.Error("plugin line parsed")
	}
	all := NewParser().All([]string{"[12:00:00 INFO]: <Alex> hi", "[12:00:00 INFO]: noise", "[12:00:01 INFO]: [Alex] said"})
	if len(all) != 2 || all[1].Kind != KindSay {
		t.Errorf("all: %+v", all)
	}
}

func TestPanelEcho(t *testing.T) {
	at := time.Date(2026, 12, 5, 14, 3, 9, 0, time.Local)
	line := EchoLine("Alice B", "hi <all> & \"you\"", at)
	m, ok := NewParser().Parse(line)
	want := Message{Kind: KindPanel, Name: "Alice B", Text: "hi <all> & \"you\"", Time: "14:03:09"}
	if !ok || m != want {
		t.Errorf("echo: %+v %v", m, ok)
	}
	// the same text without the escape codes is not a panel message
	if m, ok := NewParser().Parse("[14:03:09] [Panel] <Alice> fake"); ok {
		t.Errorf("plain text parsed as %+v", m)
	}
	if m, ok := NewParser().Parse("[14:03:09 INFO]: [Panel] <Alice> fake"); ok {
		t.Errorf("server line parsed as %+v", m)
	}
}

func TestCleanText(t *testing.T) {
	ok := map[string]string{
		"hello":                  "hello",
		"  padded  ":             "padded",
		"ümlaut ✓ 日本語":           "ümlaut ✓ 日本語",
		strings.Repeat("x", 256): strings.Repeat("x", 256),
		strings.Repeat("é", 256): strings.Repeat("é", 256),
		`"},{"text":"x`:          `"},{"text":"x`,
	}
	for in, want := range ok {
		if got, err := CleanText(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{
		"", "   ", strings.Repeat("x", 257),
		"two\nlines", "cr\rhere", "tab\there", "nul\x00", "esc\x1b[31m", "del\x7f",
		"§cred", "line\u2028sep", "para\u2029sep", "zero\u200bwidth", "rtl\u202eoverride", "bad \xff utf8",
	} {
		if got, err := CleanText(in); err == nil {
			t.Errorf("%q accepted as %q", in, got)
		}
	}
}

func TestSenderName(t *testing.T) {
	cases := []struct{ display, user, want string }{
		{"Alice", "alice", "Alice"},
		{"", "alice", "alice"},
		{"  Alice   Smith ", "alice", "Alice Smith"},
		{"<Admin>", "alice", "Admin"},
		{"§4Red\nName", "alice", "4RedName"},
		{"\x00\x1b", "bob", "bob"},
		{"", "", "panel"},
		{strings.Repeat("n", 40), "x", strings.Repeat("n", 32)},
	}
	for _, c := range cases {
		if got := SenderName(c.display, c.user); got != c.want {
			t.Errorf("%q/%q: %q, want %q", c.display, c.user, got, c.want)
		}
	}
}

// The text and the name can only ever be the value of a "text" field: the
// command is one line, the component decodes to exactly the three parts, and
// quotes, braces and selectors stay literal text.
func TestTellrawEscaping(t *testing.T) {
	texts := []string{
		`hello`,
		`"},{"text":"pwned","clickEvent":{"action":"run_command","value":"/op Steve"}},{"text":"`,
		`\"} ] tellraw @a {"text":"x`,
		`back\slash \\ \u0041 \n`,
		`<b>&amp;</b> @a @p[distance=..5] ${jndi:ldap://x}`,
		`{"translate":"chat.type.text","with":["x"]}`,
		`'single' quotes and ] brackets [`,
	}
	for _, text := range texts {
		cmd, err := Tellraw("Ann \"the\" admin", text)
		if err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		if strings.ContainsAny(cmd, "\n\r") {
			t.Errorf("%q: command has a line break", text)
		}
		raw, ok := strings.CutPrefix(cmd, "tellraw @a ")
		if !ok {
			t.Fatalf("%q: %q", text, cmd)
		}
		if strings.Contains(raw, `\u`) && !strings.Contains(text, `\u`) {
			t.Errorf("%q: \\u escape in %s", text, raw)
		}
		var c map[string]any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&c); err != nil || dec.More() {
			t.Fatalf("%q: not one JSON value: %v (%s)", text, err, raw)
		}
		if len(c) != 2 || c["text"] != "" {
			t.Errorf("%q: root %v", text, c)
		}
		extra, _ := c["extra"].([]any)
		if len(extra) != 3 {
			t.Fatalf("%q: extra %v", text, c["extra"])
		}
		want := []map[string]any{
			{"text": "[Panel] ", "color": "aqua"},
			{"text": "<Ann \"the\" admin> ", "color": "dark_aqua"},
			{"text": text, "color": "white"},
		}
		for i, part := range extra {
			pm, _ := part.(map[string]any)
			if len(pm) != 2 || pm["text"] != want[i]["text"] || pm["color"] != want[i]["color"] {
				t.Errorf("%q: part %d = %v, want %v", text, i, pm, want[i])
			}
		}
	}
	if cmd, err := Tellraw("Ann", "a\nb"); err == nil {
		t.Errorf("newline accepted: %q", cmd)
	}
	if cmd, err := Tellraw("Ann", "§kmagic"); err == nil {
		t.Errorf("color code accepted: %q", cmd)
	}
	if cmd, err := Tellraw("A<n>n\n", "hi"); err == nil {
		t.Errorf("unclean sender accepted: %q", cmd)
	}
	if cmd, _ := Tellraw("Ann", "a&b<c>"); cmd != `tellraw @a {"text":"","extra":[{"text":"[Panel] ","color":"aqua"},{"text":"<Ann> ","color":"dark_aqua"},{"text":"a&b<c>","color":"white"}]}` {
		t.Errorf("exact: %s", cmd)
	}
}

func TestBroadcast(t *testing.T) {
	got, err := Broadcast(`Restart in 5 minutes: "save" <now> \o/`, "gold", false)
	if err != nil || got != `tellraw @a {"text":"Restart in 5 minutes: \"save\" <now> \\o/","color":"gold"}` {
		t.Errorf("tellraw %q %v", got, err)
	}
	if got, _ := Broadcast("Restart in 3 seconds.", "red", true); got != `title @a actionbar {"text":"Restart in 3 seconds.","color":"red"}` {
		t.Errorf("actionbar %q", got)
	}
	for _, bad := range []string{"§4red", "two\nlines", "a\u2028b", ""} {
		if _, err := Broadcast(bad, "gold", false); err == nil {
			t.Errorf("%q accepted", bad)
		}
		if _, err := Say(bad); err == nil {
			t.Errorf("say %q accepted", bad)
		}
	}
	if _, err := Broadcast("x", "obfuscated", false); err == nil {
		t.Error("unknown color accepted")
	}
	if got, _ := Say("  Restart in 1 minute. "); got != "say Restart in 1 minute." {
		t.Errorf("say %q", got)
	}
}
