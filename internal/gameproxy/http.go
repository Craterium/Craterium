package gameproxy

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strings"
	"time"
)

// HTTP on the Minecraft port. Some plugins serve a resource pack or a web
// page on the server's own game port: they tell an HTTP request from a
// Minecraft handshake by its first bytes. Behind the panel's proxy, players
// and browsers reach only the proxy, so an HTTP request is routed like a
// login, by its Host header to the server with that hostname, and passed on
// unchanged while the server runs.

// maxHTTPHead bounds the request line and headers read to find Host.
const maxHTTPHead = 16 << 10

var httpMethods = []string{"GET ", "HEAD ", "POST ", "PUT ", "DELETE ", "OPTIONS ", "PATCH "}

// looksHTTP reports whether a connection starts with an HTTP request. A
// Minecraft handshake cannot: its first byte is the packet length and its
// second the packet id 0x00, while every method is two letters at least.
func looksHTTP(br *bufio.Reader) bool {
	// one byte first: a legacy ping (0xFE) waits for an answer after it
	if b, err := br.Peek(1); err != nil || !strings.ContainsRune("GHPDO", rune(b[0])) {
		return false
	}
	b, _ := br.Peek(8) // every method with its space is shorter
	for _, m := range httpMethods {
		if bytes.HasPrefix(b, []byte(m)) {
			return true
		}
	}
	return false
}

// readHTTPHead reads the request line and headers, and returns them with
// the Host header's value.
func readHTTPHead(br *bufio.Reader) (head []byte, host string, err error) {
	for {
		line, err := br.ReadSlice('\n')
		if err != nil {
			return nil, "", err
		}
		head = append(head, line...)
		if len(head) > maxHTTPHead {
			return nil, "", fmt.Errorf("request head over %d bytes", maxHTTPHead)
		}
		t := bytes.TrimRight(line, "\r\n")
		if len(t) == 0 {
			return head, host, nil
		}
		if k, v, ok := bytes.Cut(t, []byte(":")); ok && host == "" && strings.EqualFold(string(bytes.TrimSpace(k)), "host") {
			host = string(bytes.TrimSpace(v))
		}
	}
}

// httpError answers an HTTP request the proxy cannot pass on.
func httpError(conn net.Conn, code int, msg string) {
	status := map[int]string{400: "Bad Request", 403: "Forbidden", 404: "Not Found", 502: "Bad Gateway", 503: "Service Unavailable"}[code]
	body := msg + "\n"
	fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Type: text/plain; charset=utf-8\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", code, status, len(body), body)
}

// serveHTTP routes an HTTP request that came in on the Minecraft port.
func (p *Proxy) serveHTTP(conn net.Conn, br *bufio.Reader, client netip.AddrPort, ip netip.Addr) {
	head, rawHost, err := readHTTPHead(br)
	if err != nil {
		return
	}
	host := RouteHost(rawHost)
	if host == "" {
		httpError(conn, 400, "No Host header.")
		return
	}
	if _, banned := p.bans.Banned(ip, ""); banned {
		httpError(conn, 403, "Banned.")
		return
	}
	t, ok := p.dir.Lookup(host)
	if !ok {
		httpError(conn, 404, "There is no server at "+host+".")
		return
	}
	if _, banned := p.bans.Banned(ip, t.ServerID); banned {
		httpError(conn, 403, "Banned.")
		return
	}
	if t.State != StateRunning {
		httpError(conn, 503, t.Name+" is offline.")
		return
	}
	backend, err := p.dial(t)
	if err != nil {
		httpError(conn, 502, t.Name+" is not reachable right now.")
		p.log.Warn("backend unreachable", "server", t.ServerID, "err", err)
		return
	}
	defer backend.Close()

	var out []byte
	if t.ProxyProtocol {
		out = ProxyHeaderV2(client, addrOf(conn.LocalAddr()))
	}
	out = append(out, head...)
	if n := br.Buffered(); n > 0 {
		b, _ := br.Peek(n)
		out = append(out, b...)
		_, _ = br.Discard(n)
	}
	if _, err := backend.Write(out); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	done := make(chan struct{}, 2)
	go func() { io.Copy(backend, conn); closeWrite(backend); done <- struct{}{} }()
	go func() { io.Copy(conn, backend); closeWrite(conn); done <- struct{}{} }()
	<-done
	select { // let the other direction finish its answer
	case <-done:
	case <-time.After(30 * time.Second):
	}
}

// dial connects to a server's backend.
func (p *Proxy) dial(t Target) (net.Conn, error) {
	if t.Dial != nil {
		ctx, cancel := context.WithTimeout(context.Background(), dialTimeout+10*time.Second)
		defer cancel()
		return t.Dial(ctx)
	}
	return net.DialTimeout("tcp", t.Addr, dialTimeout)
}
