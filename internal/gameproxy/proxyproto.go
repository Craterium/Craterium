package gameproxy

import (
	"encoding/binary"
	"net/netip"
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
