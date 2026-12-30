package rtc

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
)

func TestDrainWaitsForRoomsInUse(t *testing.T) {
	f := newResumeFixture(t)
	a, _ := f.join("a", false)
	guest := media.Join{SessionID: uuid.NewString(), Identity: "guest", Role: "guest", Capacity: 2}
	if _, ok := f.n.issue(guest); !ok {
		t.Fatal("ticket rejected")
	}
	// Revoking its only ticket leaves an invitation room that nobody uses.
	f.n.command("remove", native.Target{SessionID: guest.SessionID, Identity: guest.Identity})

	drained := make(chan struct{})
	go func() { f.n.Drain(t.Context()); close(drained) }()
	for deadline := time.Now().Add(2 * time.Second); !f.n.status().Draining; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("not draining")
		}
	}
	if _, ok := f.n.issue(guest); ok {
		t.Fatal("reopened an unused room")
	}
	other := media.Join{SessionID: uuid.NewString(), Capacity: 2, Identity: "x", Role: "member", Policy: media.PolicyAudio, Generation: 1}
	if _, ok := f.n.issueManaged(other); ok {
		t.Fatal("took a new room")
	}
	b, _ := f.join("b", false) // The room in use still takes participants.
	if s := f.n.status(); s.Rooms != 1 || s.Peers != 2 {
		t.Fatalf("status %+v", s)
	}
	a.Close()
	select {
	case <-drained:
		t.Fatal("did not wait for the room")
	case <-time.After(700 * time.Millisecond):
	}
	b.Close()
	select {
	case <-drained:
	case <-time.After(3 * time.Second):
		t.Fatal("still waiting for an empty node")
	}
	if snap := f.n.command("snapshot", native.Target{SessionID: guest.SessionID}); snap.Exists {
		t.Fatal("the unused room still looks open")
	}
}

func TestDrainIsBounded(t *testing.T) {
	f := newResumeFixture(t)
	f.join("a", false)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	f.n.Drain(ctx)
	if s := f.n.status(); s.Rooms != 1 {
		t.Fatalf("status %+v", s)
	}
}
