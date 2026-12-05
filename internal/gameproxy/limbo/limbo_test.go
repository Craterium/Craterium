package limbo

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy"
)

type client struct {
	t  *testing.T
	c  net.Conn
	br *bufio.Reader
}

func (c *client) send(id int32, payload []byte) {
	if _, err := c.c.Write(gameproxy.Frame(id, payload)); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) read() gameproxy.Packet {
	c.t.Helper()
	_ = c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	p, err := gameproxy.ReadPacket(c.br, gameproxy.MaxPacket)
	if err != nil {
		c.t.Fatal(err)
	}
	return p
}

// waitingRoom turns the void world off for the test.
func waitingRoom(t *testing.T) {
	old := maxVerifiedWorld
	maxVerifiedWorld = 0
	t.Cleanup(func() { maxVerifiedWorld = old })
}

func start(t *testing.T, protocol int32, ready chan error) (*client, chan struct{}) {
	srv, cli := net.Pipe()
	hs := gameproxy.Handshake{Protocol: protocol, Host: "Play.Example.com\x00FML3\x00", Port: 25565, Intent: 2}
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(context.Background(), srv, bufio.NewReader(srv), hs, gameproxy.Target{Name: "Survival"}, func() <-chan error { return ready }, nil)
	}()
	c := &client{t: t, c: cli, br: bufio.NewReader(cli)}
	uuid := bytes.Repeat([]byte{0xAB}, 16)
	c.send(0x00, append(gameproxy.AppendString(nil, "Steve"), uuid...))
	return c, done
}

func TestTransferWhenReady(t *testing.T) {
	waitingRoom(t)
	for _, proto := range []int32{766, 767, 771, 775, 776, 777} {
		ids := protocols[proto]
		ready := make(chan error, 1)
		c, done := start(t, proto, ready)

		ok := c.read()
		if ok.ID != ids.LoginOK {
			t.Fatalf("%d: login answer 0x%02X", proto, ok.ID)
		}
		want := append(bytes.Repeat([]byte{0xAB}, 16), gameproxy.AppendString(nil, "Steve")...)
		want = append(want, 0)
		if proto <= 767 {
			want = append(want, 1)
		}
		got := ok.Data
		if proto >= 776 {
			// 26.2 added a random session id after the profile
			if len(got) != len(want)+16 {
				t.Fatalf("%d: login_finished is %d bytes, want %d with the session id", proto, len(got), len(want)+16)
			}
			if v := got[len(want)+6] >> 4; v != 4 {
				t.Errorf("%d: session id is UUID version %d, want 4", proto, v)
			}
			if os.Getenv("LIMBO_DUMP") != "" {
				t.Logf("login_finished %d: %x", proto, got)
			}
			got = got[:len(want)]
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%d: login_finished % x, want % x", proto, got, want)
		}
		c.send(ids.LoginAck, nil)
		go c.c.Write(gameproxy.Frame(0x00, []byte{1, 2, 3})) // client chatter in configuration is ignored
		if ids.ShowDialog >= 0 {
			if d := c.read(); d.ID != ids.ShowDialog || !bytes.Contains(d.Data, []byte("Starting Survival")) {
				t.Fatalf("%d: dialog 0x%02X %q", proto, d.ID, d.Data)
			}
		}
		ready <- nil
		if ids.ClearDialog >= 0 {
			if p := c.read(); p.ID != ids.ClearDialog {
				t.Fatalf("%d: clear 0x%02X", proto, p.ID)
			}
		}
		tr := c.read()
		if tr.ID != ids.Transfer {
			t.Fatalf("%d: transfer id 0x%02X, want 0x%02X", proto, tr.ID, ids.Transfer)
		}
		if want := gameproxy.AppendVarInt(gameproxy.AppendString(nil, "play.example.com"), 25565); !bytes.Equal(tr.Data, want) {
			t.Errorf("%d: transfer % x", proto, tr.Data)
		}
		c.c.Close()
		<-done
	}
}

func TestStartFailure(t *testing.T) {
	waitingRoom(t)
	ready := make(chan error, 1)
	c, done := start(t, 774, ready)
	c.read()
	c.send(protocols[774].LoginAck, nil)
	c.read() // dialog
	ready <- errors.New("out of memory")
	p := c.read()
	if p.ID != protocols[774].Disconnect || !bytes.Contains(p.Data, []byte("could not start: out of memory")) {
		t.Fatalf("got 0x%02X %q", p.ID, p.Data)
	}
	<-done
}

func TestKeepAliveAndTimeout(t *testing.T) {
	waitingRoom(t)
	keepAliveEvery, updateEvery, MaxWait = 20*time.Millisecond, time.Hour, 100*time.Millisecond
	defer func() { keepAliveEvery, updateEvery, MaxWait = 10*time.Second, 5*time.Second, 3*time.Minute }()
	ids := protocols[770] // no dialogs
	c, done := start(t, 770, make(chan error))
	c.read()
	c.send(ids.LoginAck, nil)
	if p := c.read(); p.ID != ids.KeepAlive || len(p.Data) != 8 {
		t.Fatalf("keep-alive: 0x%02X % x", p.ID, p.Data)
	}
	for {
		p := c.read()
		if p.ID == ids.Disconnect {
			if !bytes.Contains(p.Data, []byte("taking too long")) {
				t.Fatalf("%q", p.Data)
			}
			break
		}
	}
	<-done
}

func TestUnknownProtocolIsRefused(t *testing.T) {
	if Supports(765) || Supports(100000) {
		t.Fatal("supports an unknown protocol")
	}
}

