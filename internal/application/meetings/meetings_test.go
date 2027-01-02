package meetings

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/writ"
)

type fakeStore struct {
	mu       sync.Mutex // jobs of one pass run concurrently
	apps     map[string][]byte
	maxOpen  map[string]int
	settings map[string]meeting.AppSettings
	changes  []meeting.SettingsChange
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
		settings: map[string]meeting.AppSettings{},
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
	f.settings[appID] = meeting.AppSettings{MaxParticipants: 100, MaxInvitations: 500, Revision: 1}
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
func (f *fakeStore) LockApp(_ context.Context, appID string) (meeting.AppLimits, error) {
	limit, ok := f.maxOpen[appID]
	if !ok {
		return meeting.AppLimits{}, meeting.ErrNotFound
	}
	return meeting.AppLimits{MaxOpen: limit, AppSettings: f.settings[appID]}, nil
}
func (f *fakeStore) AppSettings(_ context.Context, appID string) (meeting.AppSettings, error) {
	s, ok := f.settings[appID]
	if !ok {
		return meeting.AppSettings{}, meeting.ErrNotFound
	}
	return s, nil
}
func (f *fakeStore) SaveAppSettings(_ context.Context, appID, actor, _ string, old, next meeting.AppSettings) error {
	f.settings[appID] = next
	f.changes = append(f.changes, meeting.SettingsChange{
		Revision: next.Revision, Actor: actor, OldParticipants: old.MaxParticipants, NewParticipants: next.MaxParticipants,
		OldInvitations: old.MaxInvitations, NewInvitations: next.MaxInvitations,
	})
	return nil
}
func (f *fakeStore) SettingsChanges(context.Context, string, int) ([]meeting.SettingsChange, error) {
	return f.changes, nil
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
func (f *fakeStore) InsertSession(_ context.Context, appID string, spec meeting.CreateSessionSpec, node string) (meeting.Session, error) {
	ss := meeting.Session{
		ID:        uuid.NewString(),
		MeetingID: uuid.NewString(),
		OwnerID:   spec.OwnerID,
		Title:     spec.Title,
		Capacity:  spec.Capacity,
		MediaKind: spec.MediaKind,
		Node:      node,

		DefaultCapacity: spec.DefaultCapacity,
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
func (f *fakeStore) LeaseSessionCleanup(_ context.Context, sessionID string) (meeting.CleanupJob, bool, error) {
	return meeting.CleanupJob{SessionID: sessionID}, f.ended[sessionID] && !f.cleaned[sessionID], nil
}
func (f *fakeStore) CompleteSessionCleanup(_ context.Context, job meeting.CleanupJob) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleaned[job.SessionID] = true
	return nil
}
func (f *fakeStore) RequeueSessionCleanup(_ context.Context, sessionID string) error {
	f.cleaned[sessionID] = false
	return nil
}
func (f *fakeStore) UpdateSessionAllMuted(_ context.Context, sessionID string, allMuted bool) error {
	ss := f.sessions[sessionID]
	ss.AllMuted = allMuted
	f.sessions[sessionID] = ss
	return nil
}
func (f *fakeStore) UpdateSessionSpeech(_ context.Context, sessionID string, on bool) (meeting.Speech, error) {
	ss := f.sessions[sessionID]
	ss.Speech = meeting.Speech{On: on, Revision: ss.Speech.Revision + 1}
	f.sessions[sessionID] = ss
	return ss.Speech, nil
}
func (f *fakeStore) RenewManagedSession(_ context.Context, _ string) error { return nil }
func (f *fakeStore) ExpireOverdueSessions(_ context.Context) error         { return nil }
func (f *fakeStore) PlaceRoom(_ context.Context, nodes []string, _ int, _ *meeting.Session) (string, error) {
	return nodes[0], nil
}
func (f *fakeStore) RecordNodeStatus(context.Context, string, *media.NodeStatus) error { return nil }
func (f *fakeStore) IsNodeLost(context.Context, string, time.Duration) (bool, error) {
	return false, nil
}
func (f *fakeStore) NodesInUse(context.Context) ([]string, error) { return nil, nil }
func (f *fakeStore) OpenSessionsOn(context.Context, string, int) ([]meeting.ReconcileJob, error) {
	return nil, nil
}
func (f *fakeStore) MoveSession(context.Context, meeting.Session, string) error  { return nil }
func (f *fakeStore) ExpireMovedRooms(context.Context) error                      { return nil }
func (f *fakeStore) CompleteMovedRoom(context.Context, meeting.CleanupJob) error { return nil }
func (f *fakeStore) ClaimMovedRooms(context.Context, string, int) ([]meeting.CleanupJob, error) {
	return nil, nil
}
func (f *fakeStore) NodesWithWork(_ context.Context, _ meeting.WorkKind) ([]string, error) {
	return []string{"default"}, nil
}
func (f *fakeStore) ClaimSessionCleanups(_ context.Context, _ string, _ int) ([]meeting.CleanupJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []meeting.CleanupJob
	for id := range f.ended {
		if !f.cleaned[id] {
			out = append(out, meeting.CleanupJob{SessionID: id})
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
func (f *fakeStore) LeaseGuestControl(_ context.Context, _, guestID string) (meeting.Guest, time.Time, bool, error) {
	g, ok := f.guests[guestID]
	return g, time.Time{}, ok && g.Pending, nil
}
func (f *fakeStore) CompleteGuestControl(_ context.Context, guestID string, _ time.Time, state meeting.GuestState, _ time.Duration) (bool, error) {
	g := f.guests[guestID]
	g.State, g.Pending = state, false
	f.guests[guestID] = g
	return true, nil
}
func (f *fakeStore) RequeueGuestControl(_ context.Context, _ string) error { return nil }
func (f *fakeStore) ApplyGuestReconcile(_ context.Context, _ string, _ meeting.GuestReconcilePlan, _, _ time.Time) error {
	return nil
}
func (f *fakeStore) Member(_ context.Context, _, _ string) (meeting.Member, bool, error) {
	return meeting.Member{}, false, nil
}
func (f *fakeStore) CountOccupiedNonOwnerMembers(_ context.Context, _, _ string) (int, error) {
	return 0, nil
}
func (f *fakeStore) ActivateMember(_ context.Context, _, _ string, _ int64) error { return nil }
func (f *fakeStore) IsMemberAuthorized(_ context.Context, _, _ string, _ int64) (bool, error) {
	return false, nil
}
func (f *fakeStore) IsMemberActive(_ context.Context, _, _ string) (bool, error) { return false, nil }
func (f *fakeStore) ListSessionMembers(_ context.Context, _ string) (map[string]meeting.Member, error) {
	return map[string]meeting.Member{}, nil
}
func (f *fakeStore) QueueMemberDisconnect(_ context.Context, _, _ string, _ meeting.MemberState, _ int64) error {
	return nil
}
func (f *fakeStore) LeaseMemberDisconnect(_ context.Context, _, _ string) (int64, bool, error) {
	return 0, false, nil
}
func (f *fakeStore) CompleteMemberDisconnect(_ context.Context, _, _ string, _ int64, _ time.Duration) error {
	return nil
}
func (f *fakeStore) SyncPresences(_ context.Context, _ string, _ []meeting.ObservedPresence, _ time.Time) error {
	return nil
}
func (f *fakeStore) ClaimSessionChecks(_ context.Context, _ string, _ int) ([]meeting.ReconcileJob, error) {
	return nil, nil
}
func (f *fakeStore) ClaimGuestControls(_ context.Context, _ string, _ int) ([]meeting.ReconcileJob, error) {
	return nil, nil
}
func (f *fakeStore) ClaimMemberControls(_ context.Context, _ string, _ int) ([]meeting.ReconcileJob, error) {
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
func (f *fakeStore) SessionByID(ctx context.Context, appID, sessionID string) (meeting.Session, error) {
	return f.LockSession(ctx, appID, sessionID)
}

type unavailableMedia struct {
	got    media.Join
	closed []string
}

func (m *unavailableMedia) Issue(_ context.Context, j media.Join) (media.Ticket, error) {
	m.got = j
	return media.Ticket{}, media.ErrUnavailable
}
func (m *unavailableMedia) Snapshot(context.Context, media.Room) (media.Snapshot, error) {
	return media.Snapshot{}, media.ErrUnavailable
}
func (m *unavailableMedia) Mute(context.Context, media.Room, string, bool) (time.Duration, error) {
	return 0, nil
}
func (m *unavailableMedia) Remove(context.Context, media.Room, string, int64) (time.Duration, error) {
	return 0, nil
}
func (m *unavailableMedia) Speech(context.Context, media.Room, media.Speech) error {
	return media.ErrUnavailable
}
func (m *unavailableMedia) Close(_ context.Context, r media.Room) error {
	m.closed = append(m.closed, r.SessionID)
	return nil
}
func (m *unavailableMedia) Leave(context.Context, media.Room) error { return nil }
func (m *unavailableMedia) Status(context.Context, string) (media.NodeStatus, error) {
	return media.NodeStatus{}, media.ErrUnavailable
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
		_, err := cmds.signTicket(t.Context(), intent)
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

func TestUpdateSettings(t *testing.T) {
	ctx := t.Context()
	store := newFakeStore()
	cmds := &Commands{Store: store, Media: &unavailableMedia{}}
	const app = "tenant"
	if _, err := cmds.AddApp(ctx, app); err != nil {
		t.Fatal(err)
	}
	create := func(request string, capacity int) (meeting.Session, error) {
		return cmds.CreateMeeting(ctx, CreateMeetingCmd{AppID: app, RequestID: request, OwnerID: "u", Title: "t", Capacity: capacity, MediaKind: meeting.MediaKindVideo})
	}
	before, err := create("before", 0)
	if err != nil || before.Capacity != 100 {
		t.Fatal(before, err)
	}
	explicit, err := create("explicit", 80)
	if err != nil {
		t.Fatal(err)
	}
	set := func(participants, invitations int, revision int64) (meeting.AppSettings, error) {
		return cmds.UpdateSettings(ctx, UpdateSettingsCmd{AppID: app, Actor: "operator", Settings: meeting.AppSettings{
			MaxParticipants: participants, MaxInvitations: invitations, Revision: revision,
		}})
	}
	if got, err := set(100, 500, 1); err != nil || got.Revision != 1 || len(store.changes) != 0 {
		t.Fatalf("saving the same settings: %+v, %v, %d changes", got, err, len(store.changes))
	}
	if got, err := set(10, 1, 1); err != nil || got.Revision != 2 {
		t.Fatal(got, err)
	}
	if len(store.changes) != 1 || store.changes[0].Actor != "operator" || store.changes[0].OldParticipants != 100 || store.changes[0].NewParticipants != 10 {
		t.Fatalf("recorded %+v", store.changes)
	}
	if _, err := set(20, 1, 1); !errors.Is(err, meeting.ErrConflict) {
		t.Fatalf("a stale change: %v", err)
	}
	if _, err := set(101, 1, 2); !errors.Is(err, meeting.ErrInvalidArgument) {
		t.Fatalf("more than Parley supports: %v", err)
	}

	// Rooms that exist keep their capacity, and retries still find them.
	for request, want := range map[string]meeting.Session{"before": before, "explicit": explicit} {
		capacity := 0
		if request == "explicit" {
			capacity = 80
		}
		if got, err := create(request, capacity); err != nil || got.ID != want.ID || got.Capacity != want.Capacity {
			t.Errorf("retry of %s: %+v, %v", request, got, err)
		}
	}
	if got, err := create("after", 0); err != nil || got.Capacity != 10 {
		t.Errorf("a new room: %+v, %v", got, err)
	}
	if _, err := create("large", 11); !errors.Is(err, meeting.ErrQuotaExceeded) {
		t.Errorf("a new room over the limit: %v", err)
	}

	call, err := cmds.CreateMeeting(ctx, CreateMeetingCmd{AppID: app, RequestID: "call", OwnerID: "u", Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cmds.CreateInvitation(ctx, app, call.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := cmds.CreateInvitation(ctx, app, call.ID); !errors.Is(err, meeting.ErrQuotaExceeded) {
		t.Errorf("an invitation over the limit: %v", err)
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

// foreignMedia signs tickets for a media server other than parley-rtc.
type foreignMedia struct {
	unavailableMedia
	ticket media.Ticket
}

func (m *foreignMedia) Issue(context.Context, media.Join) (media.Ticket, error) { return m.ticket, nil }

func TestTicketIsOpaque(t *testing.T) {
	store := newFakeStore()
	ss := meeting.Session{ID: uuid.NewString(), OwnerID: "owner", Capacity: 2, MediaKind: meeting.MediaKindVideo}
	store.sessions[ss.ID] = ss
	m := &foreignMedia{ticket: media.Ticket{Protocol: "other.v7", URL: "https://media.example/join", Token: "opaque", Role: "host", ExpiresAt: time.Now().Add(time.Minute)}}
	got, err := (&Commands{Store: store, Media: m}).IssueMemberTicket(t.Context(), IssueMemberTicketCmd{AppID: "app", SessionID: ss.ID, UserID: "owner"})
	if err != nil || got != m.ticket {
		t.Fatalf("ticket changed on its way to the client: %+v, %v", got, err)
	}
}
