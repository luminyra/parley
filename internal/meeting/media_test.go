package meeting

import (
	"context"
	"errors"
	"testing"

	"github.com/luminyra/parley/internal/media"
)

// Only the join operation is expected on this path. No database or SFU is needed.
type unavailableMedia struct {
	Media
	got media.Join
}

func (m *unavailableMedia) Issue(_ context.Context, j media.Join) (media.Ticket, error) {
	m.got = j
	return media.Ticket{}, media.ErrUnavailable
}
func TestIssueMediaIntent(t *testing.T) {
	for _, tc := range []struct {
		role         string
		muted, share bool
	}{{"host", false, true}, {"guest", false, false}, {"guest", true, false}} {
		m := &unavailableMedia{}
		s := Service{Media: m}
		_, e := s.issue(t.Context(), nil, Session{ID: "session", Capacity: 100}, "identity", "name", tc.role, tc.muted)
		if !errors.Is(e, unavailable) {
			t.Fatalf("error=%v", e)
		}
		want := media.Join{SessionID: "session", Capacity: 100, Identity: "identity", Name: "name", Role: tc.role, Microphone: !tc.muted, ScreenShare: tc.share}
		if m.got != want {
			t.Fatalf("join=%+v, want %+v", m.got, want)
		}
	}
}
