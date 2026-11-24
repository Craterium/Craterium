package limbo

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"net"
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

func start(t *testing.T, protocol int32, ready chan error) (*client, chan struct{}) {
	srv, cli := net.Pipe()
	hs := gameproxy.Handshake{Protocol: protocol, Host: "Play.Example.com\x00FML3\x00", Port: 25565, Intent: 2}
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(context.Background(), srv, bufio.NewReader(srv), hs, gameproxy.Target{Name: "Survival"}, ready)
	}()
	c := &client{t: t, c: cli, br: bufio.NewReader(cli)}
	uuid := bytes.Repeat([]byte{0xAB}, 16)
	c.send(0x00, append(gameproxy.AppendString(nil, "Steve"), uuid...))
	return c, done
}

func TestTransferWhenReady(t *testing.T) {
	for _, proto := range []int32{766, 767, 771, 775, 777} {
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
		if !bytes.Equal(ok.Data, want) {
			t.Errorf("%d: login_finished % x, want % x", proto, ok.Data, want)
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
	if b := dialogPayload("S", 0); b[0] != 10 {
		t.Fatalf("dialog starts with %#x, want a compound tag (0x0a)", b[0])
	}
}
