// Package meetings implements the application layer (CQS) for Parley's meeting
// control plane. Writes are typed writ.Command handlers built with a shared
// writ middleware chain (writ.Log, writ.Validate); reads are direct methods on
// Queries.
package meetings

import (
	"context"
	"time"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
)

// MediaClient is the outbound port to the RTC media node for invitation rooms
// and room lifecycle operations.
type MediaClient interface {
	Issue(context.Context, media.Join) (media.Ticket, error)
	Snapshot(context.Context, string) (media.Snapshot, error)
	SetGuestMuted(ctx context.Context, sessionID, identity string, muted bool) (time.Duration, error)
	Remove(ctx context.Context, sessionID, identity string) (time.Duration, error)
	Close(ctx context.Context, sessionID string) error
}

// MemberMediaClient is the optional capability implemented by media nodes that
// support application-managed audio/video meetings.
type MemberMediaClient interface {
	RemoveMember(ctx context.Context, sessionID, identity string) (time.Duration, error)
	MuteMicrophone(ctx context.Context, sessionID, identity string) error
}

// Directory verifies Ward application users when operators link room identities.
type Directory interface {
	VerifyAppUser(ctx context.Context, appID, wardUserID, authHeader string) error
}

// Store is the outbound persistence port for state-changing commands.
// Methods join any transaction carried by ctx via Tx.
type Store interface {
	// Tx executes fn within a database transaction propagated via ctx.
	Tx(ctx context.Context, fn func(ctx context.Context) error) error

	// Apps and sessions.
	InsertApp(ctx context.Context, appID string, keyHash []byte) (inserted bool, err error)
	LockApp(ctx context.Context, appID string) (maxOpen int, err error)
	FindSessionByRequest(ctx context.Context, appID, requestID string) (meeting.Session, bool, error)
	CountOpenSessions(ctx context.Context, appID string) (int, error)
	InsertSession(ctx context.Context, appID string, spec meeting.CreateSessionSpec) (meeting.Session, error)
	LockSession(ctx context.Context, appID, sessionID string) (meeting.Session, error)
	MarkSessionMediaStarted(ctx context.Context, sessionID string) error
	MarkSessionEnded(ctx context.Context, sessionID string) error
	IsSessionCleaned(ctx context.Context, sessionID string) (bool, error)
	MarkSessionCleaned(ctx context.Context, sessionID string) error
	UpdateSessionAllMuted(ctx context.Context, sessionID string, allMuted bool) error
	RenewManagedSession(ctx context.Context, sessionID string) error
	ExpireOverdueSessions(ctx context.Context) error
	UncleanedEndedSessions(ctx context.Context, limit int) ([]string, error)

	// Invitation guests.
	CountSessionGuests(ctx context.Context, sessionID string) (int, error)
	InsertGuestInvitation(ctx context.Context, sessionID string, invHash []byte) (guestID string, expiresAt time.Time, err error)
	RedeemGuestInvitation(ctx context.Context, invHash, credHash []byte, displayName string) (guestID, sessionID string, err error)
	FindGuestSessionByCredential(ctx context.Context, credHash []byte) (appID, sessionID, guestID string, err error)
	GuestByID(ctx context.Context, sessionID, guestID string) (meeting.Guest, error)
	GuestByCredentialForTicket(ctx context.Context, sessionID string, credHash []byte) (meeting.Guest, error)
	ListSessionGuests(ctx context.Context, sessionID string) ([]meeting.Guest, error)
	CountOccupiedGuestSeats(ctx context.Context, sessionID string) (int, error)
	UpdateGuestAdmission(ctx context.Context, guestID string, state meeting.GuestState) error
	UpdateGuestModeration(ctx context.Context, guestID string, state meeting.GuestState, muted, pending bool) error
	PendingGuestControl(ctx context.Context, sessionID, guestID string) (meeting.Guest, bool, error)
	CompleteGuestControl(ctx context.Context, guestID string, state meeting.GuestState, ticketWait time.Duration) error
	ApplyGuestReconcile(ctx context.Context, sessionID string, plan meeting.GuestReconcilePlan, at time.Time) error

	// Managed members and presences.
	Member(ctx context.Context, sessionID, userID string) (meeting.Member, bool, error)
	CountOccupiedNonOwnerMembers(ctx context.Context, sessionID, ownerID string) (int, error)
	ActivateMember(ctx context.Context, sessionID, userID string) (generation int64, err error)
	IsMemberAuthorized(ctx context.Context, sessionID, userID string, generation int64) (bool, error)
	IsMemberActive(ctx context.Context, sessionID, userID string) (bool, error)
	ListSessionMembers(ctx context.Context, sessionID string) (map[string]meeting.Member, error)
	QueueMemberDisconnect(ctx context.Context, sessionID, userID string, state meeting.MemberState) error
	IsMemberDisconnectPending(ctx context.Context, sessionID, userID string) (bool, error)
	CompleteMemberDisconnect(ctx context.Context, sessionID, userID string, ticketWait time.Duration) error
	SyncPresences(ctx context.Context, sessionID string, presences []meeting.ObservedPresence, at time.Time) error

	// Background reconciliation claims.
	ClaimSessionChecks(ctx context.Context, limit int) ([]meeting.ReconcileJob, error)
	ClaimGuestControls(ctx context.Context, limit int) ([]meeting.ReconcileJob, error)
	ClaimMemberControls(ctx context.Context, limit int) ([]meeting.ReconcileJob, error)

	// Admin identity links.
	SessionHasPerson(ctx context.Context, appID, sessionID, identity string) (bool, error)
	UpsertUserLink(ctx context.Context, appID, identity, wardUserID string) (bool, error)
	DeleteUserLink(ctx context.Context, appID, identity, wardUserID string) (bool, error)
}

// Reader is the outbound read-only persistence port used by Queries.
type Reader interface {
	AppByKeyHash(ctx context.Context, keyHash []byte) (string, error)
	ExistingApps(ctx context.Context, appIDs []string) ([]string, error)
	AppExists(ctx context.Context, appID string) (bool, error)
	SessionByRequest(ctx context.Context, appID, requestID string) (meeting.Session, error)
	SessionGuests(ctx context.Context, appID, sessionID string) ([]meeting.Guest, error)
	DailyUsage(ctx context.Context, appID, dayLabel string, start, end time.Time) (meeting.DailyUsage, error)
	AdminOverview(ctx context.Context, appID, usageDay string, dayStart, dayEnd time.Time) (meeting.AdminOverview, error)
	AdminSessions(ctx context.Context, filter meeting.AdminSessionFilter, pageSize int) (meeting.AdminSessionsPage, error)
	SessionExists(ctx context.Context, appID, sessionID string) (bool, error)
	SessionPeople(ctx context.Context, appID, sessionID string, limit, offset int) (meeting.AdminPeoplePage, error)
	SessionClosed(ctx context.Context, appID, sessionID string) (bool, error)
}
