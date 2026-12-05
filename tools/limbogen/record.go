package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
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
	// the overworld's build range, for the room and custom limbo worlds
	MinY, Height int
	Plains       int // index of minecraft:plains in worldgen/biome

	// from the play phase, to check the limbo's chunk encoder against
	// (testdata/vanilla_chunk_<protocol>.bin.gz): the payload of the
	// level_chunk_with_light the server sent for the player's chunk, and the
	// order of the play packets up to the first chunk batch
	Chunk   []byte
	PlaySeq []int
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

	rec := &recording{Overworld: -1, Plains: -1}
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
				if err := registryInfo(payload, rec); err != nil {
					return nil, err
				}
			}
		case x.KeepAlive:
			send(x.KeepAliveAck, payload)
		case x.Ping:
			send(x.Pong, payload)
		case x.Finish:
			if rec.Overworld < 0 || rec.Height <= 0 {
				return nil, errors.New("no overworld dimension type")
			}
			if rec.Plains < 0 {
				return nil, errors.New("no plains biome")
			}
			send(x.FinishAck, nil)
			if err := recordPlay(c, br, protocol, x, rec); err != nil {
				return nil, fmt.Errorf("play: %w", err)
			}
			return rec, nil
		case x.Disconnect:
			return nil, fmt.Errorf("disconnected in configuration: %q", payload)
		}
	}
}

// registryInfo notes the overworld's index and build range from the
// dimension_type registry and the plains biome's index from worldgen/biome.
func registryInfo(p []byte, rec *recording) error {
	r := bytes.NewReader(p)
	reg, err := readString(r)
	if err != nil || reg != "minecraft:dimension_type" && reg != "minecraft:worldgen/biome" {
		return nil
	}
	n, err := readVarInt(r)
	if err != nil {
		return err
	}
	for i := 0; i < int(n); i++ {
		key, err := readString(r)
		if err != nil {
			return err
		}
		var data map[string]any
		if has, _ := r.ReadByte(); has != 0 {
			if t, err := r.ReadByte(); err != nil || t != 10 { // network NBT: unnamed root compound
				return fmt.Errorf("%s: %s is not a compound", reg, key)
			}
			v, err := readNBT(r, 10, 0)
			if err != nil {
				return fmt.Errorf("%s: %s: %w", reg, key, err)
			}
			data = v.(map[string]any)
		}
		switch {
		case reg == "minecraft:worldgen/biome" && key == "minecraft:plains":
			rec.Plains = i
		case reg == "minecraft:dimension_type" && key == "minecraft:overworld":
			rec.Overworld = i
			minY, ok1 := data["min_y"].(int32)
			height, ok2 := data["height"].(int32)
			if !ok1 || !ok2 || height <= 0 || height%16 != 0 || minY%16 != 0 {
				return fmt.Errorf("overworld: min_y %v, height %v", data["min_y"], data["height"])
			}
			rec.MinY, rec.Height = int(minY), int(height)
		}
	}
	return nil
}

// recordPlay follows the play phase until the server sent its first chunk
// batch and keeps the chunk the player stands in.
func recordPlay(c net.Conn, br *bufio.Reader, protocol int32, x ids, rec *recording) error {
	send := func(id int, payload []byte) {
		c.Write(frame(id, payload))
	}
	var chunks [][]byte
	px, pz, havePos := 0, 0, false
	for {
		id, payload, err := readPacket(br)
		if err != nil {
			return err
		}
		if len(rec.PlaySeq) < 200 {
			rec.PlaySeq = append(rec.PlaySeq, id)
		}
		switch id {
		case x.PlayKeepAlive:
			send(x.PlayKeepAliveAck, payload)
		case x.PlayPosition:
			// the teleport is not acknowledged (26.3 changed that packet); the
			// server sends the first chunks anyway
			r := bytes.NewReader(payload)
			if protocol >= 768 {
				readVarInt(r) // teleport id
			}
			var f [3]float64
			for i := range f {
				var b [8]byte
				io.ReadFull(r, b[:])
				f[i] = math.Float64frombits(binary.BigEndian.Uint64(b[:]))
			}
			px, pz, havePos = int(math.Floor(f[0]))>>4, int(math.Floor(f[2]))>>4, true
		case x.PlayChunk:
			chunks = append(chunks, payload)
		case x.PlayBatchEnd:
			if !havePos {
				return errors.New("no player position before the first chunk batch")
			}
			for _, ch := range chunks {
				if len(ch) >= 8 && int(int32(binary.BigEndian.Uint32(ch))) == px && int(int32(binary.BigEndian.Uint32(ch[4:]))) == pz {
					rec.Chunk = ch
					return nil
				}
			}
			return fmt.Errorf("the first batch (%d chunks) has no chunk at %d,%d", len(chunks), px, pz)
		case x.PlayDisconnect:
			return fmt.Errorf("disconnected: %q", payload)
		}
	}
}

// readNBT reads one tag payload of type t (lists and compounds as []any and
// map[string]any; arrays are skipped).
func readNBT(r *bytes.Reader, t byte, depth int) (any, error) {
	if depth > 64 {
		return nil, errors.New("NBT nested too deep")
	}
	var b [8]byte
	read := func(n int) ([]byte, error) {
		_, err := io.ReadFull(r, b[:n])
		return b[:n], err
	}
	switch t {
	case 1:
		v, err := r.ReadByte()
		return int8(v), err
	case 2:
		v, err := read(2)
		return int16(binary.BigEndian.Uint16(v)), err
	case 3:
		v, err := read(4)
		return int32(binary.BigEndian.Uint32(v)), err
	case 4:
		v, err := read(8)
		return int64(binary.BigEndian.Uint64(v)), err
	case 5:
		v, err := read(4)
		return math.Float32frombits(binary.BigEndian.Uint32(v)), err
	case 6:
		v, err := read(8)
		return math.Float64frombits(binary.BigEndian.Uint64(v)), err
	case 8:
		v, err := read(2)
		if err != nil {
			return nil, err
		}
		s := make([]byte, binary.BigEndian.Uint16(v))
		_, err = io.ReadFull(r, s)
		return string(s), err
	case 9:
		et, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		v, err := read(4)
		if err != nil {
			return nil, err
		}
		n := int(int32(binary.BigEndian.Uint32(v)))
		if n < 0 || n > r.Len() {
			return nil, errors.New("bad list length")
		}
		out := make([]any, 0, n)
		for i := 0; i < n; i++ {
			e, err := readNBT(r, et, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, e)
		}
		return out, nil
	case 10:
		m := map[string]any{}
		for {
			et, err := r.ReadByte()
			if err != nil {
				return nil, err
			}
			if et == 0 {
				return m, nil
			}
			name, err := readNBT(r, 8, depth)
			if err != nil {
				return nil, err
			}
			v, err := readNBT(r, et, depth+1)
			if err != nil {
				return nil, err
			}
			m[name.(string)] = v
		}
	case 7, 11, 12:
		v, err := read(4)
		if err != nil {
			return nil, err
		}
		n := int64(int32(binary.BigEndian.Uint32(v)))
		size := map[byte]int64{7: 1, 11: 4, 12: 8}[t]
		if n < 0 || n*size > int64(r.Len()) {
			return nil, errors.New("bad array length")
		}
		_, err = r.Seek(n*size, io.SeekCurrent)
		return nil, err
	}
	return nil, fmt.Errorf("unknown NBT tag %d", t)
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
