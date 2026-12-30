package native

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/luminyra/parley/internal/media"
)

func TestNodeKeys(t *testing.T) {
	shared, own := strings.Repeat("s", 32), strings.Repeat("e", 32)
	got := make(map[string]string)
	server := func(name string) string {
		s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			got[name] = r.Header.Get("Authorization")
		}))
		t.Cleanup(s.Close)
		return s.URL
	}
	client, _, err := NewCluster(Config{
		AdminURL: server("default"), Key: shared,
		Nodes: "east=" + server("east") + ",west=" + server("west"), NodeKeys: "east=" + own,
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, key := range map[string]string{"default": shared, "east": own, "west": shared} {
		if err := client.Close(t.Context(), media.Room{Node: name}); err != nil || got[name] != "Bearer "+key {
			t.Errorf("%s: wrong key, %v", name, err)
		}
	}
	for _, keys := range []string{
		"east=short-secret",
		"east",
		"East=" + own,
		"north=" + own, // not configured
		"east=" + own + ",east=" + shared,
	} {
		_, _, err := NewCluster(Config{AdminURL: "http://127.0.0.1:1", Key: shared, Nodes: "east=http://127.0.0.1:2", NodeKeys: keys})
		if err == nil || !strings.Contains(err.Error(), "PARLEY_RTC_NODE_KEYS") || strings.Contains(err.Error(), own) || strings.Contains(err.Error(), "short-secret") {
			t.Errorf("want a redacted error, got %v", err)
		}
	}
}

func TestPlainHTTPStaysPrivate(t *testing.T) {
	key := strings.Repeat("k", 32)
	for address, public := range map[string]bool{
		"http://127.0.0.1:7881":          false,
		"http://[::1]:7881":              false,
		"http://10.0.0.11:7881":          false,
		"http://192.168.1.2":             false,
		"http://100.100.1.2:7881":        false,
		"http://[fd00::1]:7881":          false,
		"http://[::ffff:10.0.0.1]":       false,
		"http://rtc.internal:7881":       false, // checked when dialed
		"https://203.0.113.7":            false,
		"http://203.0.113.7:7881":        true,
		"http://[2001:db8::1]:7881":      true,
		"http://[::ffff:203.0.113.7]:80": true,
	} {
		_, _, err := NewCluster(Config{AdminURL: "http://127.0.0.1:1", Key: key, Nodes: "east=" + address})
		if errors.Is(err, errPublicHTTP) != public || err != nil && !public {
			t.Errorf("%s: %v", address, err)
		}
		if _, _, err := NewCluster(Config{AdminURL: address, Key: key, AllowPublicHTTP: true}); err != nil {
			t.Errorf("%s with the opt-out: %v", address, err)
		}
	}
}

func TestPlainHTTPChecksDialedAddress(t *testing.T) {
	reached := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		_, _ = io.WriteString(w, "{}")
	}))
	defer server.Close()
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	// A name that resolves to a private address keeps working.
	client, err := New("http://localhost:"+u.Port(), strings.Repeat("k", 32))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Status(t.Context(), defaultNode); err != nil || !reached {
		t.Fatalf("private name refused: %v", err)
	}
	// Dialing a public address fails before a packet leaves.
	transport := client.nodes[defaultNode].http.Transport.(*http.Transport)
	if _, err := transport.DialContext(t.Context(), "tcp", "203.0.113.7:7881"); !errors.Is(err, errPublicHTTP) {
		t.Fatalf("public address dialed: %v", err)
	}
	if isPrivate(netip.MustParseAddr("100.128.0.1")) {
		t.Fatal("shared address space is too wide")
	}
}
