package integration

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/livekit/protocol/auth"
	adapter "github.com/luminyra/parley/internal/media/livekit"
	"github.com/luminyra/parley/internal/meeting"
)

func TestRejectWrongCredentialTypes(t *testing.T) {
	h := meeting.Service{}.Handler()
	for _, path := range []string{"/v1/backend/meetings", "/v1/guest/redeem", "/v1/guest/ticket"} {
		r := httptest.NewRequest("POST", path, nil)
		r.Header.Set("Authorization", "Bearer arbitrary")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatal(path, w.Code)
		}
	}
}
func TestGuestFlow(t *testing.T) {
	dsn := os.Getenv("PARLEY_TEST_DATABASE")
	if dsn == "" {
		t.Skip("run test/integration.sh for disposable PostgreSQL and LiveKit")
	}
	ctx := t.Context()
	db, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	addr := os.Getenv("PARLEY_TEST_MEDIA")
	sec := os.Getenv("PARLEY_TEST_SECRET")
	lk := adapter.New(addr, "ws"+strings.TrimPrefix(addr, "http"), "testkey", sec)
	s := meeting.Service{DB: db, Media: lk}
	if e = s.Migrate(ctx); e != nil {
		t.Fatal(e)
	}
	if e = s.Migrate(ctx); e != nil {
		t.Fatal(e)
	}
	tenant := "app-" + uuid.NewString()
	a, e := s.AddApp(ctx, tenant)
	if e != nil {
		t.Fatal(e)
	}
	b, e := s.AddApp(ctx, "app-"+uuid.NewString())
	if e != nil {
		t.Fatal(e)
	}
	h := http.NewServeMux()
	h.Handle("POST /hooks/livekit", s.PresenceHandler(lk.DecodePresence))
	h.Handle("/", s.Handler())
	type reply struct {
		Code int
		Data map[string]any
	}
	req := func(method, path, key, body string) reply {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var data map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &data)
		return reply{w.Code, data}
	}
	must := func(response reply, code int) map[string]any {
		t.Helper()
		if response.Code != code {
			t.Fatalf("got HTTP %d (%v), want %d", response.Code, response.Data["code"], code)
		}
		return response.Data
	}
	create := `{"ownerId":"owner","title":"demo","requestId":"first","capacity":2}`
	x := must(req("POST", "/v1/backend/meetings", a, create), 200)
	sid := x["sessionId"].(string)
	if must(req("POST", "/v1/backend/meetings", a, create), 200)["sessionId"] != sid {
		t.Fatal("create not idempotent")
	}
	if _, e = db.Exec(ctx, `UPDATE parley_apps SET max_open=1 WHERE id=$1`, tenant); e != nil {
		t.Fatal(e)
	}
	must(req("POST", "/v1/backend/meetings", a, strings.Replace(create, "first", "second", 1)), 429)
	base := "/v1/backend/sessions/" + sid
	must(req("POST", base+"/host-ticket", b, ""), 404)
	must(req("POST", base+"/host-ticket", a, ""), 200)
	var ids, creds []string
	for range 2 {
		inv := must(req("POST", base+"/invitations", a, ""), 200)
		k := inv["invitation"].(string)
		name := `{"displayName":"外部访客"}`
		g := must(req("POST", "/v1/guest/redeem", k, name), 200)
		must(req("POST", "/v1/guest/redeem", k, name), 404)
		c := g["credential"].(string)
		if must(req("POST", "/v1/guest/ticket", c, ""), 200)["state"] != "waiting" {
			t.Fatal("guest bypassed waiting")
		}
		ids = append(ids, g["guestId"].(string))
		creds = append(creds, c)
	}
	must(req("GET", base+"/guests", a, ""), 200)
	must(req("GET", base+"/guests", creds[0], ""), 401)
	type result struct {
		i int
		r reply
	}
	done := make(chan result, 2)
	for i, id := range ids {
		go func() { done <- result{i, req("POST", fmt.Sprintf("%s/guests/%s/admit", base, id), a, "")} }()
	}
	win := -1
	for range 2 {
		v := <-done
		if v.r.Code == 200 && win == -1 {
			win = v.i
		} else {
			must(v.r, 409)
		}
	}
	if win < 0 {
		t.Fatal("no guest admitted")
	}
	must(req("POST", base+"/guests/"+ids[1-win]+"/deny", a, ""), 200)
	must(req("POST", "/v1/guest/ticket", creds[1-win], ""), 403)
	tk := must(req("POST", "/v1/guest/ticket", creds[win], ""), 200)["token"].(string)
	v, e := auth.ParseAPIToken(tk)
	if e != nil {
		t.Fatal(e)
	}
	_, g, e := v.Verify(sec)
	if e != nil {
		t.Fatal(e)
	}
	if g.Video.Room != "p-"+sid || !g.Video.RoomJoin || g.Video.RoomAdmin || g.Video.GetCanPublishData() || g.Video.GetCanUpdateOwnMetadata() || g.Attributes["role"] != "guest" || v.Identity() != "g-"+ids[win] {
		t.Fatal("guest grant has wrong scope")
	}
	// Deliver a signed leave before its join, then replay it. No reservation or replay adds seconds.
	start := time.Now().UTC().Truncate(time.Second)
	if _, e = db.Exec(ctx, `UPDATE parley_sessions SET created_at=$2 WHERE id=$1`, sid, start.Add(-time.Minute)); e != nil {
		t.Fatal(e)
	}
	push := func(kind string, when time.Time) {
		payload := fmt.Sprintf(`{"event":%q,"createdAt":"%d","room":{"name":%q},"participant":{"sid":"PA_1","identity":%q,"joinedAt":"%d"}}`, kind, when.Unix(), "p-"+sid, v.Identity(), start.Add(-30*time.Second).Unix())
		digest := sha256.Sum256([]byte(payload))
		signature, e := auth.NewAccessToken("testkey", sec).SetSha256(base64.StdEncoding.EncodeToString(digest[:])).ToJWT()
		if e != nil {
			t.Fatal(e)
		}
		r := httptest.NewRequest("POST", "/hooks/livekit", strings.NewReader(payload))
		r.Header.Set("Authorization", signature)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("webhook status %d", w.Code)
		}
	}
	push("participant_left", start)
	push("participant_joined", start.Add(-30*time.Second))
	push("participant_left", start)
	day := start.Format(time.DateOnly)
	q := "/v1/backend/usage?day=" + day
	stats := must(req("GET", q, a, ""), 200)
	want := min(30, start.Hour()*3600+start.Minute()*60+start.Second())
	if stats["observedParticipantSeconds"] != float64(want) {
		t.Fatalf("bad stats: %v", stats)
	}
	if must(req("GET", q, b, ""), 200)["observedConnections"] != float64(0) {
		t.Fatal("cross-tenant usage")
	}
	must(req("POST", "/hooks/livekit", a, "{}"), 401)
	must(req("POST", base+"/end", b, ""), 404)
	must(req("POST", base+"/end", a, ""), 200)
	must(req("POST", "/v1/guest/ticket", creds[win], ""), 410)
	must(req("POST", base+"/host-ticket", a, ""), 410)
	if e = s.Cleanup(ctx); e != nil {
		t.Fatal(e)
	}
	var cleaned bool
	if e = db.QueryRow(ctx, `SELECT cleaned_at IS NOT NULL FROM parley_sessions WHERE id=$1`, sid).Scan(&cleaned); e != nil || !cleaned {
		t.Fatal("cleanup not persisted", e)
	}
}
