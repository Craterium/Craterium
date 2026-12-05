package limbo

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Structures for the room and custom limbo worlds: a small box of blocks the
// player waits in. Custom ones are uploaded as a vanilla structure file (.nbt,
// saved by a structure block) or a Sponge schematic (.schem, version 2 or 3).
// Only blocks are used: block entities (sign texts, chest contents, banner
// patterns) and entities are ignored.

// MaxStructureSize bounds each side of a structure, in blocks.
const MaxStructureSize = 48

// MaxStructureFile bounds an uploaded structure file.
const MaxStructureFile = 2 << 20

// BlockState is a block with its properties ("minecraft:oak_stairs",
// facing=east).
type BlockState struct {
	Name  string
	Props map[string]string
}

// Structure is a box of blocks. Palette[0] is air.
type Structure struct {
	SizeX, SizeY, SizeZ int
	Palette             []BlockState
	Blocks              []uint16 // palette index at (y*SizeZ+z)*SizeX+x
}

func (s *Structure) at(x, y, z int) uint16 {
	if x < 0 || y < 0 || z < 0 || x >= s.SizeX || y >= s.SizeY || z >= s.SizeZ {
		return 0
	}
	return s.Blocks[(y*s.SizeZ+z)*s.SizeX+x]
}

func newStructure(x, y, z int) (*Structure, error) {
	if x < 1 || y < 1 || z < 1 || x > MaxStructureSize || y > MaxStructureSize || z > MaxStructureSize {
		return nil, fmt.Errorf("the structure is %d×%d×%d blocks; at most %d on each side", x, y, z, MaxStructureSize)
	}
	return &Structure{SizeX: x, SizeY: y, SizeZ: z, Palette: []BlockState{{Name: "minecraft:air"}}, Blocks: make([]uint16, x*y*z)}, nil
}

// ParseStructure reads a vanilla structure file (.nbt) or a Sponge
// schematic (.schem, version 2 or 3), gzip-compressed as both are saved.
func ParseStructure(data []byte) (*Structure, error) {
	if len(data) > MaxStructureFile {
		return nil, fmt.Errorf("the file is larger than %d MB", MaxStructureFile>>20)
	}
	root, err := readNBTFile(data)
	if err != nil {
		return nil, err
	}
	var s *Structure
	if sch, ok := root["Schematic"].(map[string]any); ok {
		s, err = parseSchem(sch) // version 3 nests it
	} else if _, ok := root["BlockData"]; ok {
		s, err = parseSchem(root)
	} else if _, ok := root["Blocks"].(map[string]any); ok {
		s, err = parseSchem(root)
	} else {
		s, err = parseTemplate(root)
	}
	if err != nil {
		return nil, err
	}
	solid := false
	for _, b := range s.Blocks {
		if b != 0 && !isAir(s.Palette[b].Name) {
			solid = true
			break
		}
	}
	if !solid {
		return nil, errors.New("the structure has no blocks")
	}
	return s, nil
}

// parseTemplate reads a structure block's file: size, palette (or palettes,
// of which the first is used) and the blocks that are set.
func parseTemplate(root map[string]any) (*Structure, error) {
	size, _ := root["size"].([]any)
	if len(size) != 3 {
		return nil, errors.New("not a structure file: no size (save it with a structure block, or use a .schem)")
	}
	var dim [3]int
	for i, v := range size {
		n, ok := nbtNum(v)
		if !ok {
			return nil, errors.New("not a structure file: bad size")
		}
		dim[i] = n
	}
	s, err := newStructure(dim[0], dim[1], dim[2])
	if err != nil {
		return nil, err
	}
	pal, _ := root["palette"].([]any)
	if pal == nil {
		if ps, _ := root["palettes"].([]any); len(ps) > 0 {
			pal, _ = ps[0].([]any)
		}
	}
	if len(pal) == 0 || len(pal) > 1<<15 {
		return nil, errors.New("not a structure file: no palette")
	}
	index := make([]uint16, len(pal))
	for i, e := range pal {
		c, _ := e.(map[string]any)
		name, _ := c["Name"].(string)
		if name == "" {
			return nil, errors.New("not a structure file: a palette entry has no name")
		}
		props := map[string]string{}
		if p, ok := c["Properties"].(map[string]any); ok {
			for k, v := range p {
				if v, ok := v.(string); ok {
					props[k] = v
				}
			}
		}
		index[i] = s.add(BlockState{Name: name, Props: props})
	}
	blocks, _ := root["blocks"].([]any)
	for _, e := range blocks {
		c, _ := e.(map[string]any)
		st, ok := nbtNum(c["state"])
		pos, _ := c["pos"].([]any)
		if !ok || st < 0 || st >= len(index) || len(pos) != 3 {
			return nil, errors.New("not a structure file: a block has no state or position")
		}
		var p [3]int
		for i, v := range pos {
			p[i], ok = nbtNum(v)
			if !ok || p[i] < 0 || p[i] >= dim[i] {
				return nil, errors.New("a block lies outside the structure's size")
			}
		}
		s.Blocks[(p[1]*s.SizeZ+p[2])*s.SizeX+p[0]] = index[st]
	}
	return s, nil
}

