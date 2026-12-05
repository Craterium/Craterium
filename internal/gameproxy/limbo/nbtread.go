package limbo

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

// An NBT reader for uploaded structure files (Java's file format: gzip, a
// named root compound). The input is untrusted: sizes are checked against
// what is left, nesting is bounded.

const (
	// maxStructureNBT bounds a structure file once decompressed.
	maxStructureNBT = 32 << 20
	maxNBTDepth     = 64
)

var errNBT = errors.New("not a valid NBT file")

// readNBTFile decodes a gzip (or uncompressed) NBT file. Compounds become
// map[string]any, lists []any, byte arrays []byte, int arrays []int32, long
// arrays []int64.
func readNBTFile(data []byte) (map[string]any, error) {
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, errNBT
		}
		raw, err := io.ReadAll(io.LimitReader(zr, maxStructureNBT+1))
		if err != nil {
			return nil, errNBT
		}
		if len(raw) > maxStructureNBT {
			return nil, errors.New("the file is too large once unpacked")
		}
		data = raw
	}
	r := &nbtReader{b: data}
	if t := r.u8(); t != 10 {
		return nil, errNBT
	}
	r.str() // root name
	v := r.tag(10, 0)
	if r.err != nil {
		return nil, r.err
	}
	return v.(map[string]any), nil
}

type nbtReader struct {
	b   []byte
	i   int
	err error
}

func (r *nbtReader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || n > len(r.b)-r.i {
		r.err = errNBT
		return nil
	}
	r.i += n
	return r.b[r.i-n : r.i]
}

func (r *nbtReader) u8() byte {
	b := r.take(1)
	if b == nil {
		return 0
	}
	return b[0]
}

func (r *nbtReader) u16() uint16 {
	b := r.take(2)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint16(b)
}

func (r *nbtReader) u32() uint32 {
	b := r.take(4)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint32(b)
}

func (r *nbtReader) u64() uint64 {
	b := r.take(8)
	if b == nil {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}

// str reads a modified UTF-8 string; block names and properties are ASCII.
func (r *nbtReader) str() string {
	return string(r.take(int(r.u16())))
}

// count reads an array or list length, which must fit in what is left at
// size bytes per element.
func (r *nbtReader) count(size int) int {
	n := int(int32(r.u32()))
	if r.err == nil && (n < 0 || n*size > len(r.b)-r.i) {
		r.err = errNBT
	}
	if r.err != nil {
		return 0
	}
	return n
}

func (r *nbtReader) tag(t byte, depth int) any {
	if depth > maxNBTDepth {
		r.err = fmt.Errorf("NBT nested more than %d deep", maxNBTDepth)
	}
	if r.err != nil {
		return nil
	}
	switch t {
	case 1:
		return int8(r.u8())
	case 2:
		return int16(r.u16())
	case 3:
		return int32(r.u32())
	case 4:
		return int64(r.u64())
	case 5:
		return math.Float32frombits(r.u32())
	case 6:
		return math.Float64frombits(r.u64())
	case 7:
		return r.take(r.count(1))
	case 8:
		return r.str()
	case 9:
		et := r.u8()
		// every element takes at least one byte, except TAG_End
		n := r.count(1)
		if et == 0 && n > 0 {
			r.err = errNBT
			return nil
		}
		out := make([]any, 0, n)
		for i := 0; i < n && r.err == nil; i++ {
			out = append(out, r.tag(et, depth+1))
		}
		return out
	case 10:
		m := map[string]any{}
		for r.err == nil {
			et := r.u8()
			if et == 0 {
				break
			}
			name := r.str()
			m[name] = r.tag(et, depth+1)
		}
		return m
	case 11:
		n := r.count(4)
		out := make([]int32, n)
		for i := range out {
			out[i] = int32(r.u32())
		}
		return out
	case 12:
		n := r.count(8)
		out := make([]int64, n)
		for i := range out {
			out[i] = int64(r.u64())
		}
		return out
	}
	r.err = fmt.Errorf("unknown NBT tag %d", t)
	return nil
}

// nbtNum reads any NBT integer as an int.
func nbtNum(v any) (int, bool) {
	switch n := v.(type) {
	case int8:
		return int(n), true
	case int16:
		return int(n), true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	}
	return 0, false
}
