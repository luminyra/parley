package native

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"syscall"
	"time"
)

var errPublicHTTP = errors.New("plain HTTP to a public RTC address refused: use https, or set PARLEY_RTC_ALLOW_PUBLIC_HTTP=true")

// The shared address space of RFC 6598 is not routed publicly. Overlay networks
// such as Tailscale number their hosts from it.
var sharedSpace = netip.MustParsePrefix("100.64.0.0/10")

func isPrivate(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || sharedSpace.Contains(ip)
}

// publicHTTP reports a node URL that would certainly send its key in the clear
// over a public network. Names are checked when they are dialed.
func publicHTTP(u *url.URL) bool {
	ip, err := netip.ParseAddr(u.Hostname())
	return u.Scheme == "http" && err == nil && !isPrivate(ip)
}

func newHTTPClient(transport http.RoundTripper) *http.Client {
	return &http.Client{Timeout: 4 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// privateTransport connects only to loopback and private addresses. It checks
// the address being dialed, so a name cannot resolve to one and connect to
// another. It uses no proxy, which would hide the address.
func privateTransport() *http.Transport {
	var once sync.Once
	dialer := &net.Dialer{Timeout: 4 * time.Second, KeepAlive: 30 * time.Second, ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
		if a, err := netip.ParseAddrPort(address); err == nil && isPrivate(a.Addr()) {
			return nil
		}
		once.Do(func() { slog.Error("RTC node unreachable", "error", errPublicHTTP) })
		return errPublicHTTP
	}}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.DialContext = dialer.DialContext
	return t
}
