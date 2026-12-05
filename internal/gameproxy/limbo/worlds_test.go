package limbo

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"math"
	"math/rand"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/gameproxy"
)

// worldChunks decodes the chunks of a built world, by position.
func worldChunks(t *testing.T, proto int32, w *builtWorld) map[[2]int32]*decodedChunk {
	t.Helper()
	ids := protocols[proto]
	out := map[[2]int32]*decodedChunk{}
	var center [2]int32
	for i, f := range w.frames {
		r := &chunkReader{b: f}
		id, _ := r.varint()
		payload := f[r.i:]
		switch {
		case i == 0:
			if id != int(ids.PlayChunkCenter) {
				t.Fatalf("%d: first packet 0x%02X, want the chunk center", proto, id)
			}
			cr := &chunkReader{b: payload}
			x, _ := cr.varint()
			z, _ := cr.varint()
			center = [2]int32{int32(x), int32(z)}
		case i == 1:
			if id != int(ids.PlayBatchStart) || len(payload) != 0 {
				t.Fatalf("%d: second packet 0x%02X % x, want the batch start", proto, id, payload)
			}
		case i == len(w.frames)-1:
			cr := &chunkReader{b: payload}
			n, _ := cr.varint()
			if id != int(ids.PlayBatchEnd) || n != len(out) || cr.i != len(payload) {
				t.Fatalf("%d: last packet 0x%02X with %d chunks, want the batch end with %d", proto, id, n, len(out))
			}
		default:
			if id != int(ids.PlayChunk) {
				t.Fatalf("%d: packet %d is 0x%02X, want a chunk", proto, i, id)
			}
			c, err := decodeChunk(proto, int(ids.Height), payload)
			if err != nil {
				t.Fatalf("%d: chunk %d: %v", proto, i, err)
			}
			out[[2]int32{c.x, c.z}] = c
		}
	}
	if out[center] == nil {
		t.Fatalf("%d: no chunk at the center %v", proto, center)
	}
	if want := [2]int32{int32(math.Floor(w.x)) >> 4, int32(math.Floor(w.z)) >> 4}; center != want {
		t.Fatalf("%d: center %v, the player is in %v", proto, center, want)
	}
	// every chunk the client draws needs its neighbours: the structure's
	// chunks have a ring of empty ones around them
	for p, c := range out {
		has := false
		for _, s := range c.sections {
			has = has || s.blocks > 0
		}
		if !has {
			continue
		}
		for dx := int32(-1); dx <= 1; dx++ {
			for dz := int32(-1); dz <= 1; dz++ {
				if out[[2]int32{p[0] + dx, p[1] + dz}] == nil {
					t.Fatalf("%d: chunk %v has blocks but no neighbour at %+d,%+d", proto, p, dx, dz)
				}
			}
		}
	}
	return out
}

// blockAt reads a world position from decoded chunks.
func blockAt(proto int32, chunks map[[2]int32]*decodedChunk, x, y, z int) int64 {
	c := chunks[[2]int32{int32(x >> 4), int32(z >> 4)}]
	if c == nil {
		return -1
	}
	sy := (y - int(protocols[proto].MinY)) >> 4
	return c.sections[sy].states[((y&15)*16+(z&15))*16+(x&15)]
}

func stateOf(t *testing.T, proto int32, name string, props map[string]string) int64 {
	t.Helper()
	table, err := blocksFor(proto)
	if err != nil {
		t.Fatal(err)
	}
	id, ok := table.state(name, props)
	if !ok {
		t.Fatalf("%d: no %s", proto, name)
	}
	return int64(id)
}

