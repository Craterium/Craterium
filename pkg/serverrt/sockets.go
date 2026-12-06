package serverrt

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

// Listener is a port a running server listens on: its game port, or one a
// plugin or mod opened (a web map, voice chat, RCON).
type Listener struct {
	Port     int    `json:"port"`
	Protocol string `json:"protocol"` // tcp, udp
	// Loopback: bound to 127.0.0.1 or ::1 only, so nothing outside the
	// server's own machine (or container) reaches it.
	Loopback bool `json:"loopback"`
}

// containerSockets reads the listening sockets of a container's network
// namespace (it holds only the server's sockets).
func containerSockets(ctx context.Context, dc *dockerapi.Client, container string) ([]Listener, error) {
	// `head` prints every file under a "==> name <==" header (coreutils and
	// busybox alike); a missing tcp6 only goes to stderr
	var out bytes.Buffer
	_, xerr := dc.Exec(ctx, container, dockerapi.ExecConfig{
		Cmd: []string{"head", "-n", "4096", "/proc/net/tcp", "/proc/net/tcp6", "/proc/net/udp", "/proc/net/udp6"},
	}, nil, &limitWriter{w: &out, n: 4 << 20}, io.Discard)
	if xerr == nil && out.Len() > 0 {
		return parseHeadProcNet(out.Bytes()), nil
	}
	// an image without head: the panel can read the container's sockets
	// through its init process when it shares the host's PID namespace
	if info, err := dc.Inspect(ctx, container); err == nil && info.State.Pid > 0 {
		if ls, err := netnsPorts(info.State.Pid); err == nil {
			return ls, nil
		}
	}
	if xerr == nil {
		xerr = errors.New("no output")
	}
	return nil, fmt.Errorf("reading the container's sockets: %w", xerr)
}

type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		_, _ = l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}

// parseHeadProcNet splits the output of `head /proc/net/tcp ...`.
func parseHeadProcNet(b []byte) []Listener {
	sections := map[string][]byte{}
	cur := ""
	for line := range bytes.Lines(b) {
		t := bytes.TrimSpace(line)
		if bytes.HasPrefix(t, []byte("==> /proc/net/")) && bytes.HasSuffix(t, []byte(" <==")) {
			cur = string(t[len("==> /proc/net/") : len(t)-len(" <==")])
			continue
		}
		if cur != "" {
			sections[cur] = append(sections[cur], line...)
		}
	}
	var ls []Listener
	for _, f := range []string{"tcp", "tcp6", "udp", "udp6"} {
		ls = append(ls, parseProcNet(sections[f], strings.TrimSuffix(f, "6"))...)
	}
	return mergeListeners(ls)
}

// dockerDNS is 127.0.0.11, where Docker's embedded DNS listens inside every
// container on a user-defined network.
const dockerDNS = "0B00007F"

// parseProcNet reads a /proc/net/{tcp,udp}[6] table: listening TCP sockets
// and unconnected UDP sockets.
func parseProcNet(b []byte, proto string) []Listener {
	var out []Listener
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 10 || f[0] == "sl" {
			continue
		}
		local, remote, st := f[1], f[2], f[3]
		if proto == "tcp" && st != "0A" { // LISTEN
			continue
		}
		if proto == "udp" && (st != "07" || !strings.HasSuffix(remote, ":0000")) {
			continue // connected: a DNS lookup or a client
		}
		addr, port, ok := strings.Cut(local, ":")
		if !ok || addr == dockerDNS {
			continue
		}
		p, err := strconv.ParseUint(port, 16, 16)
		if err != nil || p == 0 {
			continue
		}
		out = append(out, Listener{Port: int(p), Protocol: proto, Loopback: loopbackHex(addr)})
	}
	return out
}

// loopbackHex reports whether a /proc/net address (hex, 32-bit words in host
// byte order) is 127.0.0.0/8, ::1 or ::ffff:127.x.
func loopbackHex(addr string) bool {
	raw, err := hex.DecodeString(addr)
	if err != nil {
		return false
	}
	// each 32-bit word is little-endian on every platform Craterium supports
	for w := 0; w+4 <= len(raw); w += 4 {
		raw[w], raw[w+1], raw[w+2], raw[w+3] = raw[w+3], raw[w+2], raw[w+1], raw[w]
	}
	switch len(raw) {
	case 4:
		return raw[0] == 127
	case 16:
		zero10 := bytes.Equal(raw[:10], make([]byte, 10))
		if zero10 && raw[10] == 0xff && raw[11] == 0xff {
			return raw[12] == 127
		}
		return bytes.Equal(raw, append(make([]byte, 15), 1))
	}
	return false
}

// mergeListeners folds IPv4 and IPv6 sockets on the same port into one: it is
// loopback-only when every socket is.
func mergeListeners(ls []Listener) []Listener {
	out := []Listener{}
	idx := map[string]int{}
	for _, l := range ls {
		k := fmt.Sprint(l.Port, l.Protocol)
		if j, ok := idx[k]; ok {
			out[j].Loopback = out[j].Loopback && l.Loopback
			continue
		}
		idx[k] = len(out)
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b Listener) int {
		if a.Port != b.Port {
			return a.Port - b.Port
		}
		return strings.Compare(a.Protocol, b.Protocol)
	})
	return out
}
