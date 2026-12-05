package panelsrc

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/pkg/configedit"
	"github.com/Craterium/Craterium/pkg/fileops"
)

// opConsole is gameproxy.OpConsole for a server: ops.json and server.properties
// from its folder, the console from its node's runtime.
type opConsole struct {
	rt nodes.Runtime
	id string
}

func (c opConsole) read(ctx context.Context, path string) (string, bool) {
	var tf fileops.TextFile
	if err := c.rt.FileOp(ctx, c.id, fileops.OpRead, fileops.PathParams{Path: path}, &tf); err != nil {
		return "", false
	}
	return tf.Content, true
}

func (c opConsole) Op(ctx context.Context, name string) ([16]byte, bool) {
	var none [16]byte
	// an offline-mode server cannot tell who a player is, so neither can the
	// limbo's check be tied to its ops (offline UUIDs are just name hashes)
	props, ok := c.read(ctx, "server.properties")
	if !ok {
		return none, false
	}
	for _, e := range configedit.ParseProperties([]byte(props)) {
		if e.Key == "online-mode" && strings.EqualFold(strings.TrimSpace(e.Value), "false") {
			return none, false
		}
	}
	raw, ok := c.read(ctx, "ops.json")
	if !ok {
		return none, false
	}
	return opUUID(raw, name)
}

// opUUID finds name among the level-4 entries of ops.json.
func opUUID(raw, name string) ([16]byte, bool) {
	var none [16]byte
	var ops []struct {
		UUID  string `json:"uuid"`
		Name  string `json:"name"`
		Level int    `json:"level"`
	}
	if json.Unmarshal([]byte(raw), &ops) != nil {
		return none, false
	}
	for _, o := range ops {
		if !strings.EqualFold(o.Name, name) || o.Level < 4 {
			continue
		}
		b, err := hex.DecodeString(strings.ReplaceAll(o.UUID, "-", ""))
		if err != nil || len(b) != 16 {
			return none, false
		}
		var u [16]byte
		copy(u[:], b)
		return u, true
	}
	return none, false
}

func (c opConsole) Follow() ([]string, <-chan string, func()) {
	snap, events, cancel := c.rt.Subscribe(c.id)
	out := make(chan string, 256)
	done := make(chan struct{})
	go func() {
		defer close(out)
		for {
			select {
			case ev, ok := <-events:
				if !ok {
					return
				}
				if ev.Type != "line" {
					continue
				}
				select {
				case out <- ev.Line:
				default: // the limbo is behind; it skips lines anyway
				}
			case <-done:
				return
			}
		}
	}()
	stopped := false
	return snap.History, out, func() {
		if !stopped {
			stopped = true
			close(done)
			cancel()
		}
	}
}
