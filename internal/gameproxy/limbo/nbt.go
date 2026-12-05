package limbo

import (
	"encoding/binary"
	"unicode/utf16"
)

// A tiny NBT encoder for the network format (1.20.2+: the root tag has no name).
// Only what text components and dialogs need.

type nbtTag interface {
	id() byte
	put(b []byte) []byte
}

type (
	nbtString string
	nbtByte   int8
	nbtInt    int32
	nbtList   []nbtCompound
	nbtLongs  []int64
	nbtEntry  struct {
		name string
		val  nbtTag
	}
	nbtCompound []nbtEntry
)

func (nbtByte) id() byte                { return 1 }
func (v nbtByte) put(b []byte) []byte   { return append(b, byte(v)) }
func (nbtInt) id() byte                 { return 3 }
func (v nbtInt) put(b []byte) []byte    { return binary.BigEndian.AppendUint32(b, uint32(v)) }
func (nbtString) id() byte              { return 8 }
func (v nbtString) put(b []byte) []byte { return putMUTF8(b, string(v)) }
func (nbtList) id() byte                { return 9 }
func (nbtLongs) id() byte               { return 12 }
func (v nbtLongs) put(b []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(v)))
	for _, l := range v {
		b = binary.BigEndian.AppendUint64(b, uint64(l))
	}
	return b
}
func (nbtCompound) id() byte       { return 10 }
func (c nbtCompound) root() []byte { return c.put([]byte{c.id()}) }
func (l nbtList) put(b []byte) []byte {
	if len(l) == 0 {
		b = append(b, 0) // TAG_End list
	} else {
		b = append(b, 10)
	}
	b = binary.BigEndian.AppendUint32(b, uint32(len(l)))
	for _, c := range l {
		b = c.put(b)
	}
	return b
}

func (c nbtCompound) put(b []byte) []byte {
	for _, e := range c {
		b = append(b, e.val.id())
		b = putMUTF8(b, e.name)
		b = e.val.put(b)
	}
	return append(b, 0)
}

// nbtText is a text component as a network NBT root.
func nbtText(s string) []byte {
	return nbtCompound{{"text", nbtString(s)}}.root()
}

// putMUTF8 writes Java's modified UTF-8 with a u16 length: NUL as two bytes,
// characters outside the BMP as two 3-byte surrogates.
func putMUTF8(b []byte, s string) []byte {
	var enc []byte
	for _, r := range s {
		switch {
		case r == 0:
			enc = append(enc, 0xC0, 0x80)
		case r < 0x80:
			enc = append(enc, byte(r))
		case r < 0x800:
			enc = append(enc, 0xC0|byte(r>>6), 0x80|byte(r&0x3F))
		case r < 0x10000:
			enc = append(enc, 0xE0|byte(r>>12), 0x80|byte(r>>6&0x3F), 0x80|byte(r&0x3F))
		default:
			hi, lo := utf16.EncodeRune(r)
			for _, u := range []rune{hi, lo} {
				enc = append(enc, 0xE0|byte(u>>12), 0x80|byte(u>>6&0x3F), 0x80|byte(u&0x3F))
			}
		}
	}
	if len(enc) > 0xFFFF {
		enc = enc[:0xFFFF] // never happens for our texts
	}
	b = binary.BigEndian.AppendUint16(b, uint16(len(enc)))
	return append(b, enc...)
}