func TestRoomWorld(t *testing.T) {
	for _, proto := range sortedProtocols() {
		if !worldsSupported(proto) {
			t.Errorf("%d: no room world", proto)
			continue
		}
		ids := protocols[proto]
		w, err := buildWorld(proto, ids, roomStructure())
		if err != nil {
			t.Fatalf("%d: %v", proto, err)
		}
		chunks := worldChunks(t, proto, w)
		// the 11×11 room fits in one chunk: it and the eight around it
		if len(chunks) != 9 {
			t.Errorf("%d: %d chunks, want 9", proto, len(chunks))
		}
		x, y, z := int(math.Floor(w.x)), int(w.y), int(math.Floor(w.z))
		if w.y != math.Floor(w.y) {
			t.Fatalf("%d: the player stands at y %v, not on a block", proto, w.y)
		}
		air := stateOf(t, proto, "minecraft:air", nil)
		if got, want := blockAt(proto, chunks, x, y-1, z), stateOf(t, proto, "minecraft:oak_planks", nil); got != want {
			t.Errorf("%d: under the player is %d, want oak planks %d", proto, got, want)
		}
		if blockAt(proto, chunks, x, y, z) != air || blockAt(proto, chunks, x, y+1, z) != air {
			t.Errorf("%d: the player's feet or head are in a block", proto)
		}
		if got, want := blockAt(proto, chunks, x, y+3, z), stateOf(t, proto, "minecraft:lantern", map[string]string{"hanging": "true"}); got != want {
			t.Errorf("%d: the lamp above the player is %d, want a hanging lantern %d", proto, got, want)
		}
		if got, want := blockAt(proto, chunks, x-5, y+1, z), stateOf(t, proto, "minecraft:glass", nil); got != want {
			t.Errorf("%d: the west window is %d, want glass %d", proto, got, want)
		}
		// the room is near the bottom of the world: few sections, few light arrays
		if y-1 != int(ids.MinY)+16 {
			t.Errorf("%d: the floor is at y %d", proto, y-1)
		}
		vanilla, err := decodeChunk(proto, int(ids.Height), vanillaChunk(t, proto))
		if err != nil {
			t.Fatal(err)
		}
		total := 0
		for p, c := range chunks {
			solid := 0
			for i, s := range c.sections {
				n := 0
				for _, v := range s.states {
					if v != air {
						n++
					}
				}
				if n != s.blocks {
					t.Errorf("%d: chunk %v section %d counts %d blocks, has %d", proto, p, i, s.blocks, n)
				}
				if s.fluids != 0 {
					t.Errorf("%d: %d fluids in a dry room", proto, s.fluids)
				}
				solid += n
			}
			total += solid
			// the same heightmaps as the vanilla server's (at least the ones it sends)
			for k := range vanilla.heightmaps {
				if _, ok := c.heightmaps[k]; !ok && k != "type 5" || len(c.heightmaps[k]) != len(vanilla.heightmaps[k]) {
					t.Errorf("%d: heightmap %s has %d longs, vanilla %d", proto, k, len(c.heightmaps[k]), len(vanilla.heightmaps[k]))
				}
			}
			// sky light from below the world to one section above the room
			if c.masks[0] != 0b1111 || c.masks[3] != 0b1111 || c.masks[1] != 0 || c.masks[2] != 0 {
				t.Errorf("%d: light masks %b %b %b %b", proto, c.masks[0], c.masks[1], c.masks[2], c.masks[3])
			}
			for _, a := range c.skyArrays {
				if !bytes.Equal(a, bytes.Repeat([]byte{0xFF}, 2048)) {
					t.Fatalf("%d: sky light is not full", proto)
				}
			}
		}
		// floor and ceiling 121 each, walls 40 per layer × 4, 4 shelves, 3 lanterns
		if want := 121*2 + 40*4 + 4 + 3; total != want {
			t.Errorf("%d: %d blocks, want %d", proto, total, want)
		}
		size := 0
		for _, f := range w.frames {
			size += len(f)
		}
		if proto == 777 {
			t.Logf("room world: %d packets, %d bytes", len(w.frames), size)
		}
	}
}

