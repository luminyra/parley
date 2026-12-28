package native_test

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pion/turn/v5"
)

//go:embed weak-network-probe.html
var weakNetworkProbe []byte

const linkKbps = 384

type shapedDatagram struct {
	seq  int
	conn *shapedConn
	body []byte
	addr net.Addr
	due  time.Time
}

type linkMetrics struct {
	Offered, LossDrops, QueueDrops, RateWaits, Delivered, Bytes, Errors int
	FirstWriteError                                                     string `json:"FirstWriteError,omitempty"`
}

type weakLink struct {
	mu              sync.Mutex
	active          bool
	kbps, dropEvery int
	next            time.Time
	started         time.Time
	metrics         linkMetrics
	queue           chan shapedDatagram
	stopped         chan struct{}
	pending         sync.WaitGroup
}

// All TURN allocations on the impaired endpoint share one bandwidth budget.
type shapedConn struct {
	net.PacketConn
	link    *weakLink
	closed  bool // protected by link.mu
	pending sync.WaitGroup
}

func (c *shapedConn) Close() error {
	c.link.mu.Lock()
	c.closed = true
	c.link.mu.Unlock()
	// TURN can retire an allocation while other allocations on the same
	// link remain active. Finish only writes accepted for this socket.
	c.pending.Wait()
	return c.PacketConn.Close()
}

type shapedGenerator struct {
	turn.RelayAddressGenerator
	link *weakLink
}

func (g shapedGenerator) AllocatePacketConn(config turn.AllocateListenerConfig) (net.PacketConn, net.Addr, error) {
	conn, addr, err := g.RelayAddressGenerator.AllocatePacketConn(config)
	if err != nil {
		return nil, nil, err
	}
	return &shapedConn{PacketConn: conn, link: g.link}, addr, nil
}

func newWeakLink(t *testing.T, kbps, dropEvery int) *weakLink {
	t.Helper()
	if kbps < 1 || dropEvery < 1 {
		t.Fatal("invalid link profile")
	}
	w := &weakLink{kbps: kbps, dropEvery: dropEvery, queue: make(chan shapedDatagram, 128), stopped: make(chan struct{})}
	go w.writeLoop()
	t.Cleanup(func() { w.mu.Lock(); w.active = false; close(w.queue); w.mu.Unlock(); <-w.stopped })
	return w
}

func (c *shapedConn) WriteTo(data []byte, addr net.Addr) (int, error) {
	w := c.link
	w.mu.Lock()
	if c.closed {
		w.mu.Unlock()
		return 0, net.ErrClosed
	}
	if !w.active {
		restoringOrRestored := !w.started.IsZero()
		w.mu.Unlock()
		// The impairment is one-shot. After it ends no more writes can be
		// enqueued, so new direct writes can safely wait for the last shaped one.
		if restoringOrRestored {
			w.pending.Wait()
		}
		return c.PacketConn.WriteTo(data, addr)
	}
	defer w.mu.Unlock()
	w.metrics.Offered++
	seq := w.metrics.Offered
	// Repeatable loss pattern and delay sequence without a random seed or root privileges.
	if seq%w.dropEvery == 0 {
		w.metrics.LossDrops++
		return len(data), nil
	}
	now := time.Now()
	arrival := now.Add(time.Duration(5+(seq*17)%31) * time.Millisecond)
	start := arrival
	if w.next.After(start) {
		w.metrics.RateWaits++
		start = w.next
	}
	due := start.Add(time.Duration(len(data)) * 8 * time.Millisecond / time.Duration(w.kbps))
	if due.Sub(now) > 200*time.Millisecond || len(w.queue) == cap(w.queue) {
		w.metrics.QueueDrops++
		return len(data), nil
	}
	w.next = due
	w.pending.Add(1)
	c.pending.Add(1)
	w.queue <- shapedDatagram{seq, c, bytes.Clone(data), addr, due}
	return len(data), nil
}

func (w *weakLink) writeLoop() {
	defer close(w.stopped)
	for item := range w.queue {
		time.Sleep(time.Until(item.due))
		n, err := item.conn.PacketConn.WriteTo(item.body, item.addr)
		if err == nil && n != len(item.body) {
			err = io.ErrShortWrite
		}
		w.mu.Lock()
		if err != nil {
			w.metrics.Errors++
			if w.metrics.Errors == 1 {
				w.metrics.FirstWriteError = fmt.Sprintf("datagram=%d elapsed=%dms dst=%v bytes=%d/%d: %v", item.seq, time.Since(w.started).Milliseconds(), item.addr, n, len(item.body), err)
				var errno syscall.Errno
				if errors.As(err, &errno) {
					w.metrics.FirstWriteError += fmt.Sprintf(" (errno=%d)", errno)
				}
			}
		} else {
			w.metrics.Delivered++
			w.metrics.Bytes += n
		}
		w.mu.Unlock()
		item.conn.pending.Done()
		w.pending.Done()
	}
}

func TestBrowserManagedWeakNetwork(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	if chrome == "" {
		t.Skip("run test/native/run.sh for Chromium media tests")
	}
	for _, direction := range []string{"downlink", "uplink"} {
		t.Run(direction, func(t *testing.T) {
			for _, mode := range []string{"single", "low"} {
				t.Run(mode, func(t *testing.T) { testWeakNetwork(t, chrome, direction, mode) })
			}
		})
	}
}

func testWeakNetwork(t *testing.T, chrome, direction, mode string) {
	ice, w := newImpairedRelay(t, direction, linkKbps, 32)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /encoding", func(rw http.ResponseWriter, r *http.Request) { json.NewEncoder(rw).Encode(mode) })
	w.handleImpairment(mux)
	runManagedBrowserProbe(t, chrome, direction, ice, weakNetworkProbe, mux)
}

func newImpairedRelay(t *testing.T, direction string, kbps, dropEvery int) (map[string]any, *weakLink) {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	w := newWeakLink(t, kbps, dropEvery)
	generator := loopbackRelayGenerator()
	switch direction {
	case "downlink":
		// TURN client socket writes are datagrams headed to the browser.
		conn = &shapedConn{PacketConn: conn, link: w}
	case "uplink":
		// TURN allocation writes go to the media node, after TURN decapsulation.
		generator = shapedGenerator{generator, w}
	default:
		conn.Close()
		t.Fatalf("unknown impaired relay direction %q", direction)
	}
	return relayOn(t, conn, generator), w
}

func (w *weakLink) handleImpairment(mux *http.ServeMux) {
	mux.HandleFunc("POST /impair", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		if !w.started.IsZero() {
			http.Error(rw, "already started", 409)
			return
		}
		w.started = time.Now()
		w.active = true
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /restore", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		if !w.active {
			w.mu.Unlock()
			http.Error(rw, "inactive", 409)
			return
		}
		w.active = false
		w.mu.Unlock()
		// Drain shaped datagrams before the browser starts its recovery measurement.
		w.pending.Wait()
		w.mu.Lock()
		defer w.mu.Unlock()
		json.NewEncoder(rw).Encode(map[string]any{"targetKbps": w.kbps, "durationMs": time.Since(w.started).Milliseconds(), "jitterMs": []int{5, 35}, "dropEvery": w.dropEvery, "maxQueueMs": 200, "metrics": w.metrics})
	})
}
