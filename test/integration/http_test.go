package integration

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/luminyra/parley/internal/media"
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
		t.Skip("run test/integration.sh for disposable PostgreSQL")
	}
	ctx := t.Context()
	db, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	client, ws := localNode(t)
	s := meeting.Service{DB: db, Media: client}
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
	h := s.Handler()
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
	ticket := must(req("POST", "/v1/guest/ticket", creds[win], ""), 200)
	if ticket["role"] != "guest" || ticket["protocol"] != media.NativeV1Protocol || ticket["url"] != ws {
		t.Fatal("incorrect invitation ticket")
	}
	peer, err := signal(ws, ticket["token"].(string))
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if replay, err := signal(ws, ticket["token"].(string)); err == nil {
		replay.Close()
		t.Fatal("used ticket accepted")
	}
	if err = s.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	q := "/v1/backend/usage?day=" + time.Now().UTC().Format(time.DateOnly)
	stats := must(req("GET", q, a, ""), 200)
	if stats["observedConnections"] != float64(1) {
		t.Fatalf("bad usage: %v", stats)
	}
	if must(req("GET", q, b, ""), 200)["observedConnections"] != float64(0) {
		t.Fatal("cross-tenant usage")
	}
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
