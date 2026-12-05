package worlds

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

// A small reader for Minecraft's NBT format (level.dat), enough to show what
// a world is. It reads from memory with hard limits: the file is untrusted
// (an uploaded world, or one a plugin wrote).

const (
	// maxNBT bounds the decompressed size of one file.
	maxNBT = 16 << 20
	// maxDepth bounds nesting (lists and compounds).
	maxDepth = 64
)

// NBT tag types.
const (
	tagEnd = iota
	tagByte
	tagShort
	tagInt
	tagLong
	tagFloat
	tagDouble
	tagByteArray
	tagString
	tagList
	tagCompound
	tagIntArray
	tagLongArray
)

var errNBT = errors.New("not a valid NBT file")

// compound is a decoded TAG_Compound: byte, short, int and long tags become
// int8, int16, int32 and int64; lists []any; arrays are left out.
type compound map[string]any

// decodeNBT reads a gzip (or zlib, or uncompressed) NBT file and returns its
// root compound.
func decodeNBT(raw []byte) (compound, error) {
	var r io.Reader = bytes.NewReader(raw)
	switch {
	case len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b:
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errNBT, err)
		}
		defer gz.Close()
		r = gz
	case len(raw) >= 2 && raw[0] == 0x78:
		zr, err := zlib.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errNBT, err)
		}
		defer zr.Close()
		r = zr
	}
	data, err := io.ReadAll(io.LimitReader(r, maxNBT+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errNBT, err)
	}
	if len(data) > maxNBT {
		return nil, fmt.Errorf("%w: larger than %d MB unpacked", errNBT, maxNBT>>20)
	}
	d := &nbtReader{b: data}
	t := d.u8()
	if t != tagCompound {
		return nil, fmt.Errorf("%w: the root is not a compound", errNBT)
	}
	d.str() // the root's name
	v := d.payload(tagCompound, 0)
	if d.err != nil {
		return nil, d.err
	}
	return v.(compound), nil
}

type nbtReader struct {
	b   []byte
	err error
}

func (d *nbtReader) take(n int) []byte {
	if d.err != nil {
		return nil
	}
	if n < 0 || n > len(d.b) {
		d.err = fmt.Errorf("%w: it ends early", errNBT)
		return nil
	}
	out := d.b[:n]
	d.b = d.b[n:]
	return out
}

func (d *nbtReader) u8() byte {
	if b := d.take(1); b != nil {
		return b[0]
	}
	return 0
}

func (d *nbtReader) u16() uint16 {
	if b := d.take(2); b != nil {
		return binary.BigEndian.Uint16(b)
	}
	return 0
}

func (d *nbtReader) u32() uint32 {
	if b := d.take(4); b != nil {
		return binary.BigEndian.Uint32(b)
	}
	return 0
}

func (d *nbtReader) u64() uint64 {
	if b := d.take(8); b != nil {
		return binary.BigEndian.Uint64(b)
	}
	return 0
}

// str reads a string (Java's modified UTF-8; plain names and text read the same).
func (d *nbtReader) str() string { return string(d.take(int(d.u16()))) }

// count reads an array or list length; each element takes at least size bytes.
func (d *nbtReader) count(size int) int {
	n := int(int32(d.u32()))
	if d.err == nil && (n < 0 || n > len(d.b)/max(size, 1)) {
		d.err = fmt.Errorf("%w: a list is longer than the file", errNBT)
		return 0
	}
	return n
}

func (d *nbtReader) payload(t byte, depth int) any {
	if depth > maxDepth {
		d.err = fmt.Errorf("%w: nested too deep", errNBT)
		return nil
	}
	switch t {
	case tagByte:
		return int8(d.u8())
	case tagShort:
		return int16(d.u16())
	case tagInt:
		return int32(d.u32())
	case tagLong:
		return int64(d.u64())
	case tagFloat:
		return math.Float32frombits(d.u32())
	case tagDouble:
		return math.Float64frombits(d.u64())
	case tagByteArray:
		d.take(d.count(1))
		return nil
	case tagIntArray:
		d.take(4 * d.count(4))
		return nil
	case tagLongArray:
		d.take(8 * d.count(8))
		return nil
	case tagString:
		return d.str()
	case tagList:
		et := d.u8()
		n := d.count(1)
		if et == tagEnd {
			return []any{}
		}
		out := make([]any, 0, min(n, 1024))
		for i := 0; i < n && d.err == nil; i++ {
			out = append(out, d.payload(et, depth+1))
		}
		return out
	case tagCompound:
		out := compound{}
		for d.err == nil {
			ct := d.u8()
			if ct == tagEnd || d.err != nil {
				break
			}
			name := d.str()
			v := d.payload(ct, depth+1)
			if v != nil {
				out[name] = v
			}
		}
		return out
	}
	d.err = fmt.Errorf("%w: unknown tag type %d", errNBT, t)
	return nil
}

// ---- typed access ----

func (c compound) sub(name string) compound {
	v, _ := c[name].(compound)
	return v
}

func (c compound) str(name string) (string, bool) {
	v, ok := c[name].(string)
	return v, ok
}

// num returns a byte, short, int or long tag as int64.
func (c compound) num(name string) (int64, bool) {
	switch v := c[name].(type) {
	case int8:
		return int64(v), true
	case int16:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	}
	return 0, false
}