func TestHeightmapValues(t *testing.T) {
	proto := int32(774)
	w, err := buildWorld(proto, protocols[proto], roomStructure())
	if err != nil {
		t.Fatal(err)
	}
	chunks := worldChunks(t, proto, w)
	x, z := int(math.Floor(w.x)), int(math.Floor(w.z))
	c := chunks[[2]int32{int32(x >> 4), int32(z >> 4)}]
	hm := c.heightmaps["type 4"]
	i := (z&15)*16 + (x & 15)
	got := hm[i/7] >> (9 * (i % 7)) & 511
	// the ceiling's top: the floor at minY+16, the ceiling 5 above
	if want := int64(16 + 5 + 1); got != want {
		t.Errorf("motion blocking height %d, want %d", got, want)
	}
	if c2 := chunks[[2]int32{int32(x>>4) + 1, int32(z >> 4)}]; c2.heightmaps["type 4"][0] != 0 {
		t.Errorf("an empty chunk has heights")
	}
}

// ---- structure files ----

// test-only NBT tags for writing files
type (
	nbtIntList []int32
	nbtShort   int16
	nbtBytes   []byte
)

func (nbtIntList) id() byte { return 9 }
func (l nbtIntList) put(b []byte) []byte {
	b = append(b, 3)
	b = binary.BigEndian.AppendUint32(b, uint32(len(l)))
	for _, v := range l {
		b = binary.BigEndian.AppendUint32(b, uint32(v))
	}
	return b
}
func (nbtShort) id() byte              { return 2 }
func (v nbtShort) put(b []byte) []byte { return binary.BigEndian.AppendUint16(b, uint16(v)) }
func (nbtBytes) id() byte              { return 7 }
func (v nbtBytes) put(b []byte) []byte {
	return append(binary.BigEndian.AppendUint32(b, uint32(len(v))), v...)
}

func nbtFile(t *testing.T, root nbtCompound, name string) []byte {
	t.Helper()
	b := putMUTF8([]byte{10}, name)
	b = root.put(b)
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(b)
	zw.Close()
	return buf.Bytes()
}

// platform is a 5×3×5 structure file: a stone floor, an oak stair, a block
// from the future and a torch.
func platform(t *testing.T) []byte {
	pal := nbtList{
		{{"Name", nbtString("minecraft:stone")}},
		{{"Name", nbtString("minecraft:oak_stairs")}, {"Properties", nbtCompound{{"facing", nbtString("east")}, {"half", nbtString("top")}}}},
		{{"Name", nbtString("minecraft:block_from_the_future")}},
		{{"Name", nbtString("minecraft:air")}},
		{{"Name", nbtString("torch")}},
	}
	var blocks nbtList
	for x := int32(0); x < 5; x++ {
		for z := int32(0); z < 5; z++ {
			blocks = append(blocks, nbtCompound{{"state", nbtInt(0)}, {"pos", nbtIntList{x, 0, z}}})
			blocks = append(blocks, nbtCompound{{"state", nbtInt(3)}, {"pos", nbtIntList{x, 1, z}}})
		}
	}
	blocks = append(blocks,
		nbtCompound{{"state", nbtInt(1)}, {"pos", nbtIntList{0, 1, 0}}},
		nbtCompound{{"state", nbtInt(2)}, {"pos", nbtIntList{4, 1, 4}}},
		nbtCompound{{"state", nbtInt(4)}, {"pos", nbtIntList{2, 1, 2}}, {"nbt", nbtCompound{{"id", nbtString("ignored")}}}},
	)
	return nbtFile(t, nbtCompound{
		{"DataVersion", nbtInt(3953)},
		{"size", nbtIntList{5, 3, 5}},
		{"palette", pal},
		{"blocks", blocks},
		{"entities", nbtList(nil)},
	}, "")
}

