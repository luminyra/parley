package integration

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDeckSettings(t *testing.T) {
	f := setup(t)
	issuer, token := adminSigner(t)
	api, err := f.s.AdminHandler(issuer, "deck", []string{f.app, "unregistered"})
	if err != nil {
		t.Fatal(err)
	}
	reader := token("reader", "deck", "parley_admin")
	writer := token("writer", "deck", "parley_admin", "parley_settings")
	request := func(method, app, bearer, body string, status int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, "/v1/admin/settings?app_id="+app, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: HTTP %d, want %d: %s", method, body, w.Code, status, w.Body)
		}
		var data map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	body := func(participants, invitations, revision int) string {
		return fmt.Sprintf(`{"maxParticipants":%d,"maxInvitations":%d,"revision":%d}`, participants, invitations, revision)
	}

	page := request("GET", f.app, reader, "", 200)
	settings := page["settings"].(map[string]any)
	if settings["maxParticipants"] != 100.0 || settings["maxInvitations"] != 500.0 || page["canChange"] != false || len(page["changes"].([]any)) != 0 {
		t.Fatal(page)
	}
	request("POST", f.app, reader, body(10, 2, 1), 403)
	request("POST", f.app, token("x", "deck", "parley_settings"), body(10, 2, 1), 403)
	request("POST", "foreign", writer, body(10, 2, 1), 403)
	request("GET", "unregistered", writer, "", 404)
	request("POST", "unregistered", writer, body(10, 2, 1), 404)
	for _, bad := range []string{body(1, 2, 1), body(101, 2, 1), body(10, 0, 1), body(10, 501, 1), `{"maxParticipants":10}`, `{"maxOpen":5}`} {
		request("POST", f.app, writer, bad, 400)
	}

	_, room := f.create("before", 50)
	if got := request("POST", f.app, writer, body(10, 2, 1), 200); got["revision"] != 2.0 {
		t.Fatal(got)
	}
	request("POST", f.app, writer, body(20, 2, 1), 409)
	page = request("GET", f.app, writer, "", 200)
	change := page["changes"].([]any)[0].(map[string]any)
	if page["canChange"] != true || change["actor"] != "writer" || change["oldMaxParticipants"] != 100.0 || change["newMaxParticipants"] != 10.0 ||
		change["oldMaxInvitations"] != 500.0 || change["newMaxInvitations"] != 2.0 {
		t.Fatal(page)
	}

	// The room from before keeps its seats and is found again. New ones do not
	// get more than the limit.
	if code, again := f.create("before", 50); code != 200 || again["sessionId"] != room["sessionId"] || again["capacity"] != 50.0 {
		t.Fatal(code, again)
	}
	if code, data := f.create("after", 11); code != 429 || data["code"] != "PARLEY_QUOTA_EXCEEDED" {
		t.Fatal(code, data)
	}
	if code, data := f.create("default", 0); code != 200 || data["capacity"] != 10.0 {
		t.Fatal(code, data)
	}
	for range 2 {
		f.post(f.base+"/invitations", f.key, "", 200)
	}
	f.post(f.base+"/invitations", f.key, "", 429)
}
