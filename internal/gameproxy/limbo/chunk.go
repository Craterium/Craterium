package limbo

import (
	"encoding/binary"
	"errors"
	"math/bits"

	"github.com/Craterium/Craterium/internal/gameproxy"
)

// Chunks for the room and custom worlds: level_chunk_with_light packets for a
// structure placed near the bottom of the overworld, plus a ring of empty
// chunks around it (the client draws a chunk only once its neighbours are
// loaded).
//
// The layouts, checked against the chunk the vanilla server of every protocol
// sent for its superflat spawn (testdata/vanilla_chunk_*.bin.gz, recorded by
// tools/limbogen; TestVanillaChunks):
//
//	int x, int z
//	heightmaps: until 1.21.4 network NBT {MOTION_BLOCKING, WORLD_SURFACE: long
//	  arrays}; from 1.21.5 (770) a varint count of (varint type, varint count,
//	  longs)
//	varint size, then for each 16-block section from the bottom:
//	  short non-air blocks; from 26.1 (775) short fluid blocks;
//	  block states and biomes as paletted containers (bits per entry, a value
//	  or a palette, the packed longs); until 1.21.4 the longs have a varint
//	  count, from 1.21.5 the client works it out from the bits
//	varint block entities (none here: they are not sent)
//	light: four bit sets (sky, block, empty sky, empty block) as a varint
//	  count of longs, from 26.3 (777) as a varint count of bytes
//	  (BitSet.toByteArray); then the sky and the block light arrays of the
//	  set bits (varint 2048, bytes)
//
// (1.21.5's vanilla server pads the sections with zero bytes: it sized the
// buffer with the old data lengths. The client reads what it needs.)
//
// Light as the vanilla server sends it for a superflat world: sky light data
// from the light section below the world up to the one above the highest
// section with blocks, nothing above (the client takes that as open sky);
// block light explicitly empty there. Unlike vanilla, the sky light is 15
// everywhere, inside blocks and under roofs: the room is as bright as
// daylight, and its glowstone and lanterns are for looks.

func heightmapsAsList(protocol int32) bool    { return protocol >= 770 }
func packedLengthOmitted(protocol int32) bool { return protocol >= 770 }
func sectionFluids(protocol int32) bool       { return protocol >= 775 }
func bitSetAsBytes(protocol int32) bool       { return protocol >= 777 }

// heightmap types (Heightmap.Types ordinals) the vanilla server sends from 1.21.5
const (
	hmWorldSurface          = 1
	hmMotionBlocking        = 4
	hmMotionBlockingNoLeave = 5
)

// placed is a structure resolved to one protocol's state ids and placed in
// the world.
type placed struct {
	s      *Structure
	states []int32 // per palette entry
	air    []bool
	fluid  []bool
	ox, oy int // world position of the structure's corner (x and z: ox, oz)
	oz     int
	minY   int // the world's
	height int
}

func (p *placed) at(wx, wy, wz int) uint16 {
	return p.s.at(wx-p.ox, wy-p.oy, wz-p.oz)
}

