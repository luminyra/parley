package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/seal"
)

func adminSigner(t *testing.T, directory ...http.Handler) (string, func(string, string, ...string) string) {
	t.Helper()
	key, err := seal.GenerateKey("ES256")
	if err != nil {
		t.Fatal(err)
	}
	ring, err := seal.NewKeyRing(key)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", ring.Handler(time.Minute))
	if len(directory) > 0 {
		mux.Handle("/v1/apps/", directory[0])
	}
	issuer := httptest.NewServer(mux)
	t.Cleanup(issuer.Close)
	sign, err := seal.NewSigner(seal.SignerConfig{Issuer: issuer.URL, Keys: ring, Type: seal.AccessTokenType})
	if err != nil {
		t.Fatal(err)
	}
	return issuer.URL, func(sub, aud string, roles ...string) string {
		t.Helper()
		raw, err := sign.Sign(t.Context(), seal.Token{Subject: sub, Audience: []string{aud}, Extra: map[string]any{"roles": roles}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
}

func TestDeckMeetingAccess(t *testing.T) {
	f := setup(t)
	issuer, token := adminSigner(t)
	api, err := f.s.AdminHandler(issuer, "deck", []string{f.app, "unregistered"})
	if err != nil {
		t.Fatal(err)
	}
	check := func(method, path, bearer string, status int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		if status != http.StatusOK {
			return nil
		}
		var data map[string]any
		if err := json.NewDecoder(w.Body).Decode(&data); err != nil {
			t.Fatal(err)
		}
		return data
	}
	const op = "/v1/admin/operator"
	const overview = "/v1/admin/overview?app_id="
	const role = "parley_admin"
	user := token("user-1", "deck", role)
	check("GET", op, f.key, 401)
	check("GET", op, token("user-1", "elsewhere", role), 401)
	check("GET", op, token("user-1", "deck", "viewer"), 403)
	check("GET", op, token("machine_"+uuid.NewString(), "deck", role), 403)
	foreign := uuid.NewString()
	if _, err := f.s.AddApp(t.Context(), foreign); err != nil {
		t.Fatal(err)
	}
	check("GET", overview+foreign, user, 403)
	check("GET", overview, user, 403)
	check("POST", op, user, 405)
	apps := check("GET", op, user, 200)["apps"].([]any)
	if len(apps) != 1 || apps[0] != f.app {
		t.Fatal(apps)
	}
	data := check("GET", overview+f.app, user, 200)
	sessions := data["sessions"].([]any)
	if len(sessions) != 1 {
		t.Fatal(sessions)
	}
	session := sessions[0].(map[string]any)
	if len(session) != 5 || session["id"] != f.sid || session["title"] != "moderation" || session["status"] != "open" || session["capacity"] != float64(2) {
		t.Fatal(session)
	}
	if data["openSessions"] != float64(1) || data["maxOpen"] != float64(20) || data["usage"].(map[string]any)["sessionsCreated"] != float64(1) {
		t.Fatal(data)
	}
	history := "/v1/admin/sessions?app_id=" + f.app
	presence := "/v1/admin/sessions/" + f.sid + "/presence?app_id="
	check("GET", history+"&app_id="+foreign, user, 403)
	check("POST", history, user, 405)
	check("GET", history+"&kind=unknown", user, 400)
	check("GET", history+"&before=bad", user, 400)
	guest := check("GET", history+"&kind=guest&status=open&q=MODER", user, 200)["sessions"].([]any)
	if len(guest) != 1 || guest[0].(map[string]any)["id"] != f.sid {
		t.Fatal(guest)
	}
	if p := check("GET", presence+f.app, user, 200); p["observedAt"] == nil || len(p["connections"].([]any)) != 0 {
		t.Fatal(p)
	}
	check("GET", presence+foreign, user, 403)
	f.exec(`INSERT INTO parley_sessions(id, meeting_id, app_id, request_id, title, owner_id, capacity, media_kind, ended_at)
 SELECT gen_random_uuid(), gen_random_uuid(), $1, 'arch-'||i, '100% review '||i, 'host', 4, 'video', now() FROM generate_series(1,22) AS i`, f.app)
	filter := history + "&kind=video&status=ended&q=%25"
	p1 := check("GET", filter, user, 200)
	p2 := check("GET", filter+"&before="+p1["next"].(string), user, 200)
	if len(p1["sessions"].([]any)) != 20 || len(p2["sessions"].([]any)) != 2 || p2["next"] != "" {
		t.Fatal(p1, p2)
	}
	ids := map[string]bool{}
	for _, p := range []map[string]any{p1, p2} {
		for _, room := range p["sessions"].([]any) {
			id := room.(map[string]any)["id"].(string)
			if ids[id] {
				t.Fatal("duplicate", id)
			}
			ids[id] = true
		}
	}
	check("GET", "/v1/admin/sessions/"+p1["next"].(string)+"/presence?app_id="+f.app, user, 410)
	if got := check("GET", history+"&q=%25", user, 200)["sessions"].([]any); len(got) == 0 || got[0].(map[string]any)["kind"] != "video" {
		t.Fatal(got)
	}
	if got := check("GET", history+"&kind=guest&q=%25", user, 200)["sessions"].([]any); len(got) != 0 {
		t.Fatal(got)
	}
	unreachable := f.s
	unreachable.Media = down{f.s.Media}
	api, err = unreachable.AdminHandler(issuer, "deck", []string{f.app})
	if err != nil {
		t.Fatal(err)
	}
	check("GET", presence+f.app, user, 503)
	api, err = f.s.AdminHandler(issuer, "deck", []string{foreign})
	if err != nil {
		t.Fatal(err)
	}
	check("GET", presence+foreign, user, 404)
	empty := check("GET", overview+foreign, user, 200)
	if sessions, ok := empty["sessions"].([]any); !ok || len(sessions) != 0 || empty["usage"].(map[string]any)["sessionsCreated"] != float64(0) {
		t.Fatal(empty)
	}
	api, err = f.s.AdminHandler(issuer, "deck", []string{"unregistered"})
	if err != nil {
		t.Fatal(err)
	}
	check("GET", op, user, 403)
}

func TestDeckUserLinks(t *testing.T) {
	f := setup(t)
	app, user, other, absent, unavailable := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	key, err := f.s.AddApp(t.Context(), app)
	if err != nil {
		t.Fatal(err)
	}
	room := func(owner string) string {
		return f.post("/v1/backend/meetings", key, `{"ownerId":"`+owner+`","capacity":3,"mediaKind":"video","title":"discussion","requestId":"`+uuid.NewString()+`"}`, 200)["sessionId"].(string)
	}
	sid, second := room("host"), room("another")
	// The same identity may also be a member in a different application.
	f.exec(`INSERT INTO parley_members(session_id,user_id,state) VALUES($1,'past','active')`, f.sid)
	room("unrelated")
	f.exec(`INSERT INTO parley_members(session_id,user_id,state) VALUES($1,'host','left'),($2,'past','removed')`, second, sid)
	var writer string
	issuer, sign := adminSigner(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix := "/v1/apps/" + app + "/users/"
		if r.Method != "GET" || !strings.HasPrefix(r.URL.Path, prefix) || r.Header.Get("Authorization") != "Bearer "+writer {
			w.WriteHeader(403)
			return
		}
		switch id := strings.TrimPrefix(r.URL.Path, prefix); id {
		case user, other:
			_ = json.NewEncoder(w).Encode(map[string]string{"userId": id})
		case unavailable:
			w.WriteHeader(503)
		default:
			w.WriteHeader(404)
		}
	}))
	reader := sign("reader", "deck", "parley_admin")
	writer = sign("operator", "deck", "parley_admin", "parley_link_users")
	api, err := f.s.AdminHandler(issuer, "deck", []string{app})
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, bearer, body string, want int) map[string]any {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: %d want %d: %s", method, path, w.Code, want, w.Body.String())
		}
		var data map[string]any
		if want == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
				t.Fatal(err)
			}
		}
		return data
	}
	session := "/v1/admin/sessions/" + sid
	people := session + "/people?app_id=" + app
	linked := "/v1/admin/users/" + user + "/sessions?app_id="
	change := func(method, identity, target, bearer string, status int) {
		t.Helper()
		call(method, session+"/user-links?app_id="+app, bearer, `{"identity":"`+identity+`","userId":"`+target+`"}`, status)
	}
	call("GET", linked+f.app, reader, "", 403)
	call("GET", "/v1/admin/sessions/"+f.sid+"/people?app_id="+app, reader, "", 404)
	data := call("GET", people, reader, "", 200)
	if data["canLink"] != false || len(data["people"].([]any)) != 2 {
		t.Fatal(data)
	}
	change("POST", "host", user, reader, 403)
	change("POST", "temporary-guest", user, writer, 404)
	change("POST", "host", absent, writer, 404)
	change("POST", "host", unavailable, writer, 503)
	count := func(want int) {
		t.Helper()
		rooms := call("GET", linked+app, reader, "", 200)["sessions"].([]any)
		if len(rooms) != want {
			t.Fatal(rooms)
		}
		for _, r := range rooms {
			if id := r.(map[string]any)["id"]; id != sid && id != second {
				t.Fatal(id)
			}
		}
	}
	count(0)
	change("POST", "host", user, writer, 200)
	change("POST", "host", user, writer, 200)
	change("POST", "host", other, writer, 409)
	change("DELETE", "host", other, writer, 409)
	count(2)
	data = call("GET", people, writer, "", 200)
	host := data["people"].([]any)[0].(map[string]any)
	if host["identity"] != "host" || host["userId"] != user || data["canLink"] != true {
		t.Fatal(data)
	}
	change("POST", "past", user, writer, 200)
	count(2)
	change("DELETE", "host", user, writer, 200)
	count(1)
	change("DELETE", "past", user, writer, 200)
	count(0)
	change("POST", "past", user, writer, 200)
	f.exec(`INSERT INTO parley_sessions(id,meeting_id,app_id,request_id,title,owner_id,capacity,ended_at)
 SELECT gen_random_uuid(), gen_random_uuid(), $1, 'history-'||i, 'archive', 'past', 2, now() FROM generate_series(1,21) AS i`, app)
	filter := linked + app + "&status=ended&q=archive"
	first := call("GET", filter, reader, "", 200)
	last := call("GET", filter+"&before="+first["next"].(string), reader, "", 200)
	ids := map[string]bool{}
	for _, page := range []map[string]any{first, last} {
		for _, row := range page["sessions"].([]any) {
			ids[row.(map[string]any)["id"].(string)] = true
		}
	}
	if len(first["sessions"].([]any)) != 20 || len(last["sessions"].([]any)) != 1 || last["next"] != "" || len(ids) != 21 {
		t.Fatal(first, last)
	}
}
