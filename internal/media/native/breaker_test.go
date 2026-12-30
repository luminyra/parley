package native

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/resil"
)

func TestFailingNodeIsSuspended(t *testing.T) {
	var calls, status atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(int(status.Load()))
	}))
	defer server.Close()
	c, err := New(server.URL, strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	// A refusal is an answer: it never suspends the node.
	status.Store(http.StatusConflict)
	for range 20 {
		if err := c.Close(t.Context(), media.Room{SessionID: "room"}); errors.Is(err, resil.ErrOpen) {
			t.Fatal("refusals suspended the node")
		}
	}
	status.Store(http.StatusInternalServerError)
	for range 20 {
		_ = c.Close(t.Context(), media.Room{SessionID: "room"})
	}
	if got := calls.Load(); got != 25 {
		t.Fatalf("%d calls reached a failing node, want 25", got)
	}
	if err := c.Ready(t.Context(), defaultNode); !errors.Is(err, resil.ErrOpen) {
		t.Fatalf("Ready() = %v while suspended", err)
	}
	if err := c.Ready(t.Context(), "unknown"); err == nil {
		t.Fatal("unknown node is ready")
	}
}

func TestSuspendedNodeIsProbedAfterCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		healthy := false
		var paths []string
		c, err := New("http://node.invalid", strings.Repeat("k", 32))
		if err != nil {
			t.Fatal(err)
		}
		c.nodes[defaultNode].http.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			paths = append(paths, r.URL.Path)
			w := httptest.NewRecorder()
			if !healthy {
				return nil, errors.New("connection refused")
			}
			return w.Result(), nil
		})
		for range 5 {
			_ = c.Close(t.Context(), media.Room{SessionID: "room"})
		}
		if err := c.Ready(t.Context(), defaultNode); !errors.Is(err, resil.ErrOpen) || len(paths) != 5 {
			t.Fatalf("probed before the cooldown: %v %v", err, paths)
		}
		time.Sleep(5 * time.Second)
		healthy = true
		if err := c.Ready(t.Context(), defaultNode); err != nil || paths[len(paths)-1] != "/v1/snapshot" {
			t.Fatalf("recovery probe: %v %v", err, paths)
		}
		if err := c.Close(t.Context(), media.Room{SessionID: "room"}); err != nil {
			t.Fatal(err)
		}
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
