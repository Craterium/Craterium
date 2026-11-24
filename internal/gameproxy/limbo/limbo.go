// Package limbo keeps a player connected while their sleeping server starts and
// then moves them over with the Transfer packet (Minecraft 1.20.5+).
//
// This is the waiting room: the player finishes the login and stays in the
// configuration phase, which needs no world data. Keep-alives stop the client
// from timing out, and from 1.21.6 a dialog shows the progress. Packet ids
// differ between releases (26.3 renumbered the configuration packets), so only
// protocols in the generated table are served; the proxy holds the rest.
package limbo

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy"
)

// IDs are the packet ids of one protocol version.
type IDs struct {
	Versions     string
	LoginOK      int32 // clientbound login_finished
	LoginAck     int32 // serverbound login_acknowledged
	Disconnect   int32 // clientbound configuration disconnect
	KeepAlive    int32 // clientbound configuration keep_alive
	KeepAliveAck int32 // serverbound configuration keep_alive
	Transfer     int32 // clientbound configuration transfer
	ShowDialog   int32 // -1 before 1.21.6
	ClearDialog  int32 // -1 before 1.21.6
}

// Supports reports whether the limbo knows this protocol version.
func Supports(protocol int32) bool {
	_, ok := protocols[protocol]
	return ok
}

var (
	// MaxWait is how long a player waits before giving up.
	MaxWait = 3 * time.Minute
	// keepAliveEvery is well under the client's 30 s read timeout.
	keepAliveEvery = 10 * time.Second
	// updateEvery is how often the dialog is redrawn with the elapsed time.
	updateEvery = 5 * time.Second
)

// Run implements gameproxy.LimboFunc.
func Run(ctx context.Context, conn net.Conn, br *bufio.Reader, hs gameproxy.Handshake, t gameproxy.Target, ready <-chan error) {
	ids, ok := protocols[hs.Protocol]
	if !ok {
		conn.Write(gameproxy.LoginDisconnect(t.Name + " is starting up.\nJoin again in about 30 seconds."))
		return
	}
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := login(conn, br, hs.Protocol, ids); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})

	// read everything the client sends until it leaves; the answers are not needed
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		for {
			if _, err := gameproxy.ReadPacket(br, gameproxy.MaxPacket); err != nil {
				return
			}
		}
	}()
	defer conn.Close()

	w := &writer{conn: conn}
	start := time.Now()
	dialog := func() {
		if ids.ShowDialog >= 0 {
			w.send(ids.ShowDialog, dialogPayload(t.Name, time.Since(start)))
		}
	}
	dialog()
	keep := time.NewTicker(keepAliveEvery)
	defer keep.Stop()
	upd := time.NewTicker(updateEvery)
	defer upd.Stop()
	limit := time.NewTimer(MaxWait)
	defer limit.Stop()

	for w.err == nil {
		select {
		case err := <-ready:
			if err != nil {
				w.send(ids.Disconnect, nbtText(t.Name+" could not start: "+err.Error()))
				return
			}
			if ids.ClearDialog >= 0 {
				w.send(ids.ClearDialog, nil)
			}
			// the client reconnects to the address it typed, now reaching the running server
			w.send(ids.Transfer, transferPayload(gameproxy.RouteHost(hs.Host), hs.Port))
			// give the client a moment to read it before the connection closes
			select {
			case <-gone:
			case <-time.After(5 * time.Second):
			}
			return
		case <-keep.C:
			w.send(ids.KeepAlive, binary.BigEndian.AppendUint64(nil, uint64(time.Now().UnixMilli())))
		case <-upd.C:
			dialog()
		case <-limit.C:
			w.send(ids.Disconnect, nbtText(t.Name+" is taking too long to start.\nTry again in a minute."))
			return
		case <-gone:
			return
		case <-ctx.Done():
			return
		}
	}
}

// login answers Login Start without encryption (the real server authenticates
// the player after the transfer) and waits for Login Acknowledged.
func login(conn net.Conn, br *bufio.Reader, protocol int32, ids IDs) error {
	p, err := gameproxy.ReadPacket(br, 256)
	if err != nil {
		return err
	}
	if p.ID != 0x00 {
		return fmt.Errorf("expected login start, got 0x%02X", p.ID)
	}
	name, uuid, err := parseLoginStart(p.Data)
	if err != nil {
		return err
	}
	out := append([]byte(nil), uuid[:]...)
	out = gameproxy.AppendString(out, name)
	out = gameproxy.AppendVarInt(out, 0) // no profile properties
	if protocol <= 767 {
		out = append(out, 1) // strictErrorHandling, 1.20.5 to 1.21.1
	}
	if _, err := conn.Write(gameproxy.Frame(ids.LoginOK, out)); err != nil {
		return err
	}
	for {
		p, err := gameproxy.ReadPacket(br, gameproxy.MaxPacket)
		if err != nil {
			return err
		}
		if p.ID == ids.LoginAck {
			return nil
		}
		// anything else (plugin responses, cookies) is not expected; ignore it
	}
}

func parseLoginStart(b []byte) (string, [16]byte, error) {
	var uuid [16]byte
	r := &byteReader{b: b}
	n, err := gameproxy.ReadVarInt(r)
	if err != nil || n < 1 || n > 64 || int(n) > len(b)-r.i {
		return "", uuid, errors.New("bad name")
	}
	name := string(b[r.i : r.i+int(n)])
	r.i += int(n)
	if len(b)-r.i < 16 {
		return "", uuid, errors.New("no uuid")
	}
	copy(uuid[:], b[r.i:r.i+16])
	return name, uuid, nil
}

type byteReader struct {
	b []byte
	i int
}

func (r *byteReader) ReadByte() (byte, error) {
	if r.i >= len(r.b) {
		return 0, io.ErrUnexpectedEOF
	}
	r.i++
	return r.b[r.i-1], nil
}

type writer struct {
	conn net.Conn
	err  error
}

func (w *writer) send(id int32, payload []byte) {
	if w.err != nil {
		return
	}
	_ = w.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, w.err = w.conn.Write(gameproxy.Frame(id, payload))
}

func transferPayload(host string, port uint16) []byte {
	b := gameproxy.AppendString(nil, host)
	return gameproxy.AppendVarInt(b, int32(port))
}

// dialogPayload is a notice dialog. In the configuration phase the packet holds
// the dialog NBT directly; only the play phase wraps it in a registry holder.
func dialogPayload(name string, elapsed time.Duration) []byte {
	secs := int(elapsed.Seconds())
	body := []nbtCompound{
		{{"type", nbtString("minecraft:plain_message")}, {"contents", nbtCompound{{"text", nbtString(name + " is starting up.")}, {"color", nbtString("yellow")}}}},
		{{"type", nbtString("minecraft:plain_message")}, {"contents", nbtCompound{{"text", nbtString(fmt.Sprintf("Waiting for %d s. Most servers take 10 to 60 s.", secs))}, {"color", nbtString("gray")}}}},
		{{"type", nbtString("minecraft:plain_message")}, {"contents", nbtString("You join automatically once it is up. You can close this window.")}},
	}
	d := nbtCompound{
		{"type", nbtString("minecraft:notice")},
		{"title", nbtString("Starting " + name)},
		{"body", nbtList(body)},
		{"can_close_with_escape", nbtByte(1)},
	}
	return d.root()
}
