package meeting

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCreateSessionSpecNormalizationAndInvariants(t *testing.T) {
	// Invitation room caps capacity at 2 and defaults to 2.
	spec, err := (CreateSessionSpec{
		RequestID: "req-1",
		OwnerID:   "owner-1",
		Title:     "Standup",
	}).NormalizeAndValidate(100)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if spec.Capacity != 2 {
		t.Fatalf("got capacity %d, want 2", spec.Capacity)
	}

	// Invitation room rejects capacity > 2.
	if _, err := (CreateSessionSpec{
		RequestID: "req-1",
		OwnerID:   "owner-1",
		Title:     "Standup",
		Capacity:  3,
	}).NormalizeAndValidate(100); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("got %v, want ErrInvalidArgument", err)
	}

	// Managed room defaults to maxCapacity (or 100).
	managed, err := (CreateSessionSpec{
		RequestID: "req-2",
		OwnerID:   "owner-1",
		Title:     "All Hands",
		MediaKind: MediaKindVideo,
	}).NormalizeAndValidate(50)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if managed.Capacity != 50 {
		t.Fatalf("got capacity %d, want 50", managed.Capacity)
	}

	// Invalid media kind rejected.
	if _, err := (CreateSessionSpec{
		RequestID: "req-3",
		OwnerID:   "owner-1",
		Title:     "Bad",
		MediaKind: MediaKind("screen"),
	}).NormalizeAndValidate(100); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("got %v, want ErrInvalidArgument", err)
	}

	// Control characters in title rejected.
	if _, err := (CreateSessionSpec{
		RequestID: "req-4",
		OwnerID:   "owner-1",
		Title:     "bad\ntitle",
	}).NormalizeAndValidate(100); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("got %v, want ErrInvalidArgument", err)
	}
}