// parseSchem reads a Sponge schematic: version 2 (Palette, BlockData) or 3
// (Blocks{Palette, Data}). Data holds one varint palette index per block, x
// fastest, then z, then y.
func parseSchem(root map[string]any) (*Structure, error) {
	w, ok1 := nbtNum(root["Width"])
	h, ok2 := nbtNum(root["Height"])
	l, ok3 := nbtNum(root["Length"])
	if !ok1 || !ok2 || !ok3 {
		return nil, errors.New("not a schematic: no Width, Height and Length")
	}
	// shorts, unsigned
	w, h, l = w&0xFFFF, h&0xFFFF, l&0xFFFF
	s, err := newStructure(w, h, l)
	if err != nil {
		return nil, err
	}
	pal, _ := root["Palette"].(map[string]any)
	data, _ := root["BlockData"].([]byte)
	if blocks, ok := root["Blocks"].(map[string]any); ok {
		pal, _ = blocks["Palette"].(map[string]any)
		data, _ = blocks["Data"].([]byte)
	}
	if len(pal) == 0 || len(pal) > 1<<15 {
		return nil, errors.New("not a schematic: no palette")
	}
	index := map[int]uint16{}
	for k, v := range pal {
		n, ok := nbtNum(v)
		if !ok || n < 0 {
			return nil, errors.New("not a schematic: bad palette")
		}
		index[n] = s.add(parseBlockString(k))
	}
	i := 0
	for n := 0; n < len(s.Blocks); n++ {
		var v, shift uint
		for {
			if i >= len(data) || shift > 28 {
				return nil, errors.New("the schematic's block data is too short")
			}
			b := data[i]
			i++
			v |= uint(b&0x7F) << shift
			if b&0x80 == 0 {
				break
			}
			shift += 7
		}
		p, ok := index[int(v)]
		if !ok {
			return nil, errors.New("the schematic uses a block missing from its palette")
		}
		s.Blocks[n] = p // the order matches Blocks: x, then z, then y
	}
	return s, nil
}

// parseBlockString parses "minecraft:oak_stairs[facing=east,half=top]".
func parseBlockString(v string) BlockState {
	name, rest, _ := strings.Cut(v, "[")
	props := map[string]string{}
	rest = strings.TrimSuffix(rest, "]")
	for _, kv := range strings.Split(rest, ",") {
		if k, val, ok := strings.Cut(kv, "="); ok {
			props[strings.TrimSpace(k)] = strings.TrimSpace(val)
		}
	}
	return BlockState{Name: name, Props: props}
}

// add puts a block into the palette (air is always 0) and returns its index.
func (s *Structure) add(b BlockState) uint16 {
	b.Name = normalBlock(b.Name)
	if isAir(b.Name) {
		return 0
	}
	key := blockKey(b)
	for i, p := range s.Palette {
		if blockKey(p) == key {
			return uint16(i)
		}
	}
	s.Palette = append(s.Palette, b)
	return uint16(len(s.Palette) - 1)
}

func blockKey(b BlockState) string {
	keys := make([]string, 0, len(b.Props))
	for k, v := range b.Props {
		keys = append(keys, k+"="+v)
	}
	sort.Strings(keys)
	return b.Name + "[" + strings.Join(keys, ",") + "]"
}

func normalBlock(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	if !strings.Contains(name, ":") {
		name = "minecraft:" + name
	}
	return name
}

// isAir is true for the blocks a chunk does not count: air, and the
// structure markers that place nothing.
func isAir(name string) bool {
	switch name {
	case "minecraft:air", "minecraft:cave_air", "minecraft:void_air", "minecraft:structure_void":
		return true
	}
	return false
}

// hasFluid reports whether a block holds water or lava (counted per chunk
// section since 1.21.5).
func hasFluid(b BlockState) bool {
	switch b.Name {
	case "minecraft:water", "minecraft:lava", "minecraft:bubble_column", "minecraft:kelp", "minecraft:kelp_plant", "minecraft:seagrass", "minecraft:tall_seagrass":
		return true
	}
	return b.Props["waterlogged"] == "true"
}

