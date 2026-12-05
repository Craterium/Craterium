package panelsrc

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/pkg/configedit"
	"github.com/Craterium/Craterium/pkg/fileops"
)

// access is gameproxy.Access for a server: its whitelist settings and lists,
// read from the server's folder on its node.
type access struct {
	rt nodes.Runtime
	id string
}

// read returns a file's content; exists is false (and err nil) when it is not there.
func (a access) read(ctx context.Context, path string) (content string, exists bool, err error) {
	var tf fileops.TextFile
	err = a.rt.FileOp(ctx, a.id, fileops.OpRead, fileops.PathParams{Path: path}, &tf)
	var fe *fileops.Error
	if errors.As(err, &fe) && fe.Code == fileops.CodeNotFound {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return tf.Content, true, nil
}

func (a access) Whitelist(ctx context.Context) (on, onlineMode bool, err error) {
	props, ok, err := a.read(ctx, "server.properties")
	if err != nil || !ok {
		// no server.properties: the server never ran, and its default has no whitelist
		return false, true, err
	}
	onlineMode = true
	for _, e := range configedit.ParseProperties([]byte(props)) {
		v := strings.TrimSpace(e.Value)
		switch e.Key {
		case "white-list":
			on = strings.EqualFold(v, "true")
		case "online-mode":
			onlineMode = !strings.EqualFold(v, "false")
		}
	}
	return on, onlineMode, nil
}

func (a access) Allowed(ctx context.Context, name string, uuid [16]byte, bedrock bool) (bool, error) {
	names := []string{name}
	if bedrock {
		// Floodgate gives Bedrock players a prefix and replaces spaces; the
		// whitelist holds that name (the plain one too, in case Geyser sent it prefixed)
		names = append(names, a.floodgatePrefix(ctx)+strings.ReplaceAll(name, " ", "_"))
	}
	// operators may join without being on the whitelist, as on the server itself
	for _, file := range []string{"whitelist.json", "ops.json"} {
		raw, ok, err := a.read(ctx, file)
		if err != nil {
			return false, err
		}
		if ok && listed(raw, names, uuid) {
			return true, nil
		}
	}
	return false, nil
}

// listed reports whether a whitelist.json or ops.json names the player: by
// UUID when it is known (verified with Mojang), otherwise by name.
func listed(raw string, names []string, uuid [16]byte) bool {
	var list []struct {
		UUID string `json:"uuid"`
		Name string `json:"name"`
	}
	if json.Unmarshal([]byte(raw), &list) != nil {
		return false
	}
	known := uuid != [16]byte{}
	for _, e := range list {
		if known {
			if b, err := hex.DecodeString(strings.ReplaceAll(e.UUID, "-", "")); err == nil && len(b) == 16 && [16]byte(b) == uuid {
				return true
			}
			continue
		}
		for _, n := range names {
			if n != "" && strings.EqualFold(e.Name, n) {
				return true
			}
		}
	}
	return false
}

var prefixRe = regexp.MustCompile(`(?m)^username-prefix:\s*(?:"([^"]*)"|'([^']*)'|(\S*))\s*(?:#.*)?$`)

// floodgatePrefix reads Floodgate's username-prefix ("." when unset).
func (a access) floodgatePrefix(ctx context.Context) string {
	for _, p := range []string{"plugins/floodgate/config.yml", "config/floodgate/config.yml"} {
		raw, ok, err := a.read(ctx, p)
		if err != nil || !ok {
			continue
		}
		if m := prefixRe.FindStringSubmatch(raw); m != nil {
			return m[1] + m[2] + m[3]
		}
		return "."
	}
	return "."
}
