package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luminyra/dock/httptools/httptoolstest"
)

// Every route of the operator API has a tool, so that an AI can do what the
// console can.
func TestEveryAdminRouteHasATool(t *testing.T) {
	var routes []string
	new(adminAPI).routes(func(pattern string, _ func(http.ResponseWriter, *http.Request)) { routes = append(routes, pattern) })
	httptoolstest.Complete(t, routes, tools(), nil)
	if _, err := newMCP(http.NotFoundHandler(), "test"); err != nil {
		t.Fatal(err)
	}
}

func TestVia(t *testing.T) {
	for _, tc := range []struct{ via, agent, want string }{
		{"", "Mozilla/5.0", ""},
		{"elsewhere", "curl", ""},
		{"mcp", "mcp deck-mcp (an-assistant)", "mcp deck-mcp (an-assistant)"},
		{"mcp", strings.Repeat("a", maxVia+1), strings.Repeat("a", maxVia)},
		{"mcp", "mcp \xff", "mcp "},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("X-Console-Via", tc.via)
		r.Header.Set("User-Agent", tc.agent)
		if got := via(r); got != tc.want {
			t.Errorf("%q, %q: got %q", tc.via, tc.agent, got)
		}
	}
}
