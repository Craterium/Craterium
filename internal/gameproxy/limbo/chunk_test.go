package limbo

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"os"
	"sort"
	"testing"

	"github.com/Craterium/Craterium/internal/gameproxy"
)

// A level_chunk_with_light decoder written from the protocol documentation,
// independent of the encoder, checked first against the chunks the vanilla
// servers sent (testdata, recorded by tools/limbogen) and then used on ours.

type decodedChunk struct {
	x, z       int32
	heightmaps map[string][]int64 // by NBT name or "type <n>"
	sections   []decodedSection
	entities   int
	masks      [4]uint64 // sky, block, empty sky, empty block
	skyArrays  [][]byte
	blkArrays  [][]byte
}

type decodedSection struct {
	blocks, fluids int
	states         []int64 // 4096 global ids, (y*16+z)*16+x
	biomes         []int64 // 64
	paletteBits    int
}

type chunkReader struct {
	b []byte
	i int
}

var errShort = errors.New("chunk ends early")

func (r *chunkReader) n(k int) ([]byte, error) {
	if k < 0 || k > len(r.b)-r.i {
		return nil, errShort
	}
	r.i += k
	return r.b[r.i-k : r.i], nil
}

func (r *chunkReader) ReadByte() (byte, error) {
	b, err := r.n(1)
	if err != nil {
		return 0, err
	}
	return b[0], nil
}

func (r *chunkReader) varint() (int, error) {
	v, err := gameproxy.ReadVarInt(r)
	return int(v), err
}

func (r *chunkReader) u16() (int, error) {
	b, err := r.n(2)
	if err != nil {
		return 0, err
	}
	return int(binary.BigEndian.Uint16(b)), nil
}

func (r *chunkReader) longs(k int) ([]int64, error) {
	b, err := r.n(8 * k)
	if err != nil {
		return nil, err
	}
	out := make([]int64, k)
	for i := range out {
		out[i] = int64(binary.BigEndian.Uint64(b[8*i:]))
	}
	return out, nil
}

// paletted reads a container of size values. Up to maxIndirect bits per
// entry a palette precedes the data; above, values are global ids.
func (r *chunkReader) paletted(protocol int32, size, maxIndirect int) ([]int64, int, error) {
	bpe, err := r.ReadByte()
	if err != nil {
		return nil, 0, err
	}
	n := int(bpe)
	var pal []int64
	if n == 0 {
		v, err := r.varint()
		if err != nil {
			return nil, 0, err
		}
		pal = []int64{int64(v)}
	} else if n <= maxIndirect {
		k, err := r.varint()
		if err != nil || k < 1 || k > 1<<n {
			return nil, 0, fmt.Errorf("palette of %d with %d bits: %v", k, n, err)
		}
		for i := 0; i < k; i++ {
			v, err := r.varint()
			if err != nil {
				return nil, 0, err
			}
			pal = append(pal, int64(v))
		}
	}
	want := 0
	if n > 0 {
		per := 64 / n
		want = (size + per - 1) / per
	}
	if !packedLengthOmitted(protocol) {
		k, err := r.varint()
		if err != nil {
			return nil, 0, err
		}
		if k != want {
			return nil, 0, fmt.Errorf("data length %d, want %d for %d bits", k, want, n)
		}
	}
	data, err := r.longs(want)
	if err != nil {
		return nil, 0, err
	}
	out := make([]int64, size)
	for i := range out {
		if n == 0 {
			out[i] = pal[0]
			continue
		}
		per := 64 / n
		v := data[i/per] >> (n * (i % per)) & (1<<n - 1)
		if pal != nil {
			if int(v) >= len(pal) {
				return nil, 0, fmt.Errorf("palette index %d of %d", v, len(pal))
			}
			v = pal[v]
		}
		out[i] = v
	}
	return out, n, nil
}

func (r *chunkReader) bitset(protocol int32) (uint64, error) {
	k, err := r.varint()
	if bitSetAsBytes(protocol) {
		if err != nil || k > 8 {
			return 0, fmt.Errorf("bit set of %d bytes: %v", k, err)
		}
		b, err := r.n(k)
		var v uint64
		for i, x := range b {
			v |= uint64(x) << (8 * i)
		}
		return v, err
	}
	if err != nil || k > 1 {
		return 0, fmt.Errorf("bit set of %d longs: %v", k, err)
	}
	if k == 0 {
		return 0, nil
	}
	l, err := r.longs(1)
	return uint64(l[0]), err
}

