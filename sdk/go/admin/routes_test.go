package admin_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/luminyra/parley/sdk/go/admin"
)

func result(_ any, err error) error { return err }

// Exercise every operator method through the exported client and the HTTP transport.
func TestRoutes(t *testing.T) {
	requests := make(chan string, 2)
	c := setup(t, func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.Path
		fmt.Fprint(w, "{}")
	})
	check := func(want string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", want, err)
		}
		select {
		case got := <-requests:
			if got != want {
				t.Errorf("got %s, want %s", got, want)
			}
		default:
			t.Errorf("no request for %s", want)
		}
	}
	ctx := t.Context()
	check("GET /v1/admin/operator", result(c.Operator(ctx, operatorToken)))
	check("GET /v1/admin/enrollments", result(c.Enrollment(ctx, operatorToken, "app")))
	check("POST /v1/admin/enrollments", result(c.Enroll(ctx, operatorToken, "app")))
	check("GET /v1/admin/overview", result(c.Overview(ctx, operatorToken, "app")))
	check("GET /v1/admin/settings", result(c.Settings(ctx, operatorToken, "app")))
	check("POST /v1/admin/settings", result(c.UpdateSettings(ctx, operatorToken, "app", admin.AppSettings{})))
	check("GET /v1/admin/sessions", result(c.Sessions(ctx, operatorToken, "app", admin.SessionFilter{})))
	check("GET /v1/admin/users/user/sessions", result(c.UserSessions(ctx, operatorToken, "app", "user", admin.SessionFilter{})))
	check("GET /v1/admin/sessions/sid/people", result(c.People(ctx, operatorToken, "app", "sid", 1)))
	check("GET /v1/admin/sessions/sid/presence", result(c.Presence(ctx, operatorToken, "app", "sid")))
	check("POST /v1/admin/sessions/sid/user-links", result(c.LinkUser(ctx, operatorToken, "app", "sid", admin.UserLink{})))
	check("DELETE /v1/admin/sessions/sid/user-links", result(c.UnlinkUser(ctx, operatorToken, "app", "sid", admin.UserLink{})))
}