func TestParseStructureTemplate(t *testing.T) {
	s, err := ParseStructure(platform(t))
	if err != nil {
		t.Fatal(err)
	}
	if s.SizeX != 5 || s.SizeY != 3 || s.SizeZ != 5 {
		t.Fatalf("size %d×%d×%d", s.SizeX, s.SizeY, s.SizeZ)
	}
	if b := s.Palette[s.at(0, 1, 0)]; b.Name != "minecraft:oak_stairs" || b.Props["facing"] != "east" {
		t.Errorf("stairs %+v", b)
	}
	if b := s.Palette[s.at(2, 1, 2)]; b.Name != "minecraft:torch" {
		t.Errorf("torch %+v", b)
	}
	if s.at(1, 1, 1) != 0 || s.at(1, 2, 1) != 0 {
		t.Error("air is not palette 0")
	}
	// the middle is a torch on stone: passable, so the player stands there
	if x, y, z := s.spawn(); x != 2 || y != 1 || z != 2 {
		t.Errorf("spawn %d,%d,%d", x, y, z)
	}

	proto := int32(767)
	w, err := buildWorld(proto, protocols[proto], s)
	if err != nil {
		t.Fatal(err)
	}
	chunks := worldChunks(t, proto, w)
	x, y, z := int(math.Floor(w.x)), int(w.y), int(math.Floor(w.z))
	stairs := stateOf(t, proto, "minecraft:oak_stairs", map[string]string{"facing": "east", "half": "top"})
	defStairs := stateOf(t, proto, "minecraft:oak_stairs", nil)
	if stairs == defStairs {
		t.Fatal("the properties are ignored")
	}
	if got := blockAt(proto, chunks, x-2, y, z-2); got != stairs {
		t.Errorf("stairs %d, want %d", got, stairs)
	}
	// unknown blocks become stone
	if got, want := blockAt(proto, chunks, x+2, y, z+2), stateOf(t, proto, "minecraft:stone", nil); got != want {
		t.Errorf("the unknown block is %d, want stone %d", got, want)
	}
	if got, want := blockAt(proto, chunks, x, y, z), stateOf(t, proto, "minecraft:torch", nil); got != want {
		t.Errorf("torch %d, want %d", got, want)
	}
}

// schem writes a Sponge schematic of the given version: a 3×2×2 box, the
// bottom of stone and one block of glass above, with a palette index past 127
// to exercise the varints.
func schem(t *testing.T, version int) []byte {
	pal := nbtCompound{{"minecraft:air", nbtInt(0)}, {"minecraft:stone", nbtInt(200)}, {"minecraft:oak_log[axis=x]", nbtInt(1)}}
	// x fastest, then z, then y
	var data []byte
	for i := 0; i < 3*2*2; i++ {
		switch {
		case i < 6:
			data = append(data, 0xC8, 0x01) // 200
		case i == 7:
			data = append(data, 1)
		default:
			data = append(data, 0)
		}
	}
	if version == 2 {
		return nbtFile(t, nbtCompound{
			{"Version", nbtInt(2)}, {"DataVersion", nbtInt(3953)},
			{"Width", nbtShort(3)}, {"Height", nbtShort(2)}, {"Length", nbtShort(2)},
			{"PaletteMax", nbtInt(3)}, {"Palette", pal}, {"BlockData", nbtBytes(data)},
		}, "Schematic")
	}
	return nbtFile(t, nbtCompound{{"Schematic", nbtCompound{
		{"Version", nbtInt(3)}, {"DataVersion", nbtInt(3953)},
		{"Width", nbtShort(3)}, {"Height", nbtShort(2)}, {"Length", nbtShort(2)},
		{"Blocks", nbtCompound{{"Palette", pal}, {"Data", nbtBytes(data)}}},
	}}}, "")
}

