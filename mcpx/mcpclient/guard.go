package mcpclient

import (
	"context"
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

// Guard: what the client may reach. The servers' URLs (and the OAuth metadata's) come from users
// and from the servers themselves: without it a URL would make the project's server request its
// own network (SSRF).
type Guard struct {
	// AllowHTTP permits plain http:// URLs (a dev site's fakes); https only otherwise.
	AllowHTTP bool
	// Allow: an address may be dialed (nil: Public). Checked for every connection after DNS
	// resolution, so a name resolving to an internal address, a redirect to one and a DNS change
	// between the check and the dial are all refused.
	Allow func(netip.Addr) bool
}

// ErrRefused: a URL or an address the Guard does not allow.
var ErrRefused = errors.New("mcp: address not allowed")

func (g Guard) allow(a netip.Addr) bool {
	if g.Allow != nil {
		return g.Allow(a.Unmap())
	}
	return Public(a)
}

// CheckURL: an absolute http(s) URL the guard allows — https (http with AllowHTTP), a host, no
// user info, an IP literal only when allowed. Names are checked when dialed.
func (g Guard) CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" || u.Opaque != "" {
		return fmt.Errorf("%w: %q is not an absolute URL", ErrRefused, raw)
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
	case "http":
		if !g.AllowHTTP {
			return fmt.Errorf("%w: %s is not https", ErrRefused, u.Redacted())
		}
	default:
		return fmt.Errorf("%w: the scheme %q", ErrRefused, u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("%w: user info in the URL", ErrRefused)
	}
	if a, err := netip.ParseAddr(strings.Trim(u.Hostname(), "[]")); err == nil && !g.allow(a) {
		return fmt.Errorf("%w: %s", ErrRefused, a)
	}
	return nil
}

// DialContext dials only allowed addresses (the resolved one: a name of an internal address is
// refused).
func (g Guard) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				host = address
			}
			a, err := netip.ParseAddr(host)
			if err != nil || !g.allow(a) {
				return fmt.Errorf("%w: %s", ErrRefused, host)
			}
			return nil
		}}
	return d.DialContext(ctx, network, addr)
}

// maxRedirects a request follows.
const maxRedirects = 5

// client: the HTTP client of the guard — dials through DialContext (no proxy: a proxy's dial
// would be the one checked), follows a few redirects to allowed URLs only, never downgrading
// https; bodies limited to max.
func (g Guard) client(base http.RoundTripper, max int64) *http.Client {
	if base == nil {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.Proxy = nil
		t.DialContext = g.DialContext
		t.DialTLSContext = nil
		t.MaxIdleConnsPerHost = 4
		base = t
	}
	return &http.Client{
		Transport: limitTransport{base: base, max: max},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return fmt.Errorf("mcp: more than %d redirects", maxRedirects)
			}
			if via[len(via)-1].URL.Scheme == "https" && req.URL.Scheme != "https" {
				return fmt.Errorf("%w: a redirect from https to %s", ErrRefused, req.URL.Scheme)
			}
			return g.CheckURL(req.URL.String())
		},
	}
}

// Public: an address of the internet — never a private, loopback, link-local, multicast,
// unspecified or other special-purpose one (RFC 6890 and the IANA registries' non-global ranges).
func Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsMulticast() || a.IsUnspecified() || a.IsInterfaceLocalMulticast() {
		return false
	}
	for _, p := range nonGlobal {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

var nonGlobal = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("198.18.0.0/15"), netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("255.255.255.255/32"),
	netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("100::/64"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"), netip.MustParsePrefix("fc00::/7"),
}
