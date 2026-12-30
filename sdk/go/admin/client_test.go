package admin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/luminyra/parley/sdk/go/admin"
)

const operatorToken = "test.ward.token"

func setup(t *testing.T, fn http.HandlerFunc) *admin.Client {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+operatorToken {
			t.Error("missing operator token")
		}
		fn(w, r)
	}))
	t.Cleanup(s.Close)
	c, err := admin.New(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTransport(t *testing.T) {
	for _, s := range []string{"http://example.org", "https://user@host", "https://host/api", "https://host?next=x", "https://host#x"} {
		if _, err := admin.New(s); err == nil {
			t.Error(s)
		}
	}
	c := setup(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/admin/operator" {
			t.Error("unexpected request")
			return
		}
		http.Redirect(w, r, "/redirect", http.StatusTemporaryRedirect)
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Operator(ctx, operatorToken); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, token := range []string{"", "parley_sk_app", "Bearer " + operatorToken, "a..c"} {
		if _, err := c.Operator(t.Context(), token); err == nil {
			t.Error("invalid token accepted")
		}
	}
	if _, err := c.Presence(t.Context(), operatorToken, "a", "a/b"); err == nil {
		t.Error("bad segment accepted")
	}
	var e *admin.Error
	if _, err := c.Operator(t.Context(), operatorToken); !errors.As(err, &e) || e.Status != 307 {
		t.Fatal(err)
	}
}

func TestTenant(t *testing.T) {
	c := setup(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method == "POST" && r.URL.Path == "/v1/admin/enrollments" {
			var req map[string]string
			if r.URL.RawQuery != "" || json.NewDecoder(r.Body).Decode(&req) != nil || req["app_id"] != "a&b" {
				t.Error("enroll request")
			}
			fmt.Fprint(w, `{"enabled":true,"backend_key":"once"}`)
			return
		}
		if len(q["app_id"]) != 1 || q.Get("app_id") != "a&b" {
			t.Error(q)
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/admin/users/u/sessions":
			if q.Get("before") != "cursor" || q.Get("q") != "a+b" {
				t.Error(q)
			}
			fmt.Fprint(w, `{"sessions":[{"id":"s","rtcNode":"n"}],"next":"next"}`)
		case "GET /v1/admin/sessions/s/people":
			if q.Get("offset") != "3" {
				t.Error(q)
			}
			fmt.Fprint(w, `{"people":[{"identity":"alice","userId":"u"}],"canLink":true}`)
		case "GET /v1/admin/sessions/s/presence":
			fmt.Fprint(w, `{"exists":true,"connections":[{"published":{"screen":true}}]}`)
		case "POST /v1/admin/sessions/s/user-links", "DELETE /v1/admin/sessions/s/user-links":
			var link map[string]string
			if json.NewDecoder(r.Body).Decode(&link) != nil || link["identity"] != "alice" || link["userId"] != "u" {
				t.Error(link)
			}
			fmt.Fprintf(w, `{"linked":%t}`, r.Method == "POST")
		case "GET /v1/admin/overview":
			w.WriteHeader(403)
			fmt.Fprint(w, `{"code":"PARLEY_FORBIDDEN"}`)
		default:
			t.Error(r.URL.Path)
		}
	})
	ctx := t.Context()
	const app = "a&b"
	e, err := c.Enroll(ctx, operatorToken, app)
	if err != nil || !e.Enabled || e.BackendKey != "once" {
		t.Fatal(err)
	}
	page, err := c.UserSessions(ctx, operatorToken, app, "u", admin.SessionFilter{Before: "cursor", Search: "a+b"})
	if err != nil || len(page.Sessions) != 1 || page.Sessions[0].RTCNode != "n" || page.Next != "next" {
		t.Fatal(page, err)
	}
	people, err := c.People(ctx, operatorToken, app, "s", 3)
	if err != nil || !people.CanLink || len(people.People) != 1 || people.People[0].UserID != "u" {
		t.Fatal(people, err)
	}
	snapshot, err := c.Presence(ctx, operatorToken, app, "s")
	if err != nil || !snapshot.Exists || len(snapshot.Connections) != 1 || !snapshot.Connections[0].Published.Screen {
		t.Fatal(snapshot, err)
	}
	link := admin.UserLink{Identity: "alice", UserID: "u"}
	if result, err := c.LinkUser(ctx, operatorToken, app, "s", link); err != nil || !result.Linked {
		t.Fatal(err)
	}
	if result, err := c.UnlinkUser(ctx, operatorToken, app, "s", link); err != nil || result.Linked {
		t.Fatal(err)
	}
	var problem *admin.Error
	if _, err := c.Overview(ctx, operatorToken, app); !errors.As(err, &problem) || problem.Status != 403 || problem.Code != "PARLEY_FORBIDDEN" {
		t.Fatal(err)
	}
}
