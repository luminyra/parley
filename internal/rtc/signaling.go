package rtc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"time"

	"github.com/luminyra/trans/ws"
)

const (
	// Sockets that have not shown a valid ticket wait in a pool of their own, so
	// strangers cannot take the places of the peers. A client sends its ticket
	// as soon as the socket opens.
	maxPending       = 64
	maxPendingPerIP  = 16
	admissionTimeout = 5 * time.Second
	maxSeats         = 128
)

type signalConn struct {
	*ws.Conn
	lifetime context.Context
	key      string // address its pending socket is counted under
	seated   bool   // counted in Node.seats rather than Node.pending, guarded by Node.mu
	resumed  bool   // passed to a peer that has a seat, in neither count
	full     bool   // refused for want of a seat
}

func (c *signalConn) send(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.WriteMessage(ws.Text, data)
}

func (c *signalConn) receive(v any) error {
	// Check after the caller sets its deadline so a new timeout cannot
	// overwrite the shutdown interrupt and leave a read blocked.
	if err := c.lifetime.Err(); err != nil {
		return err
	}
	_, data, err := c.ReadMessage()
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func (c *signalConn) close() {
	if c.lifetime.Err() != nil {
		_ = c.WriteClose(ws.CloseGoingAway, "server shutting down")
	} else if c.full {
		_ = c.WriteClose(ws.CloseTryAgainLater, "busy")
	} else {
		_ = c.WriteClose(ws.CloseNormal, "")
	}
	_ = c.Close()
}

// SetTrustedProxies names the proxies whose X-Forwarded-For is believed when
// sockets are counted per address. Configure it before serving.
func (n *Node) SetTrustedProxies(prefixes []netip.Prefix) { n.trustedProxies = prefixes }

// admissionKey is the address whose pending sockets count together, or empty if
// the peer may be a proxy that carries many clients. IPv6 clients hold a /64.
func (n *Node) admissionKey(remote string) string {
	peer, err := netip.ParseAddrPort(remote)
	if err != nil {
		return ""
	}
	ip := peer.Addr().Unmap().WithZone("")
	if len(n.trustedProxies) == 0 && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()) {
		return ""
	}
	for _, p := range n.trustedProxies {
		if p.Contains(ip) {
			return "" // The proxy named no client.
		}
	}
	if ip.Is6() {
		block, _ := ip.Prefix(64)
		return block.String()
	}
	return ip.String()
}

// waitLocked counts a new socket as pending, or refuses it.
func (n *Node) waitLocked(key string) bool {
	if n.lifetime.Err() != nil || n.pending >= n.maxPending || key != "" && n.pendingByIP[key] >= maxPendingPerIP {
		return false
	}
	n.pending++
	if key != "" {
		n.pendingByIP[key]++
	}
	return true
}

func (n *Node) stopWaitingLocked(key string) {
	n.pending--
	if key == "" {
		return
	}
	if n.pendingByIP[key]--; n.pendingByIP[key] == 0 {
		delete(n.pendingByIP, key)
	}
}

// seatLocked gives a socket that showed a valid ticket a peer's place. A peer
// that replaces its own connection does not wait for the old one to leave.
func (n *Node) seatLocked(c *signalConn, replaces bool) bool {
	if n.seats >= n.maxSeats && !replaces {
		c.full = true
		return false
	}
	n.stopWaitingLocked(c.key)
	c.seated = true
	n.seats++
	return true
}

func (n *Node) upgrade(serve func(*signalConn)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := &signalConn{lifetime: n.lifetime, key: n.admissionKey(r.RemoteAddr)}
		n.mu.Lock()
		ok := n.waitLocked(c.key)
		n.mu.Unlock()
		if !ok {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		defer func() {
			if c.resumed {
				return
			}
			n.mu.Lock()
			if c.seated {
				n.seats--
			} else {
				n.stopWaitingLocked(c.key)
			}
			if n.lifetime.Err() != nil && n.seats+n.pending == 0 {
				close(n.drained)
			}
			n.mu.Unlock()
		}()
		conn, err := n.signaling.Upgrade(w, r)
		if err != nil {
			return
		}
		c.Conn = conn
		defer c.close()
		// A silent client may never reply to the going-away frame.
		stop := context.AfterFunc(n.lifetime, func() { _ = conn.SetReadDeadline(time.Now()) })
		defer stop()
		_ = c.SetReadDeadline(time.Now().Add(admissionTimeout))
		serve(c)
	}
}

// Shutdown drains both signaling protocols, including upgraded sockets that
// HTTP shutdown cannot see. A handler may still be retiring media after close.
func (n *Node) Shutdown(ctx context.Context) error {
	if n.closeMux != nil {
		defer n.closeMux()
	}
	if n.speech != nil {
		defer n.stopSpeech(ctx)
	}
	n.signaling.Drain()
	n.mu.Lock()
	if n.lifetime.Err() == nil {
		n.cancel()
		clear(n.tickets)
		clear(n.rooms)
		for _, r := range n.v2Rooms {
			for id := range r.tickets {
				n.cancelTicketLocked(r, id)
			}
			n.pruneManagedLocked(r)
		}
		if n.seats+n.pending == 0 {
			close(n.drained)
		}
	}
	n.mu.Unlock()
	if err := n.signaling.Shutdown(ctx); err != nil {
		return err
	}
	select {
	case <-n.drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
