package native_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestWeakLinkReportsRealUDPWriteError(t *testing.T) {
	c, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	w := newWeakLink(t, 1_000_000, 32)
	shaped := &shapedConn{PacketConn: c, link: w}
	mux := http.NewServeMux()
	w.handleImpairment(mux)
	mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/impair", nil))
	// IPv4 supports at most 65,507 UDP payload bytes. The first two writes
	// are accepted by the shaper and rejected by the actual loopback socket.
	for _, size := range []int{65508, 65509, 1} {
		if n, err := shaped.WriteTo(make([]byte, size), c.LocalAddr()); err != nil || n != size {
			t.Fatalf("enqueue %d: %d %v", size, n, err)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/restore", nil))
	var report struct{ Metrics linkMetrics }
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	m := report.Metrics
	if m.Offered != 3 || m.Errors != 2 || m.Delivered != 1 || m.Bytes != 1 || m.QueueDrops+m.LossDrops != 0 {
		t.Fatalf("metrics: %+v", m)
	}
	for _, field := range []string{"datagram=1 ", "dst=" + c.LocalAddr().String(), "bytes=0/65508", fmt.Sprintf("errno=%d", syscall.EMSGSIZE)} {
		if !strings.Contains(m.FirstWriteError, field) {
			t.Fatalf("missing %q in %q", field, m.FirstWriteError)
		}
	}
}

func TestWeakLinkCloseDrainsAcceptedDatagram(t *testing.T) {
	sender, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sender.Close() })
	receiver, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { receiver.Close() })
	if err := receiver.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		w := newWeakLink(t, linkKbps, 32)
		w.started = time.Now()
		w.active = true
		c := shapedConn{PacketConn: sender, link: w}
		if _, err := c.WriteTo([]byte("in flight"), receiver.LocalAddr()); err != nil {
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		if n, err := c.WriteTo([]byte("after close"), receiver.LocalAddr()); n != 0 || !errors.Is(err, net.ErrClosed) {
			t.Fatalf("write after close: %d %v", n, err)
		}
		w.pending.Wait()
		if m := w.metrics; m.Offered != 1 || m.Delivered != 1 || m.Errors != 0 {
			t.Fatalf("close before queued delivery: %+v", m)
		}
		buf := make([]byte, 32)
		n, _, err := receiver.ReadFrom(buf)
		if err != nil || string(buf[:n]) != "in flight" {
			t.Fatalf("received %q: %v", buf[:n], err)
		}
	})
}

type blockedDatagramConn struct {
	net.PacketConn
	entered, release chan struct{}
	delivered        chan string
}

func (c blockedDatagramConn) WriteTo(data []byte, _ net.Addr) (int, error) {
	if string(data) == "queued" {
		close(c.entered)
		<-c.release
	}
	c.delivered <- string(data)
	return len(data), nil
}

func TestWeakLinkRestoreDrainsBeforeDirectWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWeakLink(t, linkKbps, 32)
		mux := http.NewServeMux()
		w.handleImpairment(mux)
		impair := httptest.NewRecorder()
		mux.ServeHTTP(impair, httptest.NewRequest(http.MethodPost, "/impair", nil))
		if impair.Code != http.StatusNoContent {
			t.Fatalf("impair: %v", impair.Code)
		}
		c := blockedDatagramConn{entered: make(chan struct{}), release: make(chan struct{}), delivered: make(chan string, 3)}
		shaped := &shapedConn{PacketConn: c, link: w}
		shaped.WriteTo([]byte("queued"), nil)
		<-c.entered
		restored := make(chan int, 1)
		go func() {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/restore", nil))
			restored <- rec.Code
		}()
		synctest.Wait()
		go shaped.WriteTo([]byte("during restore"), nil)
		synctest.Wait()
		premature := len(c.delivered) > 0 || len(restored) > 0
		close(c.release)
		if code := <-restored; code != http.StatusOK {
			t.Fatalf("restore: %v", code)
		}
		synctest.Wait()
		shaped.WriteTo([]byte("after restore"), nil)
		close(c.delivered)
		var got []string
		for data := range c.delivered {
			got = append(got, data)
		}
		if premature || !slices.Equal(got, []string{"queued", "during restore", "after restore"}) {
			t.Fatalf("premature delivery or restore=%v, datagrams=%q", premature, got)
		}
		if w.metrics.Offered != 1 || w.metrics.Delivered != 1 {
			t.Fatalf("impairment metrics: %+v", w.metrics)
		}
	})
}