func TestParseSchematic(t *testing.T) {
	for _, v := range []int{2, 3} {
		s, err := ParseStructure(schem(t, v))
		if err != nil {
			t.Fatalf("v%d: %v", v, err)
		}
		if s.SizeX != 3 || s.SizeY != 2 || s.SizeZ != 2 {
			t.Fatalf("v%d: size %d×%d×%d", v, s.SizeX, s.SizeY, s.SizeZ)
		}
		for x := 0; x < 3; x++ {
			for z := 0; z < 2; z++ {
				if s.Palette[s.at(x, 0, z)].Name != "minecraft:stone" {
					t.Errorf("v%d: %d,0,%d is %v", v, x, z, s.Palette[s.at(x, 0, z)])
				}
			}
		}
		// index 7: x 1, z 0, y 1
		if b := s.Palette[s.at(1, 1, 0)]; b.Name != "minecraft:oak_log" || b.Props["axis"] != "x" {
			t.Errorf("v%d: log %+v", v, b)
		}
	}
}

func TestParseStructureRejects(t *testing.T) {
	big := nbtFile(t, nbtCompound{{"size", nbtIntList{49, 2, 2}}, {"palette", nbtList{{{"Name", nbtString("minecraft:stone")}}}}, {"blocks", nbtList(nil)}}, "")
	if _, err := ParseStructure(big); err == nil || !strings.Contains(err.Error(), "at most 48") {
		t.Errorf("too large: %v", err)
	}
	empty := nbtFile(t, nbtCompound{{"size", nbtIntList{2, 2, 2}}, {"palette", nbtList{{{"Name", nbtString("minecraft:air")}}}}, {"blocks", nbtList(nil)}}, "")
	if _, err := ParseStructure(empty); err == nil {
		t.Error("an empty structure is accepted")
	}
	outside := nbtFile(t, nbtCompound{{"size", nbtIntList{2, 2, 2}}, {"palette", nbtList{{{"Name", nbtString("minecraft:stone")}}}},
		{"blocks", nbtList{{{"state", nbtInt(0)}, {"pos", nbtIntList{0, 5, 0}}}}}}, "")
	if _, err := ParseStructure(outside); err == nil {
		t.Error("a block outside the size is accepted")
	}
	if _, err := ParseStructure([]byte("PK\x03\x04 a zip")); err == nil {
		t.Error("garbage is accepted")
	}
	// damaged files never panic
	good := platform(t)
	raw, _ := gzip.NewReader(bytes.NewReader(good))
	var plain bytes.Buffer
	plain.ReadFrom(raw)
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 2000; i++ {
		b := append([]byte(nil), plain.Bytes()...)
		switch i % 3 {
		case 0:
			b = b[:rng.Intn(len(b))]
		default:
			for k := 0; k < 1+rng.Intn(4); k++ {
				b[rng.Intn(len(b))] = byte(rng.Intn(256))
			}
		}
		ParseStructure(b)
	}
}

func TestStructureFileRoundTrip(t *testing.T) {
	// a 48³ cube, the largest allowed: 4×4 chunks of it, with the ring 6×6
	s, _ := newStructure(48, 48, 48)
	stone := s.add(BlockState{Name: "minecraft:stone_bricks"})
	glass := s.add(BlockState{Name: "minecraft:glass"})
	water := s.add(BlockState{Name: "minecraft:water", Props: map[string]string{"level": "0"}})
	for i := range s.Blocks {
		x, z, y := i%48, i/48%48, i/48/48
		switch {
		case y == 0:
			s.Blocks[i] = stone
		case y == 1 && x < 4:
			s.Blocks[i] = water
		case (x+y+z)%7 == 0 && y > 3:
			s.Blocks[i] = glass
		}
	}
	// 300 note block states in one chunk section (local x and z 0..15: chunk -1,-1)
	for i := 0; i < 300; i++ {
		s.Blocks[((20+i/256)*48+i%256/16)*48+i%16] = s.add(BlockState{Name: "minecraft:note_block", Props: map[string]string{"note": strconv.Itoa(i % 25), "instrument": []string{"harp", "basedrum", "snare", "hat", "bass", "flute", "bell", "guitar", "chime", "xylophone", "iron_xylophone", "cow_bell", "didgeridoo", "bit", "banjo", "pling"}[i/25%16]}})
	}
	for _, proto := range []int32{766, 769, 770, 775, 777} {
		w, err := buildWorld(proto, protocols[proto], s)
		if err != nil {
			t.Fatal(err)
		}
		chunks := worldChunks(t, proto, w)
		if len(chunks) != 25 && len(chunks) != 36 {
			t.Errorf("%d: %d chunks", proto, len(chunks))
		}
		maxBits, fluids := 0, 0
		for _, c := range chunks {
			for _, sec := range c.sections {
				maxBits = max(maxBits, sec.paletteBits)
				fluids += sec.fluids
			}
		}
		if maxBits <= 8 {
			t.Errorf("%d: no direct palette (%d bits)", proto, maxBits)
		}
		if sectionFluids(proto) && fluids != 4*48 {
			t.Errorf("%d: %d fluids, want %d", proto, fluids, 4*48)
		}
		size := 0
		for _, f := range w.frames {
			size += len(f)
		}
		t.Logf("%d: 48³ world: %d chunks, %d KB", proto, len(chunks), size>>10)
	}
}

