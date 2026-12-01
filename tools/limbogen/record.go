package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// recording is what a vanilla server sends in the configuration phase that the
// limbo replays: registries (with their full data: the recorder declines the
// built-in packs, so the replay works for every client of the protocol whatever
// its pack version), tags and enabled features.
type recording struct {
	Frames    [][]byte // [varint id][payload], in order
	Overworld int      // index of minecraft:overworld in dimension_type
}

// record runs the release's vanilla server and joins it once.
func record(java, dir string, protocol int32, x ids) (*recording, error) {
	run := filepath.Join(dir, "run")
	os.RemoveAll(run)
	if err := os.MkdirAll(run, 0o755); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	props := fmt.Sprintf("online-mode=false\nserver-port=%d\nserver-ip=127.0.0.1\nnetwork-compression-threshold=-1\nlevel-type=minecraft\\:flat\ngenerate-structures=false\nspawn-protection=0\nmax-players=1\nwhite-list=false\nenforce-whitelist=false\n", port)
	os.WriteFile(filepath.Join(run, "server.properties"), []byte(props), 0o644)
	os.WriteFile(filepath.Join(run, "eula.txt"), []byte("eula=true\n"), 0o644)

	cmd := exec.Command(java, "-Xmx1G", "-jar", filepath.Join(dir, "server.jar"), "nogui")
	cmd.Dir = run
	cmd.Env = append(os.Environ(), "JAVA_TOOL_OPTIONS=")
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	defer func() {
		io.WriteString(stdin, "stop\n")
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(60 * time.Second):
			cmd.Process.Kill()
		}
	}()
	up := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			if strings.Contains(sc.Text(), "Done (") {
				close(up)
				for sc.Scan() {
				}
				return
			}
		}
	}()
	select {
	case <-up:
	case <-time.After(4 * time.Minute):
		return nil, errors.New("server did not start")
	}
	return join(port, protocol, x)
}

func join(port int, protocol int32, x ids) (*recording, error) {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 5*time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	br := bufio.NewReader(c)
	send := func(id int, payload []byte) error {
		_, err := c.Write(frame(id, payload))
		return err
	}
	hs := appendVarInt(nil, protocol)
	hs = appendString(hs, "localhost")
	hs = append(hs, byte(port>>8), byte(port))
	hs = appendVarInt(hs, 2)
	send(0x00, hs)
	send(0x00, append(appendString(nil, "limbogen"), make([]byte, 16)...))

	for {
		id, payload, err := readPacket(br)
		if err != nil {
			return nil, fmt.Errorf("login: %w", err)
		}
		if id == x.LoginOK {
			// the limbo writes login_finished by hand (limbo.login): profile id,
			// name, no properties, then strictErrorHandling (766, 767) or a
			// session id (776+). A release that changes the layout must fail here,
			// not on players.
			want := 16 + len(appendString(nil, "limbogen")) + 1
			switch {
			case protocol <= 767:
				want++
			case protocol >= 776:
				want += 16
			}
			if len(payload) != want {
				return nil, fmt.Errorf("login_finished is %d bytes, the limbo writes %d: update limbo.login for protocol %d", len(payload), want, protocol)
			}
			break
		}
		if id == 0x00 || id == 0x03 { // disconnect, or compression although it is off
			return nil, fmt.Errorf("login refused (packet 0x%02X)", id)
		}
	}
	send(x.LoginAck, nil)

	rec := &recording{Overworld: -1}
	for {
		id, payload, err := readPacket(br)
		if err != nil {
			return nil, fmt.Errorf("configuration: %w", err)
		}
		switch id {
		case x.KnownPacks:
			send(x.KnownPacksSB, appendVarInt(nil, 0)) // know nothing: send everything
		case x.RegistryData, x.Tags, x.Features:
			rec.Frames = append(rec.Frames, append(appendVarInt(nil, int32(id)), payload...))
			if id == x.RegistryData {
				if i, ok := overworldIndex(payload); ok {
					rec.Overworld = i
				}
			}
		case x.KeepAlive:
			send(x.KeepAliveAck, payload)
		case x.Ping:
			send(x.Pong, payload)
		case x.Finish:
			if rec.Overworld < 0 {
				return nil, errors.New("no overworld dimension type")
			}
			return rec, nil
		case x.Disconnect:
			return nil, fmt.Errorf("disconnected in configuration: %q", payload)
		}
	}
}

