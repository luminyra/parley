package meetings

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/writ"
)

type fakeStore struct {
	apps     map[string][]byte
	maxOpen  map[string]int
	sessions map[string]meeting.Session
	reqIndex map[string]string
	guests   map[string]meeting.Guest
	guestApp map[string]struct{ app, sid, gid string }
	guestRaw map[string][]byte
	cleaned  map[string]bool
	ended    map[string]bool
	started  map[string]bool
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		apps:     map[string][]byte{},
		maxOpen:  map[string]int{},
		sessions: map[string]meeting.Session{},
		reqIndex: map[string]string{},
		guests:   map[string]meeting.Guest{},
		guestApp: map[string]struct{ app, sid, gid string }{},
		guestRaw: map[string][]byte{},
		cleaned:  map[string]bool{},
		ended:    map[string]bool{},
		started:  map[string]bool{},
	}
}

func (f *fakeStore) Tx(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }
func (f *fakeStore) InsertApp(_ context.Context, appID string, keyHash []byte) (bool, error) {
	if _, ok := f.apps[appID]; ok {
		return false, nil
	}
	f.apps[appID] = keyHash
	f.maxOpen[appID] = 20
	return true, nil
}
func (f *fakeStore) AppByKeyHash(_ context.Context, keyHash []byte) (string, error) {
	for app, h := range f.apps {
		if bytes.Equal(h, keyHash) {
			return app, nil
		}
	}
	return "", meeting.ErrNotFound
}
func (f *fakeStore) ExistingApps(_ context.Context, appIDs []string) ([]string, error) {
	out := []string{}
	for _, id := range appIDs {
		if _, ok := f.apps[id]; ok {
			out = append(out, id)
		}
	}
	return out, nil
}
func (f *fakeStore) AppExists(_ context.Context, appID string) (bool, error) {
	_, ok := f.apps[appID]
	return ok, nil
}
func (f *fakeStore) LockApp(_ context.Context, appID string) (int, error) {
	limit, ok := f.maxOpen[appID]
	if !ok {
		return 0, meeting.ErrNotFound
	}
	return limit, nil
}
func (f *fakeStore) FindSessionByRequest(_ context.Context, appID, requestID string) (meeting.Session, bool, error) {
	sid, ok := f.reqIndex[appID+":"+requestID]
	if !ok {
		return meeting.Session{}, false, nil
	}
	return f.sessions[sid], true, nil
}
func (f *fakeStore) SessionByRequest(ctx context.Context, appID, requestID string) (meeting.Session, error) {
	ss, ok, err := f.FindSessionByRequest(ctx, appID, requestID)
	if err != nil {
		return meeting.Session{}, err
	}
	if !ok {
		return meeting.Session{}, meeting.ErrNotFound
	}
	return ss, nil
}
func (f *fakeStore) CountOpenSessions(_ context.Context, _ string) (int, error) {
	n := 0
	for id, ss := range f.sessions {
		if !ss.Closed && !f.ended[id] {
			n++
		}
	}
	return n, nil
}
func (f *fakeStore) InsertSession(_ context.Context, appID string, spec meeting.CreateSessionSpec) (meeting.Session, error) {
	ss := meeting.Session{
		ID:        uuid.NewString(),
		MeetingID: uuid.NewString(),
		OwnerID:   spec.OwnerID,
		Title:     spec.Title,
		Capacity:  spec.Capacity,
		MediaKind: spec.MediaKind,
	}
	f.sessions[ss.ID] = ss
	f.reqIndex[appID+":"+spec.RequestID] = ss.ID
	return ss, nil
}
func (f *fakeStore) LockSession(_ context.Context, _, sessionID string) (meeting.Session, error) {
	ss, ok := f.sessions[sessionID]
	if !ok {
		return meeting.Session{}, meeting.ErrNotFound
	}
	ss.Closed = ss.Closed || f.ended[sessionID]
	return ss, nil
}
func (f *fakeStore) MarkSessionMediaStarted(_ context.Context, sessionID string) error {
	f.started[sessionID] = true
	return nil
}
func (f *fakeStore) MarkSessionEnded(_ context.Context, sessionID string) error {
	f.ended[sessionID] = true
	return nil
}
func (f *fakeStore) IsSessionCleaned(_ context.Context, sessionID string) (bool, error) {
	return f.cleaned[sessionID], nil
}
func (f *fakeStore) MarkSessionCleaned(_ context.Context, sessionID string) error {
	f.cleaned[sessionID] = true
	return nil
}
func (f *fakeStore) UpdateSessionAllMuted(_ context.Context, sessionID string, allMuted bool) error {
	ss := f.sessions[sessionID]
	ss.AllMuted = allMuted
	f.sessions[sessionID] = ss
	return nil
}
func (f *fakeStore) RenewManagedSession(_ context.Context, _ string) error { return nil }
func (f *fakeStore) ExpireOverdueSessions(_ context.Context) error         { return nil }
func (f *fakeStore) UncleanedEndedSessions(_ context.Context, _ int) ([]string, error) {
	var out []string
	for id := range f.ended {
		if !f.cleaned[id] {
			out = append(out, id)
		}
	}
	return out, nil
}
func (f *fakeStore) CountSessionGuests(_ context.Context, _ string) (int, error) {
	return len(f.guests), nil
}
func (f *fakeStore) InsertGuestInvitation(_ context.Context, _ string, _ []byte) (string, time.Time, error) {
	gid := uuid.NewString()
	f.guests[gid] = meeting.Guest{ID: gid, State: meeting.GuestInvited}
	return gid, time.Now().Add(15 * time.Minute), nil
}
func (f *fakeStore) RedeemGuestInvitation(_ context.Context, _, _ []byte, _ string) (string, string, error) {
	return "", "", meeting.ErrNotFound
}
func (f *fakeStore) FindGuestSessionByCredential(_ context.Context, credHash []byte) (string, string, string, error) {
	for k, v := range f.guestApp {
		if bytes.Equal(f.guestRaw[k], credHash) {
			return v.app, v.sid, v.gid, nil
		}
	}
	return "", "", "", meeting.ErrNotFound
}
func (f *fakeStore) GuestByID(_ context.Context, _, guestID string) (meeting.Guest, error) {
	g, ok := f.guests[guestID]
	if !ok {
		return meeting.Guest{}, meeting.ErrNotFound
	}
	return g, nil
}
func (f *fakeStore) GuestByCredentialForTicket(_ context.Context, _ string, credHash []byte) (meeting.Guest, error) {
	for k, v := range f.guestApp {
		if bytes.Equal(f.guestRaw[k], credHash) {
			return f.guests[v.gid], nil
		}
	}
	return meeting.Guest{}, meeting.ErrNotFound
}
func (f *fakeStore) ListSessionGuests(_ context.Context, _ string) ([]meeting.Guest, error) {
	out := make([]meeting.Guest, 0, len(f.guests))
	for _, g := range f.guests {
		out = append(out, g)
	}
	return out, nil
}
func (f *fakeStore) SessionGuests(ctx context.Context, appID, sessionID string) ([]meeting.Guest, error) {
	if _, err := f.LockSession(ctx, appID, sessionID); err != nil {
		return nil, err
	}
	return f.ListSessionGuests(ctx, sessionID)
}
func (f *fakeStore) CountOccupiedGuestSeats(_ context.Context, _ string) (int, error) { return 0, nil }
func (f *fakeStore) UpdateGuestAdmission(_ context.Context, guestID string, state meeting.GuestState) error {
	g := f.guests[guestID]
	g.State = state
	f.guests[guestID] = g
	return nil
}
func (f *fakeStore) UpdateGuestModeration(_ context.Context, guestID string, state meeting.GuestState, muted, pending bool) error {
	g := f.guests[guestID]
	g.State, g.Muted, g.Pending = state, muted, pending
	f.guests[guestID] = g
	return nil
}
func (f *fakeStore) PendingGuestControl(_ context.Context, _, guestID string) (meeting.Guest, bool, error) {
	g, ok := f.guests[guestID]
	return g, ok && g.Pending, nil
}
func (f *fakeStore) CompleteGuestControl(_ context.Context, guestID string, state meeting.GuestState, _ time.Duration) error {
	g := f.guests[guestID]
	g.State, g.Pending = state, false
	f.guests[guestID] = g
	return nil
}
func (f *fakeStore) ApplyGuestReconcile(_ context.Context, _ string, _ meeting.GuestReconcilePlan, _ time.Time) error {
	return nil
}
func (f *fakeStore) Member(_ context.Context, _, _ string) (meeting.Member, bool, error) {
	return meeting.Member{}, false, nil
}
func (f *fakeStore) CountOccupiedNonOwnerMembers(_ context.Context, _, _ string) (int, error) {
	return 0, nil
}
func (f *fakeStore) ActivateMember(_ context.Context, _, _ string) (int64, error) { return 1, nil }
func (f *fakeStore) IsMemberAuthorized(_ context.Context, _, _ string, _ int64) (bool, error) {
	return false, nil
}
func (f *fakeStore) IsMemberActive(_ context.Context, _, _ string) (bool, error) { return false, nil }
func (f *fakeStore) ListSessionMembers(_ context.Context, _ string) (map[string]meeting.Member, error) {
	return map[string]meeting.Member{}, nil
}
func (f *fakeStore) QueueMemberDisconnect(_ context.Context, _, _ string, _ meeting.MemberState) error {
	return nil
}
func (f *fakeStore) IsMemberDisconnectPending(_ context.Context, _, _ string) (bool, error) {
	return false, nil
}
func (f *fakeStore) CompleteMemberDisconnect(_ context.Context, _, _ string, _ time.Duration) error {
	return nil
}
func (f *fakeStore) SyncPresences(_ context.Context, _ string, _ []meeting.ObservedPresence, _ time.Time) error {
	return nil
}
func (f *fakeStore) ClaimSessionChecks(_ context.Context, _ int) ([]meeting.ReconcileJob, error) {
	return nil, nil
}
func (f *fakeStore) ClaimGuestControls(_ context.Context, _ int) ([]meeting.ReconcileJob, error) {
	return nil, nil
}
func (f *fakeStore) ClaimMemberControls(_ context.Context, _ int) ([]meeting.ReconcileJob, error) {
	return nil, nil
}
func (f *fakeStore) SessionHasPerson(_ context.Context, _, _, _ string) (bool, error) {
	return false, nil
}
func (f *fakeStore) UpsertUserLink(_ context.Context, _, _, _ string) (bool, error) { return true, nil }
func (f *fakeStore) DeleteUserLink(_ context.Context, _, _, _ string) (bool, error) { return true, nil }
func (f *fakeStore) DailyUsage(_ context.Context, _, day string, _, _ time.Time) (meeting.DailyUsage, error) {
	return meeting.DailyUsage{Day: day}, nil
}
func (f *fakeStore) AdminOverview(_ context.Context, _, day string, _, _ time.Time) (meeting.AdminOverview, error) {
	return meeting.AdminOverview{Usage: meeting.DailyUsage{Day: day}, Sessions: []meeting.AdminSessionSummary{}}, nil
}
func (f *fakeStore) AdminSessions(_ context.Context, _ meeting.AdminSessionFilter, _ int) (meeting.AdminSessionsPage, error) {
	return meeting.AdminSessionsPage{Sessions: []meeting.RoomRecord{}}, nil
}
func (f *fakeStore) SessionExists(_ context.Context, _, sessionID string) (bool, error) {
	_, ok := f.sessions[sessionID]
	return ok, nil
}
func (f *fakeStore) SessionPeople(_ context.Context, _, _ string, _, _ int) (meeting.AdminPeoplePage, error) {
	return meeting.AdminPeoplePage{People: []meeting.RoomPerson{}}, nil
}
func (f *fakeStore) SessionClosed(_ context.Context, _, sessionID string) (bool, error) {
	ss, ok := f.sessions[sessionID]
	if !ok {
		return false, meeting.ErrNotFound
	}
	return ss.Closed || f.ended[sessionID], nil
}