// passable blocks: the player's feet and head may be in them.
func passable(name string) bool {
	if isAir(name) {
		return true
	}
	n := strings.TrimPrefix(name, "minecraft:")
	for _, k := range []string{"torch", "sign", "button", "lever", "pressure_plate", "carpet", "rail", "redstone_wire", "banner", "flower", "sapling", "tulip", "short_grass", "tall_grass", "fern", "vine", "ladder", "snow", "dandelion", "poppy", "orchid", "allium", "bluet", "daisy", "cornflower", "lily_of_the_valley", "mushroom", "lichen", "string"} {
		if strings.Contains(n, k) && !strings.HasSuffix(n, "_block") {
			return true
		}
	}
	return false
}

// spawn picks where the player stands: on a block with two passable blocks
// above it, in the column nearest the middle, lowest first. Without such a
// spot, on top of the structure's middle.
func (s *Structure) spawn() (x, y, z int) {
	cx, cz := s.SizeX/2, s.SizeZ/2
	type col struct{ x, z, d int }
	cols := make([]col, 0, s.SizeX*s.SizeZ)
	for x := 0; x < s.SizeX; x++ {
		for z := 0; z < s.SizeZ; z++ {
			cols = append(cols, col{x, z, (x-cx)*(x-cx) + (z-cz)*(z-cz)})
		}
	}
	sort.SliceStable(cols, func(i, j int) bool { return cols[i].d < cols[j].d })
	free := func(x, y, z int) bool {
		n := s.Palette[s.at(x, y, z)].Name
		return passable(n)
	}
	for _, c := range cols {
		for y := 0; y < s.SizeY; y++ {
			b := s.Palette[s.at(c.x, y, c.z)]
			if passable(b.Name) || hasFluid(b) && (b.Name == "minecraft:water" || b.Name == "minecraft:lava") {
				continue
			}
			if free(c.x, y+1, c.z) && free(c.x, y+2, c.z) {
				return c.x, y + 1, c.z
			}
		}
	}
	return cx, s.SizeY, cz
}

// roomStructure is the "small room" preset: an 11×11 stone-brick room with a
// 9×9 oak floor, glass windows on every side and lights.
func roomStructure() *Structure {
	s, _ := newStructure(11, 6, 11)
	b := func(name string, props ...string) uint16 {
		p := map[string]string{}
		for i := 0; i+1 < len(props); i += 2 {
			p[props[i]] = props[i+1]
		}
		return s.add(BlockState{Name: "minecraft:" + name, Props: p})
	}
	var (
		bricks   = b("stone_bricks")
		mossy    = b("mossy_stone_bricks")
		cracked  = b("cracked_stone_bricks")
		chiseled = b("chiseled_stone_bricks")
		planks   = b("oak_planks")
		glass    = b("glass")
		glow     = b("glowstone")
		hanging  = b("lantern", "hanging", "true")
		standing = b("lantern", "hanging", "false")
		shelf    = b("bookshelf")
	)
	set := func(x, y, z int, v uint16) { s.Blocks[(y*s.SizeZ+z)*s.SizeX+x] = v }
	// a fixed sprinkle of mossy and cracked bricks
	wall := func(x, y, z int) uint16 {
		switch (x*7 + y*13 + z*5) % 11 {
		case 0:
			return mossy
		case 5:
			return cracked
		}
		return bricks
	}
	for x := 0; x < 11; x++ {
		for z := 0; z < 11; z++ {
			edge := x == 0 || z == 0 || x == 10 || z == 10
			corner := (x == 0 || x == 10) && (z == 0 || z == 10)
			// floor: oak inside, bricks under the walls
			if edge {
				set(x, 0, z, wall(x, 0, z))
			} else {
				set(x, 0, z, planks)
			}
			// ceiling with four glowstone lights
			if (x == 3 || x == 7) && (z == 3 || z == 7) {
				set(x, 5, z, glow)
			} else {
				set(x, 5, z, wall(x, 5, z))
			}
			if !edge {
				continue
			}
			for y := 1; y <= 4; y++ {
				switch {
				case corner:
					set(x, y, z, chiseled)
				case y >= 2 && y <= 3 && ((x >= 4 && x <= 6) || (z >= 4 && z <= 6)):
					set(x, y, z, glass) // a window in the middle of each wall
				default:
					set(x, y, z, wall(x, y, z))
				}
			}
		}
	}
	// bookshelves along the north wall either side of the window, lanterns in
	// the corners and one hanging over the middle
	for _, x := range []int{1, 2, 8, 9} {
		set(x, 1, 1, shelf)
	}
	for _, c := range [][2]int{{1, 9}, {9, 9}} {
		set(c[0], 1, c[1], standing)
	}
	set(5, 4, 5, hanging)
	return s
}
