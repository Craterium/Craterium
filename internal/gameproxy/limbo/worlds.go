package limbo

import (
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"sync"

	"github.com/Craterium/Craterium/internal/gameproxy"
)

// World presets (gameproxy.Target.LimboWorld): where players wait.
const (
	WorldVoid   = "void"   // high above an empty world, as a spectator
	WorldRoom   = "room"   // in a small built room (roomStructure)
	WorldCustom = "custom" // in the structure uploaded for the server
)

// StructurePath is where the panel keeps a server's custom limbo structure.
func StructurePath(dataDir, serverID string) string {
	return filepath.Join(dataDir, "limbo-worlds", serverID+".nbt")
}

// builtWorld is the packets that put a structure around the player, built
// once per (structure, protocol).
type builtWorld struct {
	frames  [][]byte // [varint id][payload]: center, batch start, chunks, batch end
	x, y, z float64  // where the player stands
}

var (
	worldsMu sync.Mutex
	// keyed by source and protocol; nil: this source cannot be built for the
	// protocol (the void world is used)
	worlds = map[string]*builtWorld{}
	// parsed custom structures by source
	structures = map[string]*Structure{}
)

// maxCachedWorlds bounds the cache; past it, it starts over.
const maxCachedWorlds = 256

// worldFor returns the server's room or custom world for the protocol, or nil
// for the void (the preset, or any problem with the structure).
func worldFor(protocol int32, ids IDs, t gameproxy.Target) *builtWorld {
	var key string
	switch t.LimboWorld {
	case WorldRoom:
		key = WorldRoom
	case WorldCustom:
		if t.LimboStructure == "" {
			return nil
		}
		fi, err := os.Stat(t.LimboStructure)
		if err != nil {
			return nil
		}
		// a new upload changes the size or the time, and with it the key
		key = fmt.Sprintf("%s:%s:%d:%d", WorldCustom, t.LimboStructure, fi.Size(), fi.ModTime().UnixNano())
	default:
		return nil
	}
	if !worldsSupported(protocol) {
		return nil
	}
	worldsMu.Lock()
	defer worldsMu.Unlock()
	wkey := fmt.Sprintf("%d/%s", protocol, key)
	if w, ok := worlds[wkey]; ok {
		return w
	}
	if len(worlds) >= maxCachedWorlds {
		worlds = map[string]*builtWorld{}
		structures = map[string]*Structure{}
	}
	s, ok := structures[key]
	if !ok {
		if t.LimboWorld == WorldRoom {
			s = roomStructure()
		} else if data, err := os.ReadFile(t.LimboStructure); err == nil {
			s, _ = ParseStructure(data)
		}
		structures[key] = s
	}
	var w *builtWorld
	if s != nil {
		w, _ = buildWorld(protocol, ids, s)
	}
	worlds[wkey] = w
	return w
}

// worldsSupported reports whether the room and custom worlds are served to
// the protocol (the void world otherwise). Every protocol with block states
// and chunk packet ids; the chunk layouts of each are checked against the
// vanilla server's in the tests.
func worldsSupported(protocol int32) bool {
	ids, ok := protocols[protocol]
	if !ok || ids.PlayChunk <= 0 || ids.Height <= 0 || !hasWorld(protocol) {
		return false
	}
	_, err := blocksFor(protocol)
	return err == nil
}

// buildWorld places the structure near the bottom of the overworld and
// encodes the chunks around it.
func buildWorld(protocol int32, ids IDs, s *Structure) (*builtWorld, error) {
	table, err := blocksFor(protocol)
	if err != nil {
		return nil, err
	}
	stone, ok := table.state("minecraft:stone", nil)
	if !ok {
		return nil, fmt.Errorf("protocol %d has no stone", protocol)
	}
	air, _ := table.state("minecraft:air", nil)
	p := &placed{s: s, minY: int(ids.MinY), height: int(ids.Height)}
	if s.SizeY+16 > p.height {
		return nil, fmt.Errorf("the structure is too tall")
	}
	for _, b := range s.Palette {
		id, ok := table.state(b.Name, b.Props)
		switch {
		case isAir(b.Name):
			id = air
		case !ok:
			id = stone // a block this release does not have
		}
		p.states = append(p.states, id)
		p.air = append(p.air, isAir(b.Name))
		p.fluid = append(p.fluid, hasFluid(b))
	}

	// the structure's chunks are centred on chunk 0; it stands one section
	// above the bottom of the world (low: few light sections to send)
	place := func(size int) int {
		n := (size + 15) / 16
		return -(n/2)*16 + (n*16-size)/2
	}
	p.ox, p.oz = place(s.SizeX), place(s.SizeZ)
	p.oy = p.minY + 16
	sx, sy, sz := s.spawn()
	wx, wy, wz := p.ox+sx, p.oy+sy, p.oz+sz
	if wy+2 >= p.minY+p.height {
		return nil, fmt.Errorf("no place to stand")
	}
	w := &builtWorld{x: float64(wx) + 0.5, y: float64(wy), z: float64(wz) + 0.5}

	cx0, cx1 := floorDiv(p.ox, 16)-1, floorDiv(p.ox+s.SizeX-1, 16)+1
	cz0, cz1 := floorDiv(p.oz, 16)-1, floorDiv(p.oz+s.SizeZ-1, 16)+1
	frame := func(id int32, payload []byte) []byte {
		return append(gameproxy.AppendVarInt(nil, id), payload...)
	}
	w.frames = append(w.frames,
		frame(ids.PlayChunkCenter, gameproxy.AppendVarInt(gameproxy.AppendVarInt(nil, int32(floorDiv(wx, 16))), int32(floorDiv(wz, 16)))),
		frame(ids.PlayBatchStart, nil))
	direct := bits.Len(uint(table.states - 1))
	n := 0
	for cx := cx0; cx <= cx1; cx++ {
		for cz := cz0; cz <= cz1; cz++ {
			c, err := p.chunkPayload(protocol, cx, cz, ids.Plains, direct)
			if err != nil {
				return nil, err
			}
			w.frames = append(w.frames, frame(ids.PlayChunk, c))
			n++
		}
	}
	w.frames = append(w.frames, frame(ids.PlayBatchEnd, gameproxy.AppendVarInt(nil, int32(n))))
	return w, nil
}

func floorDiv(a, b int) int {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}
