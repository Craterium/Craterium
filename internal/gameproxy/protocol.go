// Package gameproxy is Craterium's built-in Minecraft Java proxy. It reads the
// handshake on :25565, routes by hostname to a server on the local node, passes
// the player's IP on with PROXY protocol v2, enforces IP bans, answers the server
// list for stopped servers and wakes sleeping servers when someone joins.
//
// Only the handshake (and, for limbo, the login) is parsed; once a player is
// routed, bytes are copied as they are, so encryption and compression between
// client and server are untouched.
package gameproxy

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// Handshake intents (the "next state" field).
const (
	IntentStatus   = 1
	IntentLogin    = 2
	IntentTransfer = 3 // 1.20.5+: the client was sent here with a Transfer packet
)

// MaxPacket bounds packets the proxy reads itself; the handshake is far smaller.
const MaxPacket = 1 << 21

var (
	ErrVarIntTooBig = errors.New("varint is too big")
	ErrTooLarge     = errors.New("packet is too large")
	ErrLegacyPing   = errors.New("legacy (pre-1.7) server list ping")
)

// ---- varints and primitive types ----

func ReadVarInt(r io.ByteReader) (int32, error) {
	var v uint32
	for i := 0; ; i++ {
		if i == 5 {
			return 0, ErrVarIntTooBig
		}
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		v |= uint32(b&0x7f) << (7 * i)
		if b&0x80 == 0 {
			return int32(v), nil
		}
	}
}

func AppendVarInt(b []byte, v int32) []byte {
	u := uint32(v)
	for u >= 0x80 {
		b = append(b, byte(u)|0x80)
		u >>= 7
	}
	return append(b, byte(u))
}

func AppendString(b []byte, s string) []byte {
	b = AppendVarInt(b, int32(len(s)))
	return append(b, s...)
}

// Packet is one decoded frame: an id and its payload.
type Packet struct {
	ID   int32
	Data []byte
}

// ReadPacket reads one uncompressed, length-prefixed packet. max bounds the
// length so a client cannot make the proxy allocate a lot of memory.
func ReadPacket(r *bufio.Reader, max int) (Packet, error) {
	n, err := ReadVarInt(r)
	if err != nil {
		return Packet{}, err
	}
	if n <= 0 || int(n) > max {
		return Packet{}, ErrTooLarge
	}
	// allocate as the bytes arrive, not up front: a client announcing a large
	// packet and then stalling must not hold max bytes per connection
	var buf []byte
	if n <= 4096 {
		buf = make([]byte, n)
		if _, err := io.ReadFull(r, buf); err != nil {
			return Packet{}, err
		}
	} else {
		var b bytes.Buffer
		if m, err := b.ReadFrom(io.LimitReader(r, int64(n))); err != nil {
			return Packet{}, err
		} else if m < int64(n) {
			return Packet{}, io.ErrUnexpectedEOF
		}
		buf = b.Bytes()
	}
	br := &sliceReader{b: buf}
	id, err := ReadVarInt(br)
	if err != nil {
		return Packet{}, err
	}
	return Packet{ID: id, Data: br.rest()}, nil
}

// Frame encodes id and payload as a length-prefixed packet.
func Frame(id int32, payload []byte) []byte {
	body := AppendVarInt(nil, id)
	body = append(body, payload...)
	out := AppendVarInt(make([]byte, 0, len(body)+5), int32(len(body)))
	return append(out, body...)
}

type sliceReader struct {
	b []byte
	i int
}

func (s *sliceReader) ReadByte() (byte, error) {
	if s.i >= len(s.b) {
		return 0, io.ErrUnexpectedEOF
	}
	c := s.b[s.i]
	s.i++
	return c, nil
}

func (s *sliceReader) rest() []byte { return s.b[s.i:] }

func (s *sliceReader) string(max int) (string, error) {
	n, err := ReadVarInt(s)
	if err != nil {
		return "", err
	}
	if n < 0 || int(n) > max*4 || s.i+int(n) > len(s.b) {
		return "", errors.New("bad string length")
	}
	v := string(s.b[s.i : s.i+int(n)])
	s.i += int(n)
	if !utf8.ValidString(v) || utf8.RuneCountInString(v) > max {
		return "", errors.New("bad string")
	}
	return v, nil
}

func (s *sliceReader) u16() (uint16, error) {
	if s.i+2 > len(s.b) {
		return 0, io.ErrUnexpectedEOF
	}
	v := binary.BigEndian.Uint16(s.b[s.i:])
	s.i += 2
	return v, nil
}

func (s *sliceReader) bytes(n int) ([]byte, error) {
	if s.i+n > len(s.b) {
		return nil, io.ErrUnexpectedEOF
	}
	v := s.b[s.i : s.i+n]
	s.i += n
	return v, nil
}

// ---- handshake ----

// Handshake is the first packet of every connection.
type Handshake struct {
	Protocol int32
	// Host is the address the player typed, as sent (may carry Forge markers).
	Host   string
	Port   uint16
	Intent int32
}

// ReadHandshake reads the handshake. Legacy pings (0xFE) are reported as ErrLegacyPing.
func ReadHandshake(r *bufio.Reader) (Handshake, error) {
	if b, err := r.Peek(1); err == nil && b[0] == 0xFE {
		return Handshake{}, ErrLegacyPing
	}
	p, err := ReadPacket(r, 1024)
	if err != nil {
		return Handshake{}, err
	}
	if p.ID != 0 {
		return Handshake{}, fmt.Errorf("expected handshake, got packet %#x", p.ID)
	}
	s := &sliceReader{b: p.Data}
	var h Handshake
	if h.Protocol, err = ReadVarInt(s); err != nil {
		return h, err
	}
	if h.Host, err = s.string(255 + 64); err != nil {
		return h, err
	}
	if h.Port, err = s.u16(); err != nil {
		return h, err
	}
	if h.Intent, err = ReadVarInt(s); err != nil {
		return h, err
	}
	if h.Intent < IntentStatus || h.Intent > IntentTransfer {
		return h, fmt.Errorf("unknown intent %d", h.Intent)
	}
	return h, nil
}

// Encode writes the handshake as a packet.
func (h Handshake) Encode() []byte {
	b := AppendVarInt(nil, h.Protocol)
	b = AppendString(b, h.Host)
	b = binary.BigEndian.AppendUint16(b, h.Port)
	b = AppendVarInt(b, h.Intent)
	return Frame(0, b)
}

// RouteHost is the hostname to route by: lower case, without the trailing dot,
// port, or the markers Forge (\x00FML\x00) and others append after a NUL byte.
func RouteHost(host string) string {
	if i := strings.IndexByte(host, 0); i >= 0 {
		host = host[:i]
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	return host
}

// ---- text and status ----

// textJSON renders plain text (with § codes) as a JSON text component.
func textJSON(s string) string {
	b, _ := json.Marshal(map[string]string{"text": s})
	return string(b)
}

// StatusResponse is the server list entry shown for servers the proxy answers itself.
func StatusResponse(protocol int32, motd string, online, max int) []byte {
	body, _ := json.Marshal(map[string]any{
		// echoing the client's protocol keeps the entry from showing "incompatible"
		"version":     map[string]any{"name": "Craterium", "protocol": protocol},
		"players":     map[string]any{"online": online, "max": max},
		"description": map[string]any{"text": motd},
	})
	return Frame(0x00, AppendString(nil, string(body)))
}

// LoginDisconnect is the login-state disconnect (a JSON text component in every version).
func LoginDisconnect(msg string) []byte {
	return Frame(0x00, AppendString(nil, textJSON(msg)))
}