// overworldIndex finds minecraft:overworld in a dimension_type registry_data payload.
func overworldIndex(p []byte) (int, bool) {
	r := bytes.NewReader(p)
	reg, err := readString(r)
	if err != nil || reg != "minecraft:dimension_type" {
		return 0, false
	}
	n, err := readVarInt(r)
	if err != nil {
		return 0, false
	}
	for i := 0; i < int(n); i++ {
		key, err := readString(r)
		if err != nil {
			return 0, false
		}
		if key == "minecraft:overworld" {
			return i, true
		}
		if has, _ := r.ReadByte(); has != 0 {
			if err := skipNBT(r, 10); err != nil { // network NBT: unnamed root compound
				return 0, false
			}
		}
	}
	return 0, false
}

// skipNBT skips one tag payload of type t.
func skipNBT(r *bytes.Reader, t byte) error {
	n := func(k int64) error { _, err := r.Seek(k, io.SeekCurrent); return err }
	u16 := func() (int, error) {
		var b [2]byte
		_, err := io.ReadFull(r, b[:])
		return int(b[0])<<8 | int(b[1]), err
	}
	i32 := func() (int, error) {
		var b [4]byte
		_, err := io.ReadFull(r, b[:])
		return int(int32(uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3]))), err
	}
	if t == 10 {
		// the root type byte comes first
		if b, err := r.ReadByte(); err != nil || b != 10 {
			return errors.New("not a compound")
		}
		return skipCompound(r)
	}
	switch t {
	case 1:
		return n(1)
	case 2:
		return n(2)
	case 3, 5:
		return n(4)
	case 4, 6:
		return n(8)
	case 7:
		l, err := i32()
		if err != nil {
			return err
		}
		return n(int64(l))
	case 8:
		l, err := u16()
		if err != nil {
			return err
		}
		return n(int64(l))
	case 9:
		et, err := r.ReadByte()
		if err != nil {
			return err
		}
		l, err := i32()
		if err != nil {
			return err
		}
		for i := 0; i < l; i++ {
			if et == 10 {
				if err := skipCompound(r); err != nil {
					return err
				}
			} else if err := skipNBT(r, et); err != nil {
				return err
			}
		}
		return nil
	case 11:
		l, err := i32()
		if err != nil {
			return err
		}
		return n(int64(l) * 4)
	case 12:
		l, err := i32()
		if err != nil {
			return err
		}
		return n(int64(l) * 8)
	}
	return fmt.Errorf("unknown NBT tag %d", t)
}

func skipCompound(r *bytes.Reader) error {
	for {
		t, err := r.ReadByte()
		if err != nil {
			return err
		}
		if t == 0 {
			return nil
		}
		if err := skipNBT(r, 8); err != nil { // the name
			return err
		}
		if t == 10 {
			err = skipCompound(r)
		} else {
			err = skipNBT(r, t)
		}
		if err != nil {
			return err
		}
	}
}

// ---- wire helpers ----

func appendVarInt(b []byte, v int32) []byte {
	u := uint32(v)
	for u >= 0x80 {
		b = append(b, byte(u)|0x80)
		u >>= 7
	}
	return append(b, byte(u))
}

func appendString(b []byte, s string) []byte {
	return append(appendVarInt(b, int32(len(s))), s...)
}

func frame(id int, payload []byte) []byte {
	body := append(appendVarInt(nil, int32(id)), payload...)
	return append(appendVarInt(nil, int32(len(body))), body...)
}

func readVarInt(r io.ByteReader) (int32, error) {
	var v uint32
	for i := 0; i < 5; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		v |= uint32(b&0x7F) << (7 * i)
		if b&0x80 == 0 {
			return int32(v), nil
		}
	}
	return 0, errors.New("varint too long")
}

func readString(r *bytes.Reader) (string, error) {
	n, err := readVarInt(r)
	if err != nil || n < 0 || int(n) > r.Len() {
		return "", errors.New("bad string")
	}
	b := make([]byte, n)
	r.Read(b)
	return string(b), nil
}

func readPacket(br *bufio.Reader) (int, []byte, error) {
	n, err := readVarInt(br)
	if err != nil {
		return 0, nil, err
	}
	if n < 1 || n > 8<<20 {
		return 0, nil, fmt.Errorf("packet length %d", n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(br, b); err != nil {
		return 0, nil, err
	}
	r := bytes.NewReader(b)
	id, err := readVarInt(r)
	if err != nil {
		return 0, nil, err
	}
	return int(id), b[len(b)-r.Len():], nil
}
