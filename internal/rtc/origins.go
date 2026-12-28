package rtc

import (
	"errors"
	"net"
	"net/url"
	"strings"
)

// SetBrowserOrigins configures additional, exact browser origins before serving.
// Non-browser clients still need a valid one-time ticket.
func (n *Node) SetBrowserOrigins(list string) error {
	origins := make(map[string]struct{})
	if list != "" {
		for _, item := range strings.Split(list, ",") {
			origin := strings.TrimSpace(item)
			u, err := url.Parse(origin)
			if err != nil || u.Hostname() == "" || u.User != nil || origin != u.Scheme+"://"+u.Host || strings.ContainsAny(origin, "*?#") {
				return errors.New("RTC browser origins must be exact origins")
			}
			ip := net.ParseIP(u.Hostname())
			local := u.Hostname() == "localhost" || ip.IsLoopback()
			if u.Scheme != "app" && u.Scheme != "https" && !(local && u.Scheme == "http") {
				return errors.New("RTC browser origins require HTTPS, a packaged app origin or loopback HTTP")
			}
			origins[origin] = struct{}{}
		}
	}
	n.browserOrigins = origins
	return nil
}

func (n *Node) allowsOrigin(origin string) bool {
	_, allowed := n.browserOrigins[origin]
	return origin == n.origin || allowed
}
