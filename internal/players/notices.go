package players

import (
	"context"
	"strings"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/configedit"
)

// Notice is a short warning about how open a server is, shown on its page.
type Notice struct {
	ID    string `json:"id"`    // stable, for dismissing
	Level string `json:"level"` // warning or info
	Text  string `json:"text"`
	// Fix is a players change that resolves it ("whitelist.on"), or "".
	Fix string `json:"fix,omitempty"`
}

// minRconPassword is the shortest RCON password not warned about. RCON
// gives the full console to whoever reaches its port.
const minRconPassword = 12

// Notices reads server.properties (and the proxy settings for the UUID mode)
// and returns what deserves a warning. Proxies and servers without the file
// (not installed yet) have none.
func (s *Service) Notices(ctx context.Context, v *store.Server) ([]Notice, error) {
	out := []Notice{}
	if v.Kind == "proxy" {
		return out, nil
	}
	rt, err := s.runtime(v)
	if err != nil {
		return nil, err
	}
	f, err := readFile(ctx, rt, v.ID, FileProperties)
	if err != nil || !f.exists {
		return out, err
	}
	props := parseProperties(f.content)
	mode := uuidMode(ctx, rt, v.ID, props)
	return notices(props, mode, f.content), nil
}

func notices(props Properties, mode, content string) []Notice {
	out := []Notice{}
	// behind Velocity or BungeeCord the proxy decides who gets in
	if mode == ModeOffline {
		out = append(out, Notice{ID: "offline-mode", Level: "warning",
			Text: "Offline mode: Mojang does not check accounts, so anyone can join under any name, including an operator's."})
	}
	if !props.Whitelist && mode != ModeProxy {
		out = append(out, Notice{ID: "whitelist-off", Level: "warning", Fix: "whitelist.on",
			Text: "The whitelist is off: anyone who knows the address can join."})
	}
	rcon, pass := false, ""
	for _, e := range configedit.ParseProperties([]byte(content)) {
		switch e.Key {
		case "enable-rcon":
			rcon = strings.EqualFold(strings.TrimSpace(e.Value), "true")
		case "rcon.password":
			pass = strings.TrimSpace(e.Value)
		}
	}
	if rcon && len(pass) < minRconPassword {
		out = append(out, Notice{ID: "rcon-weak", Level: "warning",
			Text: "RCON is on with a short or empty password. Whoever reaches its port gets the full console; use a long random password or turn it off."})
	}
	return out
}