// chunkPayload encodes the chunk at (cx, cz).
func (p *placed) chunkPayload(protocol int32, cx, cz int, plains int32, directBits int) ([]byte, error) {
	sections := p.height / 16
	b := binary.BigEndian.AppendUint32(nil, uint32(int32(cx)))
	b = binary.BigEndian.AppendUint32(b, uint32(int32(cz)))

	// heightmaps: one more than the highest non-air block per column, 0 for none
	heights := make([]int64, 256)
	for z := 0; z < 16; z++ {
		for x := 0; x < 16; x++ {
			wx, wz := cx*16+x, cz*16+z
			for y := p.s.SizeY - 1; y >= 0; y-- {
				if !p.air[p.s.at(wx-p.ox, y, wz-p.oz)] {
					heights[z*16+x] = int64(p.oy + y - p.minY + 1)
					break
				}
			}
		}
	}
	hm := packLongs(heights, bits.Len(uint(p.height)))
	if heightmapsAsList(protocol) {
		b = gameproxy.AppendVarInt(b, 3)
		for _, t := range []int32{hmWorldSurface, hmMotionBlocking, hmMotionBlockingNoLeave} {
			b = gameproxy.AppendVarInt(b, t)
			b = gameproxy.AppendVarInt(b, int32(len(hm)))
			for _, v := range hm {
				b = binary.BigEndian.AppendUint64(b, uint64(v))
			}
		}
	} else {
		b = append(b, nbtCompound{{"MOTION_BLOCKING", nbtLongs(hm)}, {"WORLD_SURFACE", nbtLongs(hm)}}.root()...)
	}

	// sections
	var data []byte
	top := -1 // highest section with blocks, in the whole structure
	vals := make([]int64, 4096)
	for sy := 0; sy < sections; sy++ {
		y0 := p.minY + sy*16
		if y0+15 >= p.oy && y0 <= p.oy+p.s.SizeY-1 {
			top = sy
		}
		var solid, fluids int
		for y := 0; y < 16; y++ {
			for z := 0; z < 16; z++ {
				for x := 0; x < 16; x++ {
					i := p.at(cx*16+x, y0+y, cz*16+z)
					vals[(y*16+z)*16+x] = int64(p.states[i])
					if !p.air[i] {
						solid++
					}
					if p.fluid[i] {
						fluids++
					}
				}
			}
		}
		data = binary.BigEndian.AppendUint16(data, uint16(solid))
		if sectionFluids(protocol) {
			data = binary.BigEndian.AppendUint16(data, uint16(fluids))
		}
		data = appendPaletted(data, vals, 4, 8, directBits, packedLengthOmitted(protocol))
		// biomes: 4×4×4, all plains
		data = append(data, 0)
		data = gameproxy.AppendVarInt(data, plains)
		if !packedLengthOmitted(protocol) {
			data = append(data, 0)
		}
	}
	if top < 0 {
		return nil, errors.New("the structure lies outside the world")
	}
	b = gameproxy.AppendVarInt(b, int32(len(data)))
	b = append(b, data...)
	b = gameproxy.AppendVarInt(b, 0) // block entities

	// light sections run from one below the world to one above it; sky light
	// from the bottom to one above the structure's top section
	lightTop := top + 2 // light index of the section above the top one
	var sky uint64
	for i := 0; i <= lightTop && i < sections+2; i++ {
		sky |= 1 << i
	}
	asBytes := bitSetAsBytes(protocol)
	b = appendBitSet(b, sky, asBytes)
	b = appendBitSet(b, 0, asBytes)   // block light
	b = appendBitSet(b, 0, asBytes)   // empty sky
	b = appendBitSet(b, sky, asBytes) // empty block: no block light
	b = gameproxy.AppendVarInt(b, int32(bits.OnesCount64(sky)))
	full := make([]byte, 2048)
	for i := range full {
		full[i] = 0xFF
	}
	for i := 0; i < bits.OnesCount64(sky); i++ {
		b = gameproxy.AppendVarInt(b, 2048)
		b = append(b, full...)
	}
	return gameproxy.AppendVarInt(b, 0), nil // block light arrays
}

// appendBitSet writes a Java BitSet of up to 64 bits: as longs
// (BitSet.toLongArray) or, from 26.3, as little-endian bytes
// (BitSet.toByteArray); trailing zeros are left out either way.
func appendBitSet(b []byte, v uint64, asBytes bool) []byte {
	if !asBytes {
		if v == 0 {
			return gameproxy.AppendVarInt(b, 0)
		}
		return binary.BigEndian.AppendUint64(gameproxy.AppendVarInt(b, 1), v)
	}
	n := (bits.Len64(v) + 7) / 8
	b = gameproxy.AppendVarInt(b, int32(n))
	for i := 0; i < n; i++ {
		b = append(b, byte(v>>(8*i)))
	}
	return b
}

// packLongs packs values of n bits into longs, as many whole values per long
// as fit, from the low bits up.
func packLongs(vals []int64, n int) []int64 {
	per := 64 / n
	out := make([]int64, (len(vals)+per-1)/per)
	for i, v := range vals {
		out[i/per] |= (v & (1<<n - 1)) << (n * (i % per))
	}
	return out
}

// appendPaletted writes a paletted container: one value (0 bits), a palette
// of up to 1<<maxIndirect values (at least minBits per entry), or global ids
// with direct bits per entry.
func appendPaletted(b []byte, vals []int64, minBits, maxIndirect, direct int, omitLength bool) []byte {
	var pal []int64
	index := map[int64]int64{}
	for _, v := range vals {
		if _, ok := index[v]; !ok {
			index[v] = int64(len(pal))
			pal = append(pal, v)
		}
	}
	if len(pal) == 1 {
		b = append(b, 0)
		b = gameproxy.AppendVarInt(b, int32(pal[0]))
		if !omitLength {
			b = gameproxy.AppendVarInt(b, 0)
		}
		return b
	}
	n := max(minBits, bits.Len(uint(len(pal)-1)))
	packed := make([]int64, len(vals))
	if n > maxIndirect {
		n = direct
		copy(packed, vals)
		b = append(b, byte(n))
	} else {
		for i, v := range vals {
			packed[i] = index[v]
		}
		b = append(b, byte(n))
		b = gameproxy.AppendVarInt(b, int32(len(pal)))
		for _, v := range pal {
			b = gameproxy.AppendVarInt(b, int32(v))
		}
	}
	longs := packLongs(packed, n)
	if !omitLength {
		b = gameproxy.AppendVarInt(b, int32(len(longs)))
	}
	for _, l := range longs {
		b = binary.BigEndian.AppendUint64(b, uint64(l))
	}
	return b
}
