package native_test

import (
	_ "embed"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"
)

//go:embed resume-probe.html
var resumeProbe []byte

// brokenPath forwards TCP connections until it is cut, and none for a while after.
type brokenPath struct {
	net.Listener
	target string
	mu     sync.Mutex
	conns  []net.Conn
	until  time.Time
}

func (p *brokenPath) serve() {
	for {
		in, err := p.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		target, down := p.target, time.Now().Before(p.until)
		p.mu.Unlock()
		out, err := net.Dial("tcp", target)
		if err != nil || down {
			in.Close()
			if err == nil {
				out.Close()
			}
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, in, out)
		p.mu.Unlock()
		for _, pair := range [][2]net.Conn{{in, out}, {out, in}} {
			go func() {
				_, _ = io.Copy(pair[0], pair[1])
				pair[0].Close()
				pair[1].Close()
			}()
		}
	}
}

// cut resets every connection, as a lost path does: no close frame gets through.
func (p *brokenPath) cut(down time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.until = time.Now().Add(down)
	for _, c := range p.conns {
		_ = c.(*net.TCPConn).SetLinger(0)
		c.Close()
	}
	p.conns = nil
}

func TestBrowserManagedResume(t *testing.T) {
	chrome := os.Getenv("PARLEY_TEST_CHROME")
	if chrome == "" {
		t.Skip("run test/native/run.sh for Chromium media tests")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	path := &brokenPath{Listener: listener}
	defer listener.Close()
	defer path.cut(0)
	go path.serve()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /signal-path", func(w http.ResponseWriter, r *http.Request) {
		path.mu.Lock()
		path.target = r.Host
		path.mu.Unlock()
		_, _ = io.WriteString(w, listener.Addr().String())
	})
	mux.HandleFunc("POST /cut", func(http.ResponseWriter, *http.Request) { path.cut(1500 * time.Millisecond) })
	runMeetingProbe(t, chrome, "direct", nil, resumeProbe, mux, []string{"host", "member"}, 30*time.Second)
}
