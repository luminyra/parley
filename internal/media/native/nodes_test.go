package native

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/parley/internal/media"
)

func TestNewClusterConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config string
		active []string
		want   bool
	}{
		{name: "default", active: []string{"default"}, want: true},
		{name: "configured", config: "east=http://east.invalid,west=https://west.invalid", active: []string{"east", "west"}, want: true},
		{name: "draining", config: "-east=http://east.invalid,west=https://west.invalid", active: []string{"west"}, want: true},
		{name: "all draining", config: "-east=http://east.invalid", want: false},
		{name: "duplicate", config: "east=http://east.invalid,east=https://west.invalid", want: false},
		{name: "invalid alias", config: "East=http://east.invalid", want: false},
		{name: "invalid scheme", config: "east=ftp://east.invalid", want: false},
		{name: "credentials", config: "east=http://user:pass@east.invalid", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, active, err := NewCluster(Config{AdminURL: "http://default.invalid", Key: strings.Repeat("k", 32), Nodes: tc.config})
			if tc.want {
				if err != nil || got == nil || !slicesEqual(active, tc.active) {
					t.Fatalf("NewCluster() = active %v, err %v, want %v", active, err, tc.active)
				}
				return
			}
			if err == nil || got != nil || active != nil {
				t.Fatalf("invalid config returned client=%v active=%v err=%v", got, active, err)
			}
		})
	}
}

func TestNewClusterRoutesByPersistedSession(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	server := func(body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path+" "+body)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, body)
		}))
	}
	east := server(`{"url":"wss://east.example/rtc/v1","token":"east","role":"host","protocol":"parley-rtc.v1","expiresAt":"` + time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano) + `"}`)
	defer east.Close()
	west := server(`{"url":"wss://west.example/rtc/v1","token":"west","role":"host","protocol":"parley-rtc.v1","expiresAt":"` + time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano) + `"}`)
	defer west.Close()
	client, active, err := NewCluster(Config{AdminURL: east.URL, Key: strings.Repeat("k", 32), Nodes: "east=" + east.URL + ",west=" + west.URL})
	if err != nil || len(active) != 2 {
		t.Fatalf("NewCluster() = active %v, err %v", active, err)
	}
	if _, err := client.Issue(context.Background(), media.Join{SessionID: "east-room", Node: "east", Identity: "owner", Role: "host"}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Issue(context.Background(), media.Join{SessionID: "west-room", Node: "west", Identity: "owner", Role: "host"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 2 || !strings.HasPrefix(paths[0], "/v1/issue ") || !strings.Contains(paths[0], `"token":"east"`) || !strings.Contains(paths[1], `"token":"west"`) {
		t.Fatalf("requests routed to wrong nodes: %v", paths)
	}
}

func TestNewClusterDoesNotFallbackUnknownSession(t *testing.T) {
	client, _, err := NewCluster(Config{AdminURL: "http://default.invalid", Key: strings.Repeat("k", 32), Nodes: "east=http://east.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Snapshot(context.Background(), media.Room{SessionID: "unknown", Node: "missing"})
	if !errors.Is(err, media.ErrUnavailable) {
		t.Fatalf("Snapshot() error = %v, want media.ErrUnavailable", err)
	}
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