func TestAppSettings(t *testing.T) {
	for _, tc := range []struct {
		participants, invitations int
		valid                     bool
	}{{100, 500, true}, {2, 1, true}, {1, 500, false}, {101, 500, false}, {100, 0, false}, {100, 501, false}} {
		err := AppSettings{MaxParticipants: tc.participants, MaxInvitations: tc.invitations, Revision: 1}.Validate()
		if (err == nil) != tc.valid {
			t.Errorf("%d participants, %d invitations: %v", tc.participants, tc.invitations, err)
		}
	}

	app := AppSettings{MaxParticipants: 12, MaxInvitations: 500, Revision: 2}
	spec := func(kind MediaKind, capacity int) CreateSessionSpec {
		t.Helper()
		out, err := CreateSessionSpec{RequestID: "r", OwnerID: "o", Title: "t", MediaKind: kind, Capacity: capacity}.NormalizeAndValidate(0)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, tc := range []struct {
		kind            MediaKind
		capacity, wants int
	}{{MediaKindVideo, 0, 12}, {MediaKindVideo, 12, 12}, {MediaKindAudio, 5, 5}, {"", 0, 2}} {
		if got, err := spec(tc.kind, tc.capacity).Within(app); err != nil || got.Capacity != tc.wants {
			t.Errorf("%q with %d: got %d, %v", tc.kind, tc.capacity, got.Capacity, err)
		}
	}
	if _, err := spec(MediaKindVideo, 13).Within(app); !errors.Is(err, ErrQuotaExceeded) {
		t.Errorf("over the limit: %v", err)
	}

	room := Session{OwnerID: "o", Title: "t", MediaKind: MediaKindVideo, Capacity: 12, DefaultCapacity: true}
	if !room.MatchesCreateSpec(spec(MediaKindVideo, 0)) || room.MatchesCreateSpec(spec(MediaKindVideo, 50)) {
		t.Error("a retry without a capacity must find its room, and another capacity must not")
	}
	room.DefaultCapacity = false
	if room.MatchesCreateSpec(spec(MediaKindVideo, 0)) {
		t.Error("a request without a capacity found a room that asked for one")
	}
}

func TestSessionPermissionsAndJoinIntents(t *testing.T) {
	inv := Session{ID: "s1", OwnerID: "host", Capacity: 2}
	if err := inv.EnsureOpenInvitation(); err != nil {
		t.Fatalf("expected open invitation: %v", err)
	}
	if err := inv.EnsureOpenManaged(); !errors.Is(err, ErrForbidden) {
		t.Fatalf("got %v, want ErrForbidden", err)
	}
	lowered := AppSettings{MaxParticipants: 100, MaxInvitations: 3, Revision: 2}
	if err := inv.CanInvite(3, lowered); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("got %v, want ErrQuotaExceeded", err)
	}
	if err := inv.CanInvite(2, lowered); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := inv.HasGuestSeat(1); !errors.Is(err, ErrFull) {
		t.Fatalf("got %v, want ErrFull", err)
	}
	if err := inv.HasGuestSeat(0); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	hostIntent := inv.HostJoinIntent()
	if hostIntent.Identity != "u-host" || hostIntent.Role != RoleHost || !hostIntent.Microphone || !hostIntent.ScreenShare {
		t.Fatalf("unexpected host intent: %+v", hostIntent)
	}

	g := Guest{ID: "g1", Name: "Alice", State: GuestAdmitted, Muted: false}
	guestIntent := inv.GuestJoinIntent(g)
	if guestIntent.Identity != "g-g1" || guestIntent.Role != RoleGuest || !guestIntent.Microphone || guestIntent.ScreenShare {
		t.Fatalf("unexpected guest intent: %+v", guestIntent)
	}

	changed, err := inv.SetAllMuted(true)
	if err != nil || !changed || !inv.AllMuted {
		t.Fatalf("expected all muted toggle: changed=%v err=%v", changed, err)
	}
	if inv.GuestJoinIntent(g).Microphone {
		t.Fatal("guest microphone must be closed when session is all-muted")
	}

	managed := Session{ID: "s2", OwnerID: "host", Capacity: 3, MediaKind: MediaKindVideo}
	if managed.MemberRole("host") != RoleHost || managed.MemberRole("bob") != RoleMember {
		t.Fatal("incorrect managed roles")
	}
	if err := managed.HasMemberSeat("host", 2); err != nil {
		t.Fatalf("owner seat should always be reserved: %v", err)
	}
	if err := managed.HasMemberSeat("bob", 2); !errors.Is(err, ErrFull) {
		t.Fatalf("got %v, want ErrFull", err)
	}
	memIntent := managed.MemberJoinIntent("bob", "Bob", 3)
	if memIntent.Policy != MediaKindVideo || memIntent.Role != RoleMember || memIntent.Generation != 3 || !memIntent.ScreenShare {
		t.Fatalf("unexpected member intent: %+v", memIntent)
	}
}

func TestGuestStateMachine(t *testing.T) {
	ss := Session{ID: "s1", OwnerID: "host", Capacity: 2}
	g := Guest{ID: "g1", Name: "Guest", State: GuestWaiting}

	// Capacity full refuses admit.
	if _, _, err := g.DecideAdmission(GuestActionAdmit, ss, 1); !errors.Is(err, ErrFull) {
		t.Fatalf("got %v, want ErrFull", err)
	}
	// Admit succeeds when seat is free.
	changed, ctrl, err := g.DecideAdmission(GuestActionAdmit, ss, 0)
	if err != nil || !changed || ctrl.State != GuestAdmitted || ctrl.Muted != nil || ctrl.Pending != nil {
		t.Fatalf("unexpected admit result: changed=%v ctrl=%+v err=%v", changed, ctrl, err)
	}
	// Repeat admit is idempotent no-op.
	changed, _, err = g.DecideAdmission(GuestActionAdmit, ss, 1)
	if err != nil || changed {
		t.Fatalf("repeat admit should be idempotent: changed=%v err=%v", changed, err)
	}
	// Mute sets pending.
	ctrl, err = g.Moderate(GuestActionMute)
	if err != nil || !g.Muted || !g.Pending || ctrl.Muted == nil || !*ctrl.Muted || ctrl.Pending == nil || !*ctrl.Pending {
		t.Fatalf("unexpected mute result: g=%+v ctrl=%+v err=%v", g, ctrl, err)
	}
	// While pending, ticket evaluation returns syncing.
	if dec, err := g.EvaluateTicket(); err != nil || dec != TicketSyncing {
		t.Fatalf("got (%v, %v), want syncing", dec, err)
	}
	// Plan media apply for admitted guest mutes.
	plan, err := g.PlanMediaApply(false)
	if err != nil || plan.Operation != GuestMediaOpSetMuted || !plan.Muted || plan.NextState != GuestAdmitted {
		t.Fatalf("unexpected media plan: %+v err=%v", plan, err)
	}
	// Leave transitions to releasing -> waiting on apply.
	if _, err := g.Moderate(GuestActionLeave); err != nil || g.State != GuestReleasing {
		t.Fatalf("expected releasing, got %+v err=%v", g, err)
	}
	plan, err = g.PlanMediaApply(false)
	if err != nil || plan.Operation != GuestMediaOpRemove || plan.NextState != GuestWaiting {
		t.Fatalf("unexpected release plan: %+v err=%v", plan, err)
	}
	// Remove from releasing transitions to removing -> removed on apply.
	if _, err := g.Moderate(GuestActionRemove); err != nil || g.State != GuestRemoving {
		t.Fatalf("expected removing, got %+v err=%v", g, err)
	}
	plan, err = g.PlanMediaApply(false)
	if err != nil || plan.Operation != GuestMediaOpRemove || plan.NextState != GuestRemoved {
		t.Fatalf("unexpected remove plan: %+v err=%v", plan, err)
	}
}

