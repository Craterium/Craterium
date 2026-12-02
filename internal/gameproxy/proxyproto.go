package gameproxy

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"
)

// proxyV2Sig is the PROXY protocol v2 signature.
var proxyV2Sig = []byte{0x0D, 0x0A, 0x0D, 0x0A, 0x00, 0x0D, 0x0A, 0x51, 0x55, 0x49, 0x54, 0x0A}

// ProxyHeaderV2 builds a PROXY protocol v2 header (command PROXY, stream) that
// tells the backend the player's real address. Mixed families are sent as
// IPv6, with IPv4 addresses mapped.
func ProxyHeaderV2(src, dst netip.AddrPort) []byte {
	s, d := src.Addr().Unmap(), dst.Addr().Unmap()
	b := append([]byte{}, proxyV2Sig...)
	b = append(b, 0x21) // version 2, command PROXY
	if s.Is4() && d.Is4() {
		b = append(b, 0x11) // AF_INET, STREAM
		b = binary.BigEndian.AppendUint16(b, 12)
		s4, d4 := s.As4(), d.As4()
		b = append(b, s4[:]...)
		b = append(b, d4[:]...)
	} else {
		b = append(b, 0x21) // AF_INET6, STREAM
		b = binary.BigEndian.AppendUint16(b, 36)
		s16, d16 := netip.AddrFrom16(s.As16()).As16(), netip.AddrFrom16(d.As16()).As16()
		b = append(b, s16[:]...)
		b = append(b, d16[:]...)
	}
	b = binary.BigEndian.AppendUint16(b, src.Port())
	return binary.BigEndian.AppendUint16(b, dst.Port())
}

// ErrNoProxyHeader: the connection did not start with a PROXY protocol header.
var ErrNoProxyHeader = errors.New("no PROXY protocol header")

// ReadProxyHeader reads a PROXY protocol header (version 2, or the text
// version 1) and returns the source address it names. A LOCAL command (v2)
// or UNKNOWN family (v1) returns an invalid AddrPort and no error. Only call
// it on connections from a trusted sender: it believes what it reads.
func ReadProxyHeader(r *bufio.Reader) (netip.AddrPort, error) {
	if b, err := r.Peek(len(proxyV2Sig)); err == nil && bytes.Equal(b, proxyV2Sig) {
		return readProxyV2(r)
	}
	if b, err := r.Peek(6); err == nil && string(b) == "PROXY " {
		return readProxyV1(r)
	}
	return netip.AddrPort{}, ErrNoProxyHeader
}

func readProxyV2(r *bufio.Reader) (netip.AddrPort, error) {
	var head [16]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return netip.AddrPort{}, err
	}
	verCmd, fam := head[12], head[13]
	n := int(binary.BigEndian.Uint16(head[14:]))
	if verCmd>>4 != 2 {
		return netip.AddrPort{}, fmt.Errorf("PROXY version %d", verCmd>>4)
	}
	if n > 1024 {
		return netip.AddrPort{}, errors.New("PROXY header too long")
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return netip.AddrPort{}, err
	}
	switch verCmd & 0x0f {
	case 0x0: // LOCAL
		return netip.AddrPort{}, nil
	case 0x1: // PROXY
	default:
		return netip.AddrPort{}, fmt.Errorf("PROXY command %#x", verCmd&0x0f)
	}
	switch fam >> 4 {
	case 0x1: // AF_INET
		if n < 12 {
			return netip.AddrPort{}, errors.New("short PROXY address block")
		}
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte(body[0:4])), binary.BigEndian.Uint16(body[8:10])), nil
	case 0x2: // AF_INET6
		if n < 36 {
			return netip.AddrPort{}, errors.New("short PROXY address block")
		}
		return netip.AddrPortFrom(netip.AddrFrom16([16]byte(body[0:16])).Unmap(), binary.BigEndian.Uint16(body[32:34])), nil
	case 0x0: // AF_UNSPEC
		return netip.AddrPort{}, nil
	}
	return netip.AddrPort{}, fmt.Errorf("PROXY address family %#x", fam)
}

// readProxyV1 reads "PROXY TCP4 <src> <dst> <sport> <dport>\r\n" (at most
// 107 bytes) or "PROXY UNKNOWN ...\r\n".
func readProxyV1(r *bufio.Reader) (netip.AddrPort, error) {
	var line []byte
	for len(line) < 108 {
		c, err := r.ReadByte()
		if err != nil {
			return netip.AddrPort{}, err
		}
		line = append(line, c)
		if c == '\n' {
			break
		}
	}
	s, ok := strings.CutSuffix(string(line), "\r\n")
	if !ok {
		return netip.AddrPort{}, errors.New("PROXY v1 line too long")
	}
	f := strings.Split(s, " ")
	if len(f) >= 2 && f[1] == "UNKNOWN" {
		return netip.AddrPort{}, nil
	}
	if len(f) != 6 || (f[1] != "TCP4" && f[1] != "TCP6") {
		return netip.AddrPort{}, errors.New("malformed PROXY v1 line")
	}
	a, err := netip.ParseAddr(f[2])
	if err != nil {
		return netip.AddrPort{}, err
	}
	port, err := strconv.ParseUint(f[4], 10, 16)
	if err != nil {
		return netip.AddrPort{}, err
	}
	return netip.AddrPortFrom(a.Unmap(), uint16(port)), nil
}
