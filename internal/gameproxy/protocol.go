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
	"strconv"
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
	return readHandshake(r, 255+64)
}

// maxGeyserHost bounds the hostname of a Geyser connection: the address the
// Bedrock player typed plus Floodgate's encrypted player data (a few hundred
// bytes).
const maxGeyserHost = 4096

// readHandshake reads a handshake whose hostname has at most maxHost characters.
func readHandshake(r *bufio.Reader, maxHost int) (Handshake, error) {
	if b, err := r.Peek(1); err == nil && b[0] == 0xFE {
		return Handshake{}, ErrLegacyPing
	}
	p, err := ReadPacket(r, 64+maxHost*4)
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
	if h.Host, err = s.string(maxHost); err != nil {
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
// port, or the markers Forge (\x00FML\x00) and Floodgate append after a NUL
// byte. Java clients send the bare name; Geyser (forward-hostname) sends the
// host part of the Bedrock client's ServerAddress, which it already parsed
// with Cloudburst's JoinAddress (port, scheme and brackets removed). A port
// or IPv6 brackets are still stripped here in case another Geyser build or
// extension passes the address on as the client sent it.
func RouteHost(host string) string {
	if i := strings.IndexByte(host, 0); i >= 0 {
		host = host[:i]
	}
	host = strings.ToLower(strings.TrimSpace(host))
	// NetherNet clients report "https://<host>:<port>:<port>"
	if _, rest, ok := strings.Cut(host, "://"); ok {
		host = rest
		if i := strings.IndexAny(host, "/?#"); i >= 0 {
			host = host[:i]
		}
		if i := strings.LastIndexByte(host, '@'); i >= 0 {
			host = host[i+1:]
		}
		if !strings.HasPrefix(host, "[") {
			// name:port:port -> name (only names and IPv4 here: IPv6 comes in brackets)
			if name, ports, ok := strings.Cut(host, ":"); ok && strings.Trim(ports, "0123456789:") == "" {
				host = name
			}
		}
	}
	if strings.HasPrefix(host, "[") {
		// [2001:db8::1] or [2001:db8::1]:19132
		if end := strings.IndexByte(host, ']'); end > 0 {
			host = host[1:end]
		}
	} else if i := strings.LastIndexByte(host, ':'); i >= 0 && strings.Count(host, ":") == 1 {
		// name:port (a bare IPv6 address has several colons and stays)
		if _, err := strconv.ParseUint(host[i+1:], 10, 16); err == nil || i == len(host)-1 {
			host = host[:i]
		}
	}
	return strings.TrimSuffix(host, ".")
}

// floodgateMarker starts the encrypted player data Geyser appends to the
// hostname (after a NUL byte) for Floodgate.
const floodgateMarker = "^Floodgate^"

// HasFloodgateData reports whether a handshake hostname carries Floodgate
// player data.
func HasFloodgateData(host string) bool {
	_, extra, ok := strings.Cut(host, "\x00")
	return ok && strings.Contains(extra, floodgateMarker)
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

// ---- login start ----

// MaxLoginStart bounds the Login Start packet (1.19 to 1.19.2 carry a signed
// public key of up to a few KB).
const MaxLoginStart = 1 << 14

// LoginStart is the player's name and, from 1.19.1 on, the UUID of the
// client's profile (the account UUID; offline-mode servers replace it with
// the OfflinePlayer:<name> UUID).
type LoginStart struct {
	Name string
	UUID string // "" when the client did not send one
	// Bedrock is set by the proxy, not parsed: the login came through Geyser.
	Bedrock bool
}

// ParseLoginStart reads Login Start (packet 0x00 in the login state) as the
// given protocol version lays it out.
func ParseLoginStart(protocol int32, data []byte) (LoginStart, error) {
	s := &sliceReader{b: data}
	var ls LoginStart
	var err error
	if ls.Name, err = s.string(16); err != nil {
		return ls, err
	}
	readUUID := func() error {
		b, err := s.bytes(16)
		if err != nil {
			return err
		}
		h := fmt.Sprintf("%x", b)
		ls.UUID = h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
		return nil
	}
	optional := func() (bool, error) {
		b, err := s.ReadByte()
		return b == 1, err
	}
	switch {
	case protocol >= 764: // 1.20.2+: the UUID is always there
		err = readUUID()
	case protocol >= 761: // 1.19.3 to 1.20.1: optional UUID
		var has bool
		if has, err = optional(); err == nil && has {
			err = readUUID()
		}
	case protocol >= 759: // 1.19 to 1.19.2: optional signature data, then (1.19.1+) an optional UUID
		var has bool
		if has, err = optional(); err != nil {
			return ls, err
		}
		if has {
			if _, err = s.bytes(8); err != nil { // key expiry
				return ls, err
			}
			for range 2 { // public key, signature
				n, err := ReadVarInt(s)
				if err != nil || n < 0 {
					return ls, errors.New("bad signature data")
				}
				if _, err = s.bytes(int(n)); err != nil {
					return ls, err
				}
			}
		}
		if protocol >= 760 {
			if has, err = optional(); err == nil && has {
				err = readUUID()
			}
		}
	}
	return ls, err
}
