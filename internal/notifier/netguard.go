package notifier

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Outbound requests to admin-entered URLs (SSRF guard). Every connection
// checks the address it actually dials, after DNS resolution and on every
// redirect hop, so a hostname that resolves (or later rebinds) to a private
// address is refused just like a literal one. Loopback, private, link-local,
// CGNAT and other special ranges are only reachable when the channel allows
// private network targets; multicast and unspecified addresses never are.
//
// The environment's HTTP(S)_PROXY is not used: through a proxy the panel
// could not see which address it reaches.

// ErrBlocked is returned for a refused target address.
var ErrBlocked = errors.New("refused: the address is in a private, loopback or link-local range (allow private network targets on the channel to send there)")

var extraBlocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"), // CGNAT
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), // NAT64 can reach IPv4 private ranges
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"), // 6to4 embeds IPv4 addresses
}

// privateAddr reports addresses a default channel must not reach.
func privateAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	for _, p := range extraBlocked {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// neverAddr are refused even with private targets allowed.
func neverAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsUnspecified() || ip.IsMulticast() || ip == netip.AddrFrom4([4]byte{255, 255, 255, 255})
}

// guard dials only allowed addresses.
type guard struct {
	allowPrivate bool
	// tests: which addresses count as private, and extra trusted roots
	private func(netip.Addr) bool
	roots   *x509.CertPool
}

func (g guard) check(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("refused: %q is not an IP address", host)
	}
	if neverAddr(ip) {
		return ErrBlocked
	}
	isPrivate := privateAddr
	if g.private != nil {
		isPrivate = g.private
	}
	if !g.allowPrivate && isPrivate(ip) {
		return fmt.Errorf("%w: %s", ErrBlocked, ip)
	}
	return nil
}

func (g guard) dialer() *net.Dialer {
	return &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		// called with the resolved address of every connection attempt
		Control: func(_, address string, _ syscall.RawConn) error { return g.check(address) },
	}
}

func (g guard) tlsConfig(serverName string) *tls.Config {
	return &tls.Config{ServerName: serverName, RootCAs: g.roots, MinVersion: tls.VersionTLS12}
}

// client is an HTTP client that only reaches allowed addresses and follows
// at most three redirects, each checked like the first URL.
func (g guard) client(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           g.dialer().DialContext,
		TLSClientConfig:       &tls.Config{RootCAs: g.roots, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 20 * time.Second,
		MaxIdleConns:          4,
		IdleConnTimeout:       60 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			if err := checkScheme(req.URL, g.allowPrivate); err != nil {
				return err
			}
			return nil
		},
	}
}

// checkScheme: https always; http only with private targets allowed (a LAN
// receiver without TLS). No credentials in the URL's user part.
func checkScheme(u *url.URL, allowPrivate bool) error {
	switch u.Scheme {
	case "https":
	case "http":
		if !allowPrivate {
			return errors.New("the URL must use https (plain http only with private network targets allowed)")
		}
	default:
		return errors.New("the URL must start with https://")
	}
	if u.Host == "" || u.Hostname() == "" {
		return errors.New("the URL has no host")
	}
	if u.User != nil {
		return errors.New("put no user name or password in the URL")
	}
	return nil
}

// CheckURL validates an admin-entered URL when a channel is saved. Literal
// private addresses are refused here already; host names are checked again
// at every delivery, after DNS resolution.
func CheckURL(raw string, allowPrivate bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return errors.New("not a valid URL")
	}
	if err := checkScheme(u, allowPrivate); err != nil {
		return err
	}
	return checkHost(u.Hostname(), allowPrivate)
}

// checkHost refuses literal addresses (and "localhost") outside the allowed ranges.
func checkHost(host string, allowPrivate bool) error {
	if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		if neverAddr(ip) || (!allowPrivate && privateAddr(ip)) {
			return fmt.Errorf("%w: %s", ErrBlocked, ip)
		}
		return nil
	}
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if !allowPrivate && (h == "localhost" || strings.HasSuffix(h, ".localhost")) {
		return fmt.Errorf("%w: %s", ErrBlocked, host)
	}
	return nil
}

// dialContext connects to host:port for SMTP, with the same checks.
func (g guard) dialContext(ctx context.Context, address string) (net.Conn, error) {
	return g.dialer().DialContext(ctx, "tcp", address)
}

// OutboundClient is an HTTP client with the same guard, for other features
// that call an address an admin entered (shared servers). It follows no
// redirects, so a credential in a header never goes anywhere else, and has
// no overall timeout: callers set one per request with the context (a
// WebSocket or a download runs as long as it needs). roots adds trusted CAs
// (tests); nil uses the system's.
func OutboundClient(allowPrivate bool, roots *x509.CertPool) *http.Client {
	c := guard{allowPrivate: allowPrivate, roots: roots}.client(0)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// CheckScheme is the scheme rule of CheckURL alone: https, or http with
// private targets allowed.
func CheckScheme(u *url.URL, allowPrivate bool) error { return checkScheme(u, allowPrivate) }
