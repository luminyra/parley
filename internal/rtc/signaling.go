package rtc

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/luminyra/trans/ws"
)

type signalConn struct {
	*ws.Conn
	lifetime context.Context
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
	} else {
		_ = c.WriteClose(ws.CloseNormal, "")
	}
	_ = c.Close()
}

func (n *Node) upgrade(serve func(*signalConn)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		n.mu.Lock()
		if n.lifetime.Err() != nil || len(n.slots) == cap(n.slots) {
			n.mu.Unlock()
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		n.slots <- struct{}{}
		n.mu.Unlock()
		defer func() {
			n.mu.Lock()
			<-n.slots
			if n.lifetime.Err() != nil && len(n.slots) == 0 {
				close(n.drained)
			}
			n.mu.Unlock()
		}()
		conn, err := n.signaling.Upgrade(w, r)
		if err != nil {
			return
		}
		c := &signalConn{conn, n.lifetime}
		defer c.close()
		// A silent client may never reply to the going-away frame.
		stop := context.AfterFunc(n.lifetime, func() { _ = conn.SetReadDeadline(time.Now()) })
		defer stop()
		serve(c)
	}
}

// Shutdown drains both signaling protocols, including upgraded sockets that
// HTTP shutdown cannot see. A handler may still be retiring media after close.
func (n *Node) Shutdown(ctx context.Context) error {
	if n.closeMux != nil {
		defer n.closeMux()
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
		if len(n.slots) == 0 {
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
