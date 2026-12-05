package limbo

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy"
)

// The void world: the player enters an empty overworld as a spectator high
// above the build limit (the client then needs no chunks: it stops waiting
// for terrain when the player is a spectator or outside the build height),
// sees a title and an action bar with the progress, and is transferred.
//
// The configuration phase replays what the release's vanilla server sent
// (recorded by tools/limbogen). The play packets below are written by hand,
// so each protocol's layout has to be checked before it is enabled here; newer
// protocols get the waiting room.

// maxVerifiedWorld is the newest protocol whose play-packet layouts were checked
// (26.3, against the unobfuscated server jar).
var maxVerifiedWorld int32 = 777

//go:embed data/*.bin.gz
var recordings embed.FS

var (
	framesMu    sync.Mutex
	framesCache = map[int32][][]byte{}
)

// configFrames returns the recorded configuration packets ([varint id][payload]).
func configFrames(protocol int32) ([][]byte, error) {
	framesMu.Lock()
	defer framesMu.Unlock()
	if f, ok := framesCache[protocol]; ok {
		return f, nil
	}
	raw, err := recordings.ReadFile(fmt.Sprintf("data/%d.bin.gz", protocol))
	if err != nil {
		return nil, err
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	all, err := io.ReadAll(zr)
	if err != nil {
		return nil, err
	}
	var frames [][]byte
	r := bytes.NewReader(all)
	for r.Len() > 0 {
		n, err := gameproxy.ReadVarInt(r)
		if err != nil || n <= 0 || int(n) > r.Len() {
			return nil, fmt.Errorf("recording %d is damaged", protocol)
		}
		f := make([]byte, n)
		r.Read(f)
		frames = append(frames, f)
	}
	framesCache[protocol] = frames
	return frames, nil
}

// hasWorld reports whether the void world can serve this protocol.
func hasWorld(protocol int32) bool {
	if protocol < 766 || protocol > maxVerifiedWorld {
		return false
	}
	_, err := recordings.Open(fmt.Sprintf("data/%d.bin.gz", protocol))
	return err == nil
}

// enterWorld finishes the configuration phase with the recorded registries and
// spawns the player: in the void as a spectator, or with world (room and
// custom) standing in it in adventure mode. It returns once the client is in
// the play phase.
func enterWorld(w *writer, br *bufio.Reader, protocol int32, ids IDs, world *builtWorld) error {
	frames, err := configFrames(protocol)
	if err != nil {
		return err
	}
	for _, f := range frames {
		w.raw(f)
	}
	w.send(ids.Finish, nil)
	if w.err != nil {
		return w.err
	}
	for {
		p, err := gameproxy.ReadPacket(br, gameproxy.MaxPacket)
		if err != nil {
			return err
		}
		switch p.ID {
		case ids.FinishAck:
			if world != nil {
				// the vanilla server's order: position, chunk loading start, chunks
				w.send(ids.PlayLogin, loginPayload(protocol, ids.Overworld, gameModeAdventure))
				w.send(ids.PlayPosition, positionPayload(protocol, world.x, world.y, world.z))
				w.send(ids.PlayGameEvent, gameEvent(13, 0))
				for _, f := range world.frames {
					w.raw(f)
				}
				return w.err
			}
			w.send(ids.PlayLogin, loginPayload(protocol, ids.Overworld, gameModeSpectator))
			// "level chunks load start": the client checks the player's position from now on
			w.send(ids.PlayGameEvent, gameEvent(13, 0))
			w.send(ids.PlayPosition, positionPayload(protocol, 0.5, 400, 0.5))
			return w.err
		case ids.KeepAliveAck, ids.Pong:
		default:
			// client_information, brand, known packs answer: not needed
		}
	}
}

func gameEvent(event byte, value float32) []byte {
	return binary.BigEndian.AppendUint32([]byte{event}, math.Float32bits(value))
}

const (
	gameModeAdventure = 2
	gameModeSpectator = 3
)

func loginPayload(protocol int32, overworld int32, gameMode byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, 1) // entity id
	b = append(b, 0)                           // not hardcore
	b = gameproxy.AppendVarInt(b, 1)
	b = gameproxy.AppendString(b, "minecraft:overworld")
	b = gameproxy.AppendVarInt(b, 1) // max players
	b = gameproxy.AppendVarInt(b, 2) // view distance
	b = gameproxy.AppendVarInt(b, 2) // simulation distance
	b = append(b, 0, 1, 0)           // reduced debug info, respawn screen, limited crafting
	// spawn info
	b = gameproxy.AppendVarInt(b, overworld) // dimension type: registry index
	b = gameproxy.AppendString(b, "minecraft:overworld")
	b = binary.BigEndian.AppendUint64(b, 0) // hashed seed
	if protocol >= 777 {
		b = gameproxy.AppendVarInt(b, int32(gameMode))
		b = gameproxy.AppendVarInt(b, 0) // no previous game mode (optional: 0 = none)
	} else {
		b = append(b, gameMode, 0xFF) // previous -1
	}
	b = append(b, 0, 1, 0)           // not debug, flat, no death location
	b = gameproxy.AppendVarInt(b, 0) // portal cooldown
	if protocol >= 768 {
		b = gameproxy.AppendVarInt(b, 63) // sea level
	}
	if protocol >= 776 {
		// online mode: the limbo does not authenticate (the real server does after
		// the transfer); true would only make the client fetch a chat signing key
		b = append(b, 0)
	}
	return append(b, 0) // secure chat not enforced
}

