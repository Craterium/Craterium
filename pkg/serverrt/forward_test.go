package serverrt

import (
	"bufio"
	"fmt"
	"net"
	"testing"
	"time"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func TestForwardTCP(t *testing.T) {
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		for {
			c, err := backend.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, _ := bufio.NewReader(c).ReadString('\n')
				fmt.Fprintf(c, "echo %s", line)
			}()
		}
	}()

	port := freePort(t)
	f, err := forwardTCP(port, backend.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := forwardTCP(port, backend.Addr().String()); err == nil {
		t.Fatal("a second forwarder got the same port")
	}
	c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprint(c, "hello\n")
	got, err := bufio.NewReader(c).ReadString('\n')
	if err != nil || got != "echo hello\n" {
		t.Fatalf("got %q, %v", got, err)
	}
	c.Close()

	// closing frees the port and ends open connections
	c2, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	f.Close()
	_ = c2.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c2.Read(make([]byte, 1)); err == nil {
		t.Error("a connection outlived its forwarder")
	}
	if _, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second); err == nil {
		t.Error("the port is still open after Close")
	}
}

func TestForwardUDP(t *testing.T) {
	backend, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := backend.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = backend.WriteTo(append([]byte("echo "), buf[:n]...), addr)
		}
	}()

	pc, err := net.ListenPacket("udp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	pc.Close()
	f, err := forwardUDP(port, backend.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	// two clients each get their own answers
	for _, msg := range []string{"a", "b"} {
		c, err := net.Dial("udp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		for range 2 {
			if _, err := c.Write([]byte(msg)); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 100)
			n, err := c.Read(buf)
			if err != nil || string(buf[:n]) != "echo "+msg {
				t.Fatalf("client %s got %q, %v", msg, buf[:n], err)
			}
		}
	}
	if n := len(f.(*udpForward).clients); n != 2 {
		t.Errorf("%d client relays, want 2", n)
	}
}

func TestForwardable(t *testing.T) {
	s := &Server{Port: 30000, ExtraPorts: []Port{{Port: 8123, Protocol: "tcp"}}}
	for _, c := range []struct {
		l    Listener
		want bool
	}{
		{Listener{Port: 8100, Protocol: "tcp"}, true},   // BlueMap
		{Listener{Port: 24454, Protocol: "udp"}, true},  // Simple Voice Chat
		{Listener{Port: 30000, Protocol: "tcp"}, false}, // the game port: the proxy's
		{Listener{Port: 8123, Protocol: "tcp"}, false},  // an extra port: Docker publishes it
		{Listener{Port: 8123, Protocol: "udp"}, true},   // ... over TCP only
		{Listener{Port: 80, Protocol: "tcp"}, false},    // privileged
		{Listener{Port: 41000, Protocol: "udp"}, false}, // a client's socket
		{Listener{Port: 41000, Protocol: "tcp"}, true},  // listening is on purpose
	} {
		if got := forwardable(s, c.l, map[string]bool{"8123/tcp": true}); got != c.want {
			t.Errorf("%+v: got %v, want %v", c.l, got, c.want)
		}
	}
}
