package rtc

import (
	"context"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
)

// A delayed admission decision must never consume a replacement ticket.
func TestManagedAdmissionDuringTicketReplacement(t *testing.T) {
	n, err := New("ws://localhost"+ManagedSignalPath, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	n.authorizeManaged = func(context.Context, media.Join) bool {
		once.Do(func() { close(entered); <-release })
		return true
	}
	join := media.Join{SessionID: uuid.NewString(), Capacity: 2, Identity: "host", Role: "host", Policy: media.PolicyAudio, Generation: 1}
	old, ok := n.issueManaged(join)
	if !ok {
		t.Fatal("initial ticket rejected")
	}
	result := make(chan *managedPeer, 1)
	go func() { result <- n.admit(nil, old.Token) }()
	select {
	case <-entered:
	case <-t.Context().Done():
		t.Fatal("authorization did not start")
	}
	fresh, ok := n.issueManaged(join)
	close(release)
	if !ok {
		t.Fatal("replacement ticket rejected")
	}
	if <-result != nil {
		t.Fatal("replaced ticket admitted")
	}
	if n.admit(nil, fresh.Token) == nil {
		t.Fatal("replacement ticket lost")
	}
	if n.admit(nil, fresh.Token) != nil {
		t.Fatal("replacement ticket reused")
	}
}
