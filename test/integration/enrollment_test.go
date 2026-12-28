package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestDeckEnrollment(t *testing.T) {
	f := setup(t)
	issuer, token := adminSigner(t)
	app := "onboard-" + uuid.NewString()
	foreign := f.app
	api, err := f.s.AdminHandler(issuer, "deck", []string{app})
	if err != nil {
		t.Fatal(err)
	}
	const admin, enroll = "parley_admin", "parley_enroll"
	writer := token("person", "deck", admin, enroll)
	reader := token("person", "deck", admin)
	const endpoint = "/v1/admin/enrollments"
	status := endpoint + "?app_id=" + app
	data := `{"app_id":"` + app + `"}`
	request := func(h http.Handler, method, path, bearer, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	check := func(r *httptest.ResponseRecorder, want int) map[string]any {
		t.Helper()
		if r.Code != want || r.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("got HTTP %d (%s), want %d with no-store", r.Code, r.Header().Get("Cache-Control"), want)
		}
		var v map[string]any
		if err := json.Unmarshal(r.Body.Bytes(), &v); err != nil {
			t.Fatal("invalid JSON response")
		}
		return v
	}
	check(request(api, "GET", "/v1/admin/operator", reader, ""), 403)
	op := check(request(api, "GET", "/v1/admin/operator", writer, ""), 200)
	if list, ok := op["apps"].([]any); !ok || len(list) != 0 || op["can_enroll"] != true {
		t.Fatal("new enrollment operator cannot bootstrap an empty delegation")
	}
	for _, x := range []struct {
		bearer string
		want   int
	}{{f.key, 401}, {token("person", "another", admin, enroll), 401}, {token("machine_"+uuid.NewString(), "deck", admin, enroll), 403}, {token("person", "deck", enroll), 403}, {reader, 403}} {
		check(request(api, "POST", endpoint, x.bearer, data), x.want)
	}
	check(request(api, "POST", endpoint, writer, `{"app_id":"`+foreign+`"}`), 403)
	check(request(api, "POST", endpoint, writer, `{"app_id":"`+app+`","can_enroll":true}`), 400)
	check(request(api, "POST", endpoint+"?app_id="+foreign, writer, data), 400)
	check(request(api, "GET", endpoint+"?app_id="+foreign, writer, ""), 403)
	check(request(api, "GET", status+"&app_id="+foreign, writer, ""), 403)
	before := check(request(api, "GET", status, reader, ""), 200)
	if before["enabled"] != false || before["can_enroll"] != false || len(before) != 2 {
		t.Fatal("unexpected read-only status")
	}
	const callers = 12
	results := make(chan *httptest.ResponseRecorder, callers)
	start := make(chan struct{})
	for range callers {
		go func() { <-start; results <- request(api, "POST", endpoint, writer, data) }()
	}
	close(start)
	var issued string
	for range callers {
		v := check(<-results, 200)
		if v["enabled"] != true {
			t.Fatal("enrollment did not succeed")
		}
		if k, ok := v["backend_key"].(string); ok {
			if issued != "" || !strings.HasPrefix(k, "parley_sk_") {
				t.Fatal("unexpected one-time key issuance")
			}
			issued = k
		}
	}
	if issued == "" {
		t.Fatal("initial key was not delivered")
	}
	// A lost response is never recovered by issuing or revealing the key again.
	if retry := check(request(api, "POST", endpoint, writer, data), 200); len(retry) != 1 || retry["enabled"] != true {
		t.Fatal("repeat enrollment revealed extra information")
	}
	if k, e := f.s.AddApp(t.Context(), app); e == nil || k != "" {
		t.Fatal("CLI replaced an existing enrollment")
	}
	check(request(f.h, "GET", "/v1/backend/usage?day=2026-12-01", issued, ""), 200)
	check(request(api, "GET", status, issued, ""), 401)
	after := check(request(api, "GET", status, writer, ""), 200)
	if len(after) != 2 || after["enabled"] != true || after["can_enroll"] != true {
		t.Fatal("unexpected post-enrollment status")
	}
	if op = check(request(api, "GET", "/v1/admin/operator", reader, ""), 200); op["can_enroll"] != nil || len(op["apps"].([]any)) != 1 || op["apps"].([]any)[0] != app {
		t.Fatal("unexpected read-only operator after enrollment")
	}
}