func TestNBT(t *testing.T) {
	got := nbtText("hi")
	want := []byte{10, 8, 0, 4, 't', 'e', 'x', 't', 0, 2, 'h', 'i', 0}
	if !bytes.Equal(got, want) {
		t.Errorf("nbtText % x, want % x", got, want)
	}
	if got := putMUTF8(nil, "a\x00😀"); !bytes.Equal(got, []byte{0, 9, 'a', 0xC0, 0x80, 0xED, 0xA0, 0xBD, 0xED, 0xB8, 0x80}) {
		t.Errorf("mutf8 % x", got)
	}
	if got := (nbtList(nil)).put(nil); !bytes.Equal(got, []byte{0, 0, 0, 0, 0}) {
		t.Errorf("empty list % x", got)
	}
}

func TestDialogIsBareNBT(t *testing.T) {
	// configuration-phase show_dialog has no registry-holder prefix
	if b := dialogPayload("S", 0, []string{"[INFO] Done"}, true); b[0] != 10 {
		t.Fatalf("dialog starts with %#x, want a compound tag (0x0a)", b[0])
	}
}

func TestVoidWorld(t *testing.T) {
	for proto := range protocols {
		if !hasWorld(proto) {
			continue
		}
		ids := protocols[proto]
		ready := make(chan error, 1)
		c, done := start(t, proto, ready)
		if p := c.read(); p.ID != ids.LoginOK {
			t.Fatalf("%d: login answer 0x%02X", proto, p.ID)
		}
		c.send(ids.LoginAck, nil)

		frames, err := configFrames(proto)
		if err != nil || len(frames) < 10 {
			t.Fatalf("%d: %d recorded frames, %v", proto, len(frames), err)
		}
		registries := 0
		for i := range frames {
			p := c.read()
			if want := frames[i]; !bytes.Equal(append(gameproxy.AppendVarInt(nil, p.ID), p.Data...), want) {
				t.Fatalf("%d: frame %d differs", proto, i)
			}
			if p.ID == ids.RegistryData {
				registries++
			}
		}
		if registries < 8 {
			t.Errorf("%d: only %d registries", proto, registries)
		}
		if p := c.read(); p.ID != ids.Finish {
			t.Fatalf("%d: expected finish_configuration, got 0x%02X", proto, p.ID)
		}
		c.send(ids.FinishAck, nil)

		want := []int32{ids.PlayLogin, ids.PlayGameEvent, ids.PlayPosition, ids.PlayTitleTimes, ids.PlaySubtitle, ids.PlayTitle, ids.PlayActionBar}
		for _, id := range want {
			p := c.read()
			if p.ID != id {
				t.Fatalf("%d: got 0x%02X, want 0x%02X", proto, p.ID, id)
			}
			if id == ids.PlayTitle && !bytes.Contains(p.Data, []byte("Starting Survival")) {
				t.Errorf("%d: title %q", proto, p.Data)
			}
		}
		ready <- nil
		for {
			p := c.read()
			if p.ID == ids.PlayActionBar {
				continue
			}
			if p.ID != ids.PlayTransfer {
				t.Fatalf("%d: got 0x%02X, want transfer", proto, p.ID)
			}
			break
		}
		c.c.Close()
		<-done
	}
}

func TestLoginPayloadLayouts(t *testing.T) {
	// lengths follow the layout changes: +sea level in 768, +online mode in 776,
	// varint game modes in 777 (3 and 0 encode in one byte each, like the old bytes)
	base := len(loginPayload(767, 0, gameModeSpectator))
	for proto, extra := range map[int32]int{768: 1, 775: 1, 776: 2, 777: 2} {
		if got := len(loginPayload(proto, 0, gameModeSpectator)) - base; got != extra {
			t.Errorf("%d: %d bytes more than 767, want %d", proto, got, extra)
		}
	}
	if b := loginPayload(777, 0, gameModeSpectator); !bytes.Contains(b, []byte{3, 0, 0, 1, 0}) {
		t.Errorf("777 game modes: % x", b)
	}
	if n := len(positionPayload(767, 0, 0, 0)); n != 3*8+2*4+1+1 {
		t.Errorf("767 position: %d bytes", n)
	}
	if n := len(positionPayload(768, 0, 0, 0)); n != 1+6*8+2*4+4 {
		t.Errorf("768 position: %d bytes", n)
	}
}

func TestWatermarkInTabList(t *testing.T) {
	for _, mark := range []bool{true, false} {
		proto := int32(774)
		ids := protocols[proto]
		ready := make(chan error, 1)
		srv, cli := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			Run(context.Background(), srv, bufio.NewReader(srv), gameproxy.Handshake{Protocol: proto, Host: "x", Port: 25565, Intent: 2},
				gameproxy.Target{Name: "Survival", Watermark: mark}, func() <-chan error { return ready }, nil)
		}()
		c := &client{t: t, c: cli, br: bufio.NewReader(cli)}
		c.send(0x00, append(gameproxy.AppendString(nil, "Alex"), make([]byte, 16)...))
		if p := c.read(); p.ID != ids.LoginOK {
			t.Fatalf("login answer 0x%02X", p.ID)
		}
		c.send(ids.LoginAck, nil)
		for c.read().ID != ids.Finish {
		}
		c.send(ids.FinishAck, nil)
		// everything up to the first action bar is sent at once
		var tab []byte
		for {
			p := c.read()
			if p.ID == ids.PlayTabList {
				tab = p.Data
			}
			if p.ID == ids.PlayActionBar {
				break
			}
		}
		if mark != bytes.Contains(tab, []byte(Watermark)) {
			t.Errorf("watermark %v: tab list %q", mark, tab)
		}
		if mark && !bytes.Contains(tab, []byte("Survival")) {
			t.Errorf("tab list header %q", tab)
		}
		c.c.Close()
		<-done
	}
}