func TestBlockTable(t *testing.T) {
	for _, proto := range sortedProtocols() {
		table, err := blocksFor(proto)
		if err != nil {
			t.Fatal(err)
		}
		if air, _ := table.state("minecraft:air", nil); air != 0 {
			t.Errorf("%d: air is %d", proto, air)
		}
		// unknown properties and values keep the default
		a, _ := table.state("minecraft:oak_log", nil)
		b, _ := table.state("minecraft:oak_log", map[string]string{"axis": "y", "colour": "red"})
		c, _ := table.state("minecraft:oak_log", map[string]string{"axis": "sideways"})
		if a != b || a != c {
			t.Errorf("%d: oak_log %d %d %d", proto, a, b, c)
		}
		if _, ok := table.state("minecraft:nope", nil); ok {
			t.Errorf("%d: knows minecraft:nope", proto)
		}
		if table.states < 20000 {
			t.Errorf("%d: %d states", proto, table.states)
		}
	}
	// a known id: 1.21.4's oak stairs from the data generator report
	table, _ := blocksFor(769)
	if id, _ := table.state("minecraft:oak_stairs", map[string]string{"facing": "north", "half": "top", "shape": "straight", "waterlogged": "true"}); id != 2929 {
		t.Errorf("769 oak stairs %d, want 2929", id)
	}
}

// ---- joining ----

func joinWorld(t *testing.T, proto int32, target gameproxy.Target) (*client, chan error, chan struct{}) {
	t.Helper()
	ids := protocols[proto]
	ready := make(chan error, 1)
	srv, cli := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(context.Background(), srv, bufio.NewReader(srv), gameproxy.Handshake{Protocol: proto, Host: "x", Port: 25565, Intent: 2},
			target, func() <-chan error { return ready }, nil)
	}()
	c := &client{t: t, c: cli, br: bufio.NewReader(cli)}
	c.send(0x00, append(gameproxy.AppendString(nil, "Alex"), make([]byte, 16)...))
	if p := c.read(); p.ID != ids.LoginOK {
		t.Fatalf("login answer 0x%02X", p.ID)
	}
	c.send(ids.LoginAck, nil)
	for c.read().ID != ids.Finish {
	}
	c.send(ids.FinishAck, nil)
	return c, ready, done
}