type unavailableMedia struct {
	got    media.Join
	closed []string
}

func (m *unavailableMedia) Issue(_ context.Context, j media.Join) (media.Ticket, error) {
	m.got = j
	return media.Ticket{}, media.ErrUnavailable
}
func (m *unavailableMedia) Snapshot(_ context.Context, _ string) (media.Snapshot, error) {
	return media.Snapshot{}, media.ErrUnavailable
}
func (m *unavailableMedia) SetGuestMuted(_ context.Context, _, _ string, _ bool) (time.Duration, error) {
	return 0, nil
}
func (m *unavailableMedia) Remove(_ context.Context, _, _ string) (time.Duration, error) {
	return 0, nil
}
func (m *unavailableMedia) Close(_ context.Context, id string) error {
	m.closed = append(m.closed, id)
	return nil
}

func TestIssueMediaIntentThroughCommands(t *testing.T) {
	for _, tc := range []struct {
		role         meeting.Role
		muted, share bool
	}{
		{meeting.RoleHost, false, true},
		{meeting.RoleGuest, false, false},
		{meeting.RoleGuest, true, false},
	} {
		store := newFakeStore()
		m := &unavailableMedia{}
		cmds := &Commands{Store: store, Media: m}
		ss := meeting.Session{ID: uuid.NewString(), OwnerID: "owner", Capacity: 100}
		store.sessions[ss.ID] = ss

		var intent meeting.JoinIntent
		if tc.role == meeting.RoleHost {
			intent = ss.HostJoinIntent()
			intent.Identity = "identity"
			intent.Name = "name"
		} else {
			intent = ss.GuestJoinIntent(meeting.Guest{ID: "g", Name: "name", Muted: tc.muted})
			intent.Identity = "identity"
		}
		_, err := cmds.signTicket(t.Context(), ss, intent)
		if !errors.Is(err, meeting.ErrMediaUnavailable) {
			t.Fatalf("error=%v, want ErrMediaUnavailable", err)
		}
		want := media.Join{
			SessionID:   ss.ID,
			Capacity:    100,
			Identity:    "identity",
			Name:        "name",
			Role:        string(tc.role),
			Microphone:  !tc.muted,
			ScreenShare: tc.share,
		}
		if m.got != want {
			t.Fatalf("join=%+v, want %+v", m.got, want)
		}
	}
}

