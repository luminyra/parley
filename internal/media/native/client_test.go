package native

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/trans"
)

func replyClient(t *testing.T, status int, body string) *Client {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(s.Close)
	c, err := New(s.URL, strings.Repeat("x", 32))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSnapshotSingleObject(t *testing.T) {
	const live = `{"Exists":true,"Connections":[{"Identity":"peer"}]}`
	for _, tc := range []struct {
		body string
		err  error
	}{
		{"{}", nil},
		{"", io.EOF},
		{"null", media.ErrUnavailable},
		{live + " {}", trans.ErrTrailingJSON},
		{live + "!", trans.ErrTrailingJSON},
	} {
		got, err := replyClient(t, 200, tc.body).Snapshot(t.Context(), media.Room{SessionID: "sample"})
		if !errors.Is(err, tc.err) || got.Exists || got.Connections != nil {
			t.Errorf("body %q returned %+v, %v", tc.body, got, err)
		}
	}
	body := live + strings.Repeat(" ", maxSnapshotBytes+1-len(live))
	got, err := replyClient(t, 200, body).Snapshot(t.Context(), media.Room{SessionID: "sample"})
	if e, ok := errors.AsType[*http.MaxBytesError](err); !ok || e.Limit != maxSnapshotBytes || got.Exists || got.Connections != nil {
		t.Fatalf("oversized snapshot: %+v, %v", got, err)
	}
}

func TestLargeManagedSnapshot(t *testing.T) {
	// 100 publishers and 3900 subscriptions fit within the RTC pipe budget.
	id := func(i int) string { return fmt.Sprintf("%s%02d", strings.Repeat("<", 126), i) }
	snap := media.Snapshot{Exists: true}
	for i := range 100 {
		p := media.Connection{Identity: id(i), Published: &media.PublishedSources{Microphone: true}}
		for j := range 39 {
			p.Subscriptions = append(p.Subscriptions, media.Subscription{
				Publisher: id((i + j + 1) % 100), Source: "microphone", Connected: true,
				First: &media.FirstMedia{ElapsedMS: 30000, Path: "direct"},
			})
		}
		snap.Connections = append(snap.Connections, p)
	}
	body, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	got, err := replyClient(t, 200, string(body)+"\n").Snapshot(t.Context(), media.Room{SessionID: "sample"})
	if err != nil || !got.Exists || len(got.Connections) != 100 || len(got.Connections[99].Subscriptions) != 39 {
		t.Fatalf("snapshot of %d bytes: got %d peers, %v", len(body), len(got.Connections), err)
	}
}

func TestIssueSingleTicket(t *testing.T) {
	j := media.Join{Role: "host"}
	ticket := media.Ticket{
		URL: "wss://example.org/rtc/v1", Token: "ticket", Role: j.Role,
		Protocol: media.NativeV1Protocol, ExpiresAt: time.Now().UTC().Add(time.Minute),
	}
	b, err := json.Marshal(ticket)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := replyClient(t, 200, string(b)).Issue(t.Context(), j); err != nil || got != ticket {
		t.Fatalf("valid ticket: %v", err)
	}
	for _, body := range []string{"null", string(b) + " {}", string(b) + strings.Repeat(" ", maxTicketBytes+1-len(b))} {
		got, err := replyClient(t, 200, body).Issue(t.Context(), j)
		if !errors.Is(err, media.ErrUnavailable) || got != (media.Ticket{}) {
			t.Fatalf("invalid ticket: %v", err)
		}
		if len(body) > maxTicketBytes {
			if e, ok := errors.AsType[*http.MaxBytesError](err); !ok || e.Limit != maxTicketBytes {
				t.Fatalf("oversized ticket: %v", err)
			}
		}
	}
}

func TestCommandResponseStatus(t *testing.T) {
	if err := replyClient(t, 200, "").Close(t.Context(), media.Room{SessionID: "sample"}); err != nil {
		t.Fatal(err)
	}
	if err := replyClient(t, 409, "conflict").Close(t.Context(), media.Room{SessionID: "sample"}); err == nil || err.Error() != "RTC /v1/close: HTTP 409" {
		t.Fatalf("command conflict: %v", err)
	}
}