func positionPayload(protocol int32, x, y, z float64) []byte {
	f64 := func(b []byte, v float64) []byte { return binary.BigEndian.AppendUint64(b, math.Float64bits(v)) }
	f32 := func(b []byte, v float32) []byte { return binary.BigEndian.AppendUint32(b, math.Float32bits(v)) }
	var b []byte
	if protocol < 768 {
		b = f64(f64(f64(b, x), y), z)
		b = f32(f32(b, 0), 0)
		b = append(b, 0)                    // absolute
		return gameproxy.AppendVarInt(b, 1) // teleport id
	}
	b = gameproxy.AppendVarInt(b, 1)
	b = f64(f64(f64(b, x), y), z)
	b = f64(f64(f64(b, 0), 0), 0) // no movement
	b = f32(f32(b, 0), 0)
	return binary.BigEndian.AppendUint32(b, 0) // absolute
}

// worldLoop shows the title and keeps the action bar current until the server
// is ready, then transfers the player.
func worldLoop(w *writer, gone <-chan struct{}, ready <-chan error, done <-chan struct{}, hs gameproxy.Handshake, t gameproxy.Target, ids IDs, cons *console) {
	start := time.Now()
	w.send(ids.PlayTitleTimes, binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, 10), 20*60*10), 10))
	w.send(ids.PlaySubtitle, nbtComponent("Hang on, this takes a moment", "gray"))
	w.send(ids.PlayTitle, nbtComponent("Starting "+t.Name, "gold"))
	if t.Watermark {
		// tab list: the server's name above, the watermark below
		w.send(ids.PlayTabList, append(nbtComponent(t.Name, "gold"), nbtComponent(Watermark, "dark_gray")...))
	}
	bar := func() {
		s := int(time.Since(start).Seconds())
		w.send(ids.PlayActionBar, nbtComponent(fmt.Sprintf("Server starting · %d s · you join automatically", s), "yellow"))
	}
	bar()
	if cons != nil && ids.PlaySystemChat < 0 {
		cons = nil
	}
	if cons != nil {
		w.send(ids.PlaySystemChat, chat("Live console of "+t.Name+" (you are an op; turn this off in the panel under Sleep)", "gold"))
		for _, l := range cons.recent {
			w.send(ids.PlaySystemChat, chat(l, lineColor(l)))
		}
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	keep := time.NewTicker(keepAliveEvery)
	defer keep.Stop()
	limit := time.NewTimer(MaxWait)
	defer limit.Stop()
	for w.err == nil {
		select {
		case err := <-ready:
			if err != nil {
				w.send(ids.PlayDisconnect, nbtText(t.Name+" could not start: "+err.Error()))
				return
			}
			w.send(ids.PlayActionBar, nbtComponent("Ready, joining…", "green"))
			w.send(ids.PlayTransfer, transferPayload(gameproxy.RouteHost(hs.Host), hs.Port))
			select {
			case <-gone:
			case <-time.After(5 * time.Second):
			}
			return
		case <-tick.C:
			bar()
			if cons != nil {
				if note := cons.tick(); note != "" {
					w.send(ids.PlaySystemChat, chat(note, "dark_gray"))
				}
			}
		case l, ok := <-consoleLines(cons):
			if !ok {
				cons.lines = nil
			} else if l = cleanLine(l); l != "" && cons.take() {
				w.send(ids.PlaySystemChat, chat(l, lineColor(l)))
			}
		case <-keep.C:
			w.send(ids.PlayKeepAlive, binary.BigEndian.AppendUint64(nil, uint64(time.Now().UnixMilli())))
		case <-limit.C:
			w.send(ids.PlayDisconnect, nbtText(t.Name+" is taking too long to start.\nTry again in a minute."))
			return
		case <-gone:
			return
		case <-done:
			return
		}
	}
}

func nbtComponent(text, color string) []byte {
	return nbtCompound{{"text", nbtString(text)}, {"color", nbtString(color)}}.root()
}