func TestCommandMiddlewareAndIdempotentCreate(t *testing.T) {
	store := newFakeStore()
	m := &unavailableMedia{}
	var seenOps []string
	spy := writ.Middleware(func(ctx context.Context, call writ.Call, next func(context.Context) error) error {
		seenOps = append(seenOps, call.Operation)
		return next(ctx)
	})
	cmds := &Commands{Store: store, Media: m, Layers: []writ.Layer{spy}}
	queries := Queries{Reader: store, Media: m}

	// Invalid AppID rejected by writ.Validate before hitting store.
	if _, err := cmds.AddApp(t.Context(), "   "); !errors.Is(err, meeting.ErrInvalidArgument) {
		t.Fatalf("got %v, want ErrInvalidArgument", err)
	}
	key, err := cmds.AddApp(t.Context(), "tenant-a")
	if err != nil {
		t.Fatalf("AddApp failed: %v", err)
	}
	if _, err := cmds.AddApp(t.Context(), "tenant-a"); !errors.Is(err, meeting.ErrConflict) {
		t.Fatalf("duplicate AddApp got %v, want ErrConflict", err)
	}

	// AuthenticateBackend via Queries resolves tenant.
	app, err := queries.AuthenticateBackend(t.Context(), []string{"Bearer " + key})
	if err != nil || app != "tenant-a" {
		t.Fatalf("AuthenticateBackend got (%q, %v)", app, err)
	}

	// Idempotent CreateMeeting + conflict on mismatched spec.
	req := CreateMeetingCmd{AppID: "tenant-a", RequestID: "r1", OwnerID: "u1", Title: "Demo", Capacity: 2}
	s1, err := cmds.CreateMeeting(t.Context(), req)
	if err != nil {
		t.Fatalf("CreateMeeting failed: %v", err)
	}
	s2, err := cmds.CreateMeeting(t.Context(), req)
	if err != nil || s2.ID != s1.ID {
		t.Fatalf("CreateMeeting not idempotent: %+v %+v %v", s1, s2, err)
	}
	req.Title = "Different"
	if _, err := cmds.CreateMeeting(t.Context(), req); !errors.Is(err, meeting.ErrConflict) {
		t.Fatalf("mismatched replay got %v, want ErrConflict", err)
	}

	// EndSession + Cleanup closes room.
	if _, err := cmds.EndSession(t.Context(), "tenant-a", s1.ID); err != nil {
		t.Fatalf("EndSession failed: %v", err)
	}
	if err := cmds.Cleanup(t.Context()); err != nil {
		t.Fatalf("Cleanup failed: %v", err)
	}
	if len(m.closed) != 1 || m.closed[0] != s1.ID {
		t.Fatalf("expected closed session %s, got %v", s1.ID, m.closed)
	}
	if len(seenOps) == 0 {
		t.Fatal("writ middleware layer did not execute")
	}
}

func TestSnapshotPreservesSubscriptionLayer(t *testing.T) {
	subs := []media.Subscription{{Publisher: "p", Source: "camera", Layer: "low"}, {Publisher: "p", Source: "screen", Layer: "high"}, {Publisher: "p", Source: "microphone"}}
	snap := toDomainSnapshot(media.Snapshot{Connections: []media.Connection{{Subscriptions: subs}}})
	got := snap.Connections[0].Subscriptions
	if len(got) != len(subs) {
		t.Fatalf("got %d subscriptions, want %d", len(got), len(subs))
	}
	for i, want := range subs {
		if got[i].Layer != want.Layer {
			t.Errorf("%s layer = %q, want %q", want.Source, got[i].Layer, want.Layer)
		}
	}
}
