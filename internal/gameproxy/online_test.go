package gameproxy

import (
	"bytes"
	"encoding/binary"
	"io"
	"reflect"
	"testing"
	"time"
)

func uuidBytes(s string) []byte {
	var b []byte
	for i := 0; i+1 < len(s); i += 2 {
		if s[i] == '-' {
			i--
			continue
		}
		var v byte
		for _, c := range s[i : i+2] {
			v <<= 4
			switch {
			case c >= '0' && c <= '9':
				v |= byte(c - '0')
			case c >= 'a' && c <= 'f':
				v |= byte(c-'a') + 10
			}
		}
		b = append(b, v)
	}
	return b
}

func TestParseLoginStart(t *testing.T) {
	const id = "069a79f4-44e9-4726-a5be-fca90e38aaf5"
	u := uuidBytes(id)
	if len(u) != 16 {
		t.Fatalf("uuid bytes: %d", len(u))
	}
	name := AppendString(nil, "Notch")
	sig := binary.BigEndian.AppendUint64(nil, 123)
	sig = AppendVarInt(sig, 3)
	sig = append(sig, 1, 2, 3)
	sig = AppendVarInt(sig, 2)
	sig = append(sig, 4, 5)

	cases := []struct {
		name     string
		protocol int32
		data     []byte
		want     LoginStart
	}{
		{"1.8", 47, name, LoginStart{Name: "Notch"}},
		{"1.19 no key", 759, append(append([]byte{}, name...), 0), LoginStart{Name: "Notch"}},
		{"1.19 with key", 759, append(append(append([]byte{}, name...), 1), sig...), LoginStart{Name: "Notch"}},
		{"1.19.2 key and uuid", 760, append(append(append(append(append([]byte{}, name...), 1), sig...), 1), u...), LoginStart{Name: "Notch", UUID: id}},
		{"1.19.2 no uuid", 760, append(append([]byte{}, name...), 0, 0), LoginStart{Name: "Notch"}},
		{"1.20.1 uuid", 763, append(append(append([]byte{}, name...), 1), u...), LoginStart{Name: "Notch", UUID: id}},
		{"1.20.1 none", 763, append(append([]byte{}, name...), 0), LoginStart{Name: "Notch"}},
		{"26.3", 776, append(append([]byte{}, name...), u...), LoginStart{Name: "Notch", UUID: id}},
	}
	for _, c := range cases {
		got, err := ParseLoginStart(c.protocol, c.data)
		if err != nil || got != c.want {
			t.Errorf("%s: %+v %v, want %+v", c.name, got, err, c.want)
		}
	}
	// truncated or oversized
	if _, err := ParseLoginStart(776, name); err == nil {
		t.Error("missing uuid accepted")
	}
	if _, err := ParseLoginStart(776, append(AppendString(nil, "ThisNameIsWayTooLong"), u...)); err == nil {
		t.Error("17+ character name accepted")
	}
}

// TestOnlinePlayers: logins through the proxy show up by name and UUID while
// connected and disappear on disconnect; status pings never do.
func TestOnlinePlayers(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"survival.example.com": {ServerID: "s1", Name: "Survival", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true},
	}}
	addr, p := startProxy(t, dir, fakeBans{})
	if got := p.Online("s1"); len(got) != 0 {
		t.Fatalf("online before anyone joined: %+v", got)
	}

	join := func(name, id string) []byte {
		c := dial(t, addr)
		c.Write(Handshake{Protocol: 776, Host: "survival.example.com", Port: 25565, Intent: IntentLogin}.Encode())
		ls := Frame(0x00, append(AppendString(nil, name), uuidBytes(id)...))
		c.Write(ls)
		c.Write([]byte("END"))
		got := <-be.got
		reply := make([]byte, 4)
		io.ReadFull(c, reply) // the backend answers after it read everything
		t.Cleanup(func() { c.Close() })
		_ = got
		return ls
	}
	const steve = "8667ba71-b85a-4004-af54-457a9734eed7"
	const alex = "ec561538-f3fd-461d-aff5-086b22154bce"

	c := dial(t, addr)
	c.Write(Handshake{Protocol: 776, Host: "survival.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	ls := Frame(0x00, append(AppendString(nil, "Steve"), uuidBytes(steve)...))
	c.Write(ls)
	c.Write([]byte("END"))
	got := <-be.got
	// Login Start reaches the server unchanged
	if !bytes.HasSuffix(got, append(ls, "END"...)) {
		t.Errorf("login start changed on the way: %x", got)
	}
	reply := make([]byte, 4)
	io.ReadFull(c, reply)

	time.Sleep(20 * time.Millisecond)
	join("Alex", alex)

	waitOnline := func(n int) []OnlinePlayer {
		t.Helper()
		for range 100 {
			if got := p.Online("s1"); len(got) == n {
				return got
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("online: %+v, want %d players", p.Online("s1"), n)
		return nil
	}
	list := waitOnline(2)
	if list[0].Name != "Steve" || list[0].UUID != steve || list[1].Name != "Alex" || list[1].UUID != alex {
		t.Errorf("online: %+v", list)
	}
	if list[0].Protocol != 776 || list[0].Since.IsZero() {
		t.Errorf("online entry: %+v", list[0])
	}
	if p.Players("s1") != 2 {
		t.Errorf("count %d", p.Players("s1"))
	}
	// a server list ping is not a player
	sc := dial(t, addr)
	sc.Write(Handshake{Protocol: 776, Host: "survival.example.com", Port: 25565, Intent: IntentStatus}.Encode())
	sc.Write([]byte("END"))
	<-be.got
	if n := len(p.Online("s1")); n != 2 {
		t.Errorf("status ping listed: %d", n)
	}
	c.Close()
	list = waitOnline(1)
	if list[0].Name != "Alex" {
		t.Errorf("after Steve left: %+v", list)
	}
	if p.Online("other") == nil || len(p.Online("other")) != 0 {
		t.Error("unknown server should list nobody (empty, not nil)")
	}
}

// The online list holds no addresses (GDPR: no player IPs are stored).
func TestOnlinePlayerHasNoAddress(t *testing.T) {
	typ := reflect.TypeFor[OnlinePlayer]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		if f.Type.String() == "netip.Addr" || f.Type.String() == "netip.AddrPort" || f.Type.String() == "net.Addr" || f.Name == "IP" || f.Name == "Addr" {
			t.Errorf("OnlinePlayer.%s would keep an address", f.Name)
		}
	}
}

func TestOnlineDedupesByName(t *testing.T) {
	p := New(&fakeDir{}, fakeBans{}, nil)
	now := time.Unix(1_800_000_000, 0)
	p.now = func() time.Time { return now }
	a := p.playerJoined("s1", LoginStart{Name: "Steve"}, 776)
	now = now.Add(time.Second)
	b := p.playerJoined("s1", LoginStart{Name: "steve", UUID: "x"}, 776)
	p.playerJoined("s1", LoginStart{}, 776) // Login Start could not be read: counted, not listed
	if got := p.Online("s1"); len(got) != 1 || got[0].UUID != "x" {
		t.Errorf("dedupe: %+v", got)
	}
	if p.Players("s1") != 3 {
		t.Errorf("count %d", p.Players("s1"))
	}
	p.playerLeft("s1", b)
	if got := p.Online("s1"); len(got) != 1 || got[0].Name != "Steve" {
		t.Errorf("after newer left: %+v", got)
	}
	p.playerLeft("s1", a)
	if got := p.Online("s1"); len(got) != 0 {
		t.Errorf("after both left: %+v", got)
	}
}