func TestJoinRoom(t *testing.T) {
	for _, proto := range []int32{766, 770, 774, 777} {
		ids := protocols[proto]
		c, ready, done := joinWorld(t, proto, gameproxy.Target{Name: "Survival", LimboWorld: WorldRoom})
		login := c.read()
		if login.ID != ids.PlayLogin || !bytes.Equal(login.Data, loginPayload(proto, ids.Overworld, gameModeAdventure)) {
			t.Fatalf("%d: login 0x%02X", proto, login.ID)
		}
		pos := c.read()
		if pos.ID != ids.PlayPosition {
			t.Fatalf("%d: got 0x%02X, want the position", proto, pos.ID)
		}
		if p := c.read(); p.ID != ids.PlayGameEvent || p.Data[0] != 13 {
			t.Fatalf("%d: got 0x%02X, want game event 13", proto, p.ID)
		}
		w := worldFor(proto, ids, gameproxy.Target{LimboWorld: WorldRoom})
		if !bytes.Equal(pos.Data, positionPayload(proto, w.x, w.y, w.z)) {
			t.Errorf("%d: position % x", proto, pos.Data)
		}
		for i, f := range w.frames {
			p := c.read()
			if !bytes.Equal(append(gameproxy.AppendVarInt(nil, p.ID), p.Data...), f) {
				t.Fatalf("%d: packet %d differs", proto, i)
			}
		}
		if p := c.read(); p.ID != ids.PlayTitleTimes {
			t.Fatalf("%d: got 0x%02X after the chunks, want the title", proto, p.ID)
		}
		ready <- nil
		for {
			p := c.read()
			if p.ID == ids.PlayTransfer {
				break
			}
		}
		c.c.Close()
		<-done
	}
}

func TestWorldCacheAndFallback(t *testing.T) {
	proto := int32(774)
	ids := protocols[proto]
	dir := t.TempDir()
	path := filepath.Join(dir, "limbo.nbt")
	target := gameproxy.Target{LimboWorld: WorldCustom, LimboStructure: path}
	// no file yet: the void
	if worldFor(proto, ids, target) != nil {
		t.Fatal("a world without a file")
	}
	if err := os.WriteFile(path, platform(t), 0o600); err != nil {
		t.Fatal(err)
	}
	a := worldFor(proto, ids, target)
	if a == nil || worldFor(proto, ids, target) != a {
		t.Fatal("not built once and cached")
	}
	// a new upload is a new world
	if err := os.WriteFile(path, schem(t, 3), 0o600); err != nil {
		t.Fatal(err)
	}
	b := worldFor(proto, ids, target)
	if b == nil || b == a {
		t.Fatal("the new file was not picked up")
	}
	// a damaged file: the void
	if err := os.WriteFile(path, []byte("not nbt at all"), 0o600); err != nil {
		t.Fatal(err)
	}
	if worldFor(proto, ids, target) != nil {
		t.Error("a damaged file gives a world")
	}
	if worldFor(proto, ids, gameproxy.Target{LimboWorld: WorldVoid}) != nil || worldFor(proto, ids, gameproxy.Target{}) != nil {
		t.Error("the void preset gives a world")
	}
	// protocols without block states get the void
	if worldFor(765, ids, gameproxy.Target{LimboWorld: WorldRoom}) != nil {
		t.Error("a world for an unknown protocol")
	}

	// the join falls back to the void world: spectator at y 400
	c, ready, done := joinWorld(t, proto, target)
	login := c.read()
	if !bytes.Equal(login.Data, loginPayload(proto, ids.Overworld, gameModeSpectator)) {
		t.Error("the fallback is not the void's login")
	}
	c.read() // game event
	if p := c.read(); p.ID != ids.PlayPosition || !bytes.Equal(p.Data, positionPayload(proto, 0.5, 400, 0.5)) {
		t.Errorf("fallback position 0x%02X % x", p.ID, p.Data)
	}
	ready <- nil
	for c.read().ID != ids.PlayTransfer {
	}
	c.c.Close()
	<-done
}

func TestAllProtocolsHaveBlocks(t *testing.T) {
	var missing []int32
	for p := range protocols {
		if _, err := blocksFor(p); err != nil {
			missing = append(missing, p)
		}
	}
	sort.Slice(missing, func(i, j int) bool { return missing[i] < missing[j] })
	if len(missing) > 0 {
		t.Errorf("no block states for %v", missing)
	}
}
