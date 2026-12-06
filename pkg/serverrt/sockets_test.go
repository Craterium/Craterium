package serverrt

import (
	"reflect"
	"testing"
)

const headOut = `==> /proc/net/tcp <==
  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:7530 00000000:0000 0A 00000000:00000000 00:00000000 00000000 10001        0 1001 1 0000000000000000 100 0 0 10 0
   1: 0100007F:63DD 00000000:0000 0A 00000000:00000000 00:00000000 00000000 10001        0 1002 1 0000000000000000 100 0 0 10 0
   2: 0200A8C0:7530 0300A8C0:D431 01 00000000:00000000 00:00000000 00000000 10001        0 1003 1 0000000000000000 20 4 30 10 -1

==> /proc/net/tcp6 <==
  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:1FA4 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000 10001        0 1004 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000001000000:1F90 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000 10001        0 1005 1 0000000000000000 100 0 0 10 0
   2: 0000000000000000FFFF00000100007F:2382 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000 10001        0 1006 1 0000000000000000 100 0 0 10 0
   3: 00000000000000000000000000000000:7530 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000 10001        0 1007 1 0000000000000000 100 0 0 10 0

==> /proc/net/udp <==
   sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops
  10: 00000000:5F86 00000000:0000 07 00000000:00000000 00:00000000 00000000 10001        0 1008 2 0000000000000000 0
  11: 0200A8C0:A1B2 0100A8C0:0035 01 00000000:00000000 00:00000000 00000000 10001        0 1009 2 0000000000000000 0
`

func TestParseHeadProcNet(t *testing.T) {
	got := parseHeadProcNet([]byte(headOut))
	if !reflect.DeepEqual(got, mergeListeners(append([]Listener(nil), got...))) {
		t.Fatal("not merged and sorted")
	}
	byPort := map[int]Listener{}
	for _, l := range got {
		byPort[l.Port] = l
	}
	check := func(port int, proto string, loop bool) {
		t.Helper()
		l, ok := byPort[port]
		if !ok || l.Protocol != proto || l.Loopback != loop {
			t.Errorf("port %d: got %+v (found %v), want %s loopback=%v", port, l, ok, proto, loop)
		}
	}
	check(30000, "tcp", false) // 0.0.0.0 and ::
	check(25565, "tcp", true)  // 127.0.0.1
	check(8100, "tcp", false)
	check(8080, "tcp", true)
	check(9090, "tcp", true)
	check(24454, "udp", false)
	if _, ok := byPort[54321]; ok {
		t.Error("an established connection counted as listening")
	}
	if _, ok := byPort[41394]; ok {
		t.Error("a connected UDP socket (DNS) counted")
	}
	if len(got) != 6 {
		t.Errorf("got %d listeners: %+v", len(got), got)
	}
}
