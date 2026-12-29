package rtc

import (
	"crypto/sha256"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
)

func TestPendingTicketsStayScoped(t *testing.T) {
	n, e := New("ws://localhost:7880/rtc/v1", uuid.NewString())
	if e != nil {
		t.Fatal(e)
	}
	a, b := uuid.NewString(), uuid.NewString()
	issue := func(room string) media.Ticket {
		ticket, ok := n.issue(media.Join{SessionID: room, Identity: "user", Capacity: 2, Microphone: true})
		if !ok {
			t.Fatal("issue")
		}
		return ticket
	}
	pending := func(ticket media.Ticket) bool {
		g, ok := n.tickets[sha256.Sum256([]byte(ticket.Token))]
		return ok && g.expires.After(time.Now())
	}
	old := issue(a)
	fresh := issue(a)
	other := issue(b)
	if pending(old) || !pending(fresh) {
		t.Fatal("older ticket still valid")
	}
	n.command("mute", native.Target{SessionID: a, Identity: "user", Muted: true})
	if pending(fresh) || !pending(other) {
		t.Fatal("wrong mute scope")
	}
	fresh = issue(a)
	n.command("remove", native.Target{SessionID: a, Identity: "user"})
	if pending(fresh) || !pending(other) {
		t.Fatal("wrong removal scope")
	}
	fresh = issue(a)
	n.command("close", native.Target{SessionID: a})
	if pending(fresh) || !pending(other) {
		t.Fatal("wrong close scope")
	}
}
func TestPublicCannotIssue(t *testing.T) {
	n, e := New("ws://localhost:7880/rtc/v1", uuid.NewString())
	if e != nil {
		t.Fatal(e)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/v1/issue", strings.NewReader("{}"))
	n.Admin().ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	w = httptest.NewRecorder()
	n.Public().ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}

func TestAdminRejectsTrailingData(t *testing.T) {
	key := uuid.NewString()
	n, err := New("ws://localhost:7880/rtc/v1", key)
	if err != nil {
		t.Fatal(err)
	}
	handler := n.Admin()
	join := `{"SessionID":"` + uuid.NewString() + `","Identity":"user","Capacity":2}`
	for _, path := range []string{"/v1/issue", "/v1/close", "/v2/issue"} {
		for _, tail := range []string{" {}", "!", strings.Repeat(" ", 8192)} {
			r := httptest.NewRequestWithContext(t.Context(), "POST", path, strings.NewReader(join+tail))
			r.Header.Set("Authorization", "Bearer "+key)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != 400 {
				t.Errorf("%s: got %d, want 400", path, w.Code)
			}
		}
	}
	if len(n.tickets) != 0 {
		t.Fatal("issued a ticket for a rejected request")
	}
}