func decodeChunk(protocol int32, height int, b []byte) (*decodedChunk, error) {
	r := &chunkReader{b: b}
	c := &decodedChunk{heightmaps: map[string][]int64{}}
	xz, err := r.n(8)
	if err != nil {
		return nil, err
	}
	c.x, c.z = int32(binary.BigEndian.Uint32(xz)), int32(binary.BigEndian.Uint32(xz[4:]))
	if heightmapsAsList(protocol) {
		k, err := r.varint()
		if err != nil {
			return nil, err
		}
		for i := 0; i < k; i++ {
			t, err := r.varint()
			if err != nil {
				return nil, err
			}
			n, err := r.varint()
			if err != nil {
				return nil, err
			}
			l, err := r.longs(n)
			if err != nil {
				return nil, err
			}
			c.heightmaps[fmt.Sprintf("type %d", t)] = l
		}
	} else {
		nr := &nbtReader{b: b, i: r.i}
		if nr.u8() != 10 {
			return nil, errors.New("heightmaps are not a compound")
		}
		m, _ := nr.tag(10, 0).(map[string]any)
		if nr.err != nil {
			return nil, nr.err
		}
		for k, v := range m {
			l, ok := v.([]int64)
			if !ok {
				return nil, fmt.Errorf("heightmap %s is %T", k, v)
			}
			c.heightmaps[k] = l
		}
		r.i = nr.i
	}
	size, err := r.varint()
	if err != nil {
		return nil, err
	}
	data, err := r.n(size)
	if err != nil {
		return nil, err
	}
	sr := &chunkReader{b: data}
	for s := 0; s < height/16; s++ {
		var sec decodedSection
		if sec.blocks, err = sr.u16(); err != nil {
			return nil, err
		}
		if sectionFluids(protocol) {
			if sec.fluids, err = sr.u16(); err != nil {
				return nil, err
			}
		}
		if sec.states, sec.paletteBits, err = sr.paletted(protocol, 4096, 8); err != nil {
			return nil, fmt.Errorf("section %d blocks: %w", s, err)
		}
		if sec.biomes, _, err = sr.paletted(protocol, 64, 3); err != nil {
			return nil, fmt.Errorf("section %d biomes: %w", s, err)
		}
		c.sections = append(c.sections, sec)
	}
	if sr.i != len(data) && (protocol != 770 || !bytes.Equal(data[sr.i:], make([]byte, len(data)-sr.i))) {
		return nil, fmt.Errorf("%d bytes left after the sections", len(data)-sr.i)
	}
	if c.entities, err = r.varint(); err != nil {
		return nil, err
	}
	if c.entities != 0 {
		return nil, fmt.Errorf("%d block entities (the test chunks have none)", c.entities)
	}
	for i := range c.masks {
		if c.masks[i], err = r.bitset(protocol); err != nil {
			return nil, err
		}
	}
	for _, arrays := range []*[][]byte{&c.skyArrays, &c.blkArrays} {
		k, err := r.varint()
		if err != nil {
			return nil, err
		}
		for i := 0; i < k; i++ {
			n, err := r.varint()
			if err != nil || n != 2048 {
				return nil, fmt.Errorf("light array of %d: %v", n, err)
			}
			a, err := r.n(n)
			if err != nil {
				return nil, err
			}
			*arrays = append(*arrays, a)
		}
	}
	if len(c.skyArrays) != bits.OnesCount64(c.masks[0]) || len(c.blkArrays) != bits.OnesCount64(c.masks[1]) {
		return nil, fmt.Errorf("%d sky and %d block arrays for masks %b, %b", len(c.skyArrays), len(c.blkArrays), c.masks[0], c.masks[1])
	}
	if r.i != len(b) {
		return nil, fmt.Errorf("%d bytes left at the end", len(b)-r.i)
	}
	return c, nil
}

func vanillaChunk(t *testing.T, proto int32) []byte {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("testdata/vanilla_chunk_%d.bin.gz", proto))
	if err != nil {
		t.Fatal(err)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func sortedProtocols() []int32 {
	var out []int32
	for p := range protocols {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// TestVanillaChunks decodes the chunk each vanilla server sent for its
// superflat spawn: the layout switches (heightmaps, data lengths, fluid
// counts) must consume the packet exactly, and the bottom section must hold
// bedrock, two dirt and grass, by the state ids of our block table, in plains.
func TestVanillaChunks(t *testing.T) {
	for _, proto := range sortedProtocols() {
		ids := protocols[proto]
		c, err := decodeChunk(proto, int(ids.Height), vanillaChunk(t, proto))
		if err != nil {
			t.Errorf("%d: %v", proto, err)
			continue
		}
		table, err := blocksFor(proto)
		if err != nil {
			t.Fatal(err)
		}
		st := func(name string, props map[string]string) int64 {
			id, ok := table.state(name, props)
			if !ok {
				t.Fatalf("%d: no %s", proto, name)
			}
			return int64(id)
		}
		air, bedrock, dirt := st("minecraft:air", nil), st("minecraft:bedrock", nil), st("minecraft:dirt", nil)
		grass := st("minecraft:grass_block", map[string]string{"snowy": "false"})
		sec := c.sections[0]
		for y := 0; y < 16; y++ {
			want := air
			switch y {
			case 0:
				want = bedrock
			case 1, 2:
				want = dirt
			case 3:
				want = grass
			}
			for i := 0; i < 256; i++ {
				if got := sec.states[y*256+i]; got != want {
					t.Fatalf("%d: block %d at y %d is %d, want %d", proto, i, y, got, want)
				}
			}
		}
		if sec.blocks != 4*256 {
			t.Errorf("%d: %d non-air blocks in the bottom section", proto, sec.blocks)
		}
		for i, s := range c.sections {
			if s.biomes[0] != int64(ids.Plains) {
				t.Errorf("%d: section %d biome %d, want plains %d", proto, i, s.biomes[0], ids.Plains)
			}
		}
		t.Logf("%d: heightmaps %v, light masks %b %b %b %b", proto, keys(c.heightmaps), c.masks[0], c.masks[1], c.masks[2], c.masks[3])
	}
}

func keys(m map[string][]int64) []string {
	var out []string
	for k, v := range m {
		out = append(out, fmt.Sprintf("%s(%d)", k, len(v)))
	}
	sort.Strings(out)
	return out
}