func TestMemberAndReconcilePlans(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ss := Session{ID: "s1", OwnerID: "host", Capacity: 4, MediaKind: MediaKindAudio}
	known := map[string]Member{
		"alice": {UserID: "alice", State: MemberActive, Generation: 2},
		"bob":   {UserID: "bob", State: MemberRemoved, Generation: 1},
	}
	snap := MediaSnapshot{
		Exists: true,
		Connections: []MediaConnection{
			// Older generation of active member: ignored, never disconnects newer grant.
			{ID: "c1", Identity: "alice", Policy: MediaKindAudio, Role: RoleMember, Microphone: true, Generation: 1},
			// Current matching generation of active member: kept.
			{ID: "c2", Identity: "alice", Policy: MediaKindAudio, Role: RoleMember, Microphone: true, Generation: 2},
			// Removed member still connected: queued for disconnect.
			{ID: "c3", Identity: "bob", Policy: MediaKindAudio, Role: RoleMember, Microphone: true, Generation: 1},
			// Unknown identity: queued for disconnect in reconcile.
			{ID: "c4", Identity: "stranger", Policy: MediaKindAudio, Role: RoleMember, Microphone: true, Generation: 1},
		},
	}
	plan := PlanMemberReconcile(ss, known, snap, now)
	if len(plan.Presences) != 1 || plan.Presences[0].SID != "c2" {
		t.Fatalf("unexpected presences: %+v", plan.Presences)
	}
	if len(plan.DisconnectUserIDs) != 2 || plan.DisconnectUserIDs[0] != "bob" || plan.DisconnectUserIDs[1] != "stranger" {
		t.Fatalf("unexpected disconnects: %+v", plan.DisconnectUserIDs)
	}

	// Admin presence sorts by identity.
	adminPres, err := BuildAdminPresence(snap, now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(adminPres.Connections) != 4 || adminPres.Connections[0].Identity != "alice" || adminPres.Connections[3].Identity != "stranger" {
		t.Fatalf("unexpected sorted admin presence: %+v", adminPres.Connections)
	}
}

func TestCredentialsAndUsageDay(t *testing.T) {
	secret := NewSecret(AppKeyPrefix)
	if !strings.HasPrefix(secret, AppKeyPrefix) || len(secret) != len(AppKeyPrefix)+43 {
		t.Fatalf("bad secret format: %q", secret)
	}
	got, err := ExtractBackendKey([]string{"Bearer " + secret})
	if err != nil || got != secret {
		t.Fatalf("got (%q, %v)", got, err)
	}
	if _, err := ExtractBackendKey([]string{"Bearer " + secret, "Bearer " + secret}); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("duplicate auth header must be rejected: %v", err)
	}
	if _, _, err := ParseUsageDay("1999-12-31"); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("year < 2000 must fail: %v", err)
	}
	start, end, err := ParseUsageDay("2026-12-28")
	if err != nil || end.Sub(start) != 24*time.Hour {
		t.Fatalf("bad usage day range: %v %v %v", start, end, err)
	}
}
