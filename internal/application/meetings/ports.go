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

// Media is the outbound port to the RTC nodes. Nothing in it is specific to one
// media server: a ticket is opaque, and is passed to the client as issued.
//
// Calls may be repeated. Remove and Mute return how long tickets issued before
// the call can still be used, zero if the call revoked them.
type Media interface {
	Issue(ctx context.Context, join media.Join) (media.Ticket, error)
	Snapshot(ctx context.Context, room media.Room) (media.Snapshot, error)
	// Remove disconnects a participant. A positive generation spares connections
	// and tickets of a later membership.
	Remove(ctx context.Context, room media.Room, identity string, generation int64) (time.Duration, error)
	// Mute sets a guest's microphone permission. For a managed member it only
	// stops the current publication, and muted must be true.
	Mute(ctx context.Context, room media.Room, identity string, muted bool) (time.Duration, error)
	// Speech has the node deliver what is said in a managed room to the
	// application, or stop that. media.ErrSpeechUnsupported is final.
	Speech(ctx context.Context, room media.Room, want media.Speech) error
	Close(ctx context.Context, room media.Room) error
	// Leave closes a room that another node has taken over. Its participants are
	// told to reconnect, not that the meeting is over.
	Leave(ctx context.Context, room media.Room) error
	// Status asks a node how it is. An error means that it did not answer.
	Status(ctx context.Context, node string) (media.NodeStatus, error)
}

// NodeHealth is the optional capability of a media client that stops calling a
// failing node. Ready returns nil if the node takes calls. It may probe a node
// that is due for another try, so it can block like any media call.
type NodeHealth interface {
	Ready(ctx context.Context, node string) error
}

// Directory verifies Ward application users when operators link room identities.
type Directory interface {
	VerifyAppUser(ctx context.Context, appID, wardUserID, authHeader string) error
}

// Store is the outbound persistence port for state-changing commands.
// Methods join any transaction carried by ctx via Tx. Never call the media node
// inside one: it holds a pooled connection, and usually the session lock.
type Store interface {
	// Tx executes fn within a database transaction propagated via ctx.
	Tx(ctx context.Context, fn func(ctx context.Context) error) error

	// Apps and sessions.
	InsertApp(ctx context.Context, appID string, keyHash []byte) (inserted bool, err error)
	LockApp(ctx context.Context, appID string) (meeting.AppLimits, error)
	AppSettings(ctx context.Context, appID string) (meeting.AppSettings, error)
	// SaveAppSettings stores next and records that actor changed old to it, and
	// via which MCP client, if any.
	SaveAppSettings(ctx context.Context, appID, actor, via string, old, next meeting.AppSettings) error
	FindSessionByRequest(ctx context.Context, appID, requestID string) (meeting.Session, bool, error)
	CountOpenSessions(ctx context.Context, appID string) (int, error)
	InsertSession(ctx context.Context, appID string, spec meeting.CreateSessionSpec, node string) (meeting.Session, error)
	LockSession(ctx context.Context, appID, sessionID string) (meeting.Session, error)
	MarkSessionMediaStarted(ctx context.Context, sessionID string) error
	MarkSessionEnded(ctx context.Context, sessionID string) error
	UpdateSessionAllMuted(ctx context.Context, sessionID string, allMuted bool) error
	// UpdateSessionSpeech stores a request under the next revision, and has the
	// session checked soon in case the node does not get it.
	UpdateSessionSpeech(ctx context.Context, sessionID string, on bool) (meeting.Speech, error)
	RenewManagedSession(ctx context.Context, sessionID string) error
	ExpireOverdueSessions(ctx context.Context) error
	// PlaceRoom picks the node with the most unreserved seats that can hold
	// capacity more, and keeps other placements out until the transaction ends.
	// It returns meeting.ErrNoCapacity if there is none. A move skips the nodes
	// that may still hold the session, and those that do not answer.
	PlaceRoom(ctx context.Context, nodes []string, capacity int, move *meeting.Session) (string, error)
	RecordNodeStatus(ctx context.Context, node string, status *media.NodeStatus) error
	IsNodeLost(ctx context.Context, node string, after time.Duration) (bool, error)
	NodesInUse(ctx context.Context) ([]string, error)
	OpenSessionsOn(ctx context.Context, node string, limit int) ([]meeting.ReconcileJob, error)
	MoveSession(ctx context.Context, from meeting.Session, node string) error
	LeaseSessionCleanup(ctx context.Context, sessionID string) (meeting.CleanupJob, bool, error)
	CompleteSessionCleanup(ctx context.Context, job meeting.CleanupJob) error
	ExpireMovedRooms(ctx context.Context) error
	CompleteMovedRoom(ctx context.Context, job meeting.CleanupJob) error
	RequeueSessionCleanup(ctx context.Context, sessionID string) error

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
	LeaseGuestControl(ctx context.Context, sessionID, guestID string) (guest meeting.Guest, lease time.Time, pending bool, err error)
	CompleteGuestControl(ctx context.Context, guestID string, lease time.Time, state meeting.GuestState, ticketWait time.Duration) (completed bool, err error)
	RequeueGuestControl(ctx context.Context, guestID string) error
	ApplyGuestReconcile(ctx context.Context, sessionID string, plan meeting.GuestReconcilePlan, asked, at time.Time) error

	// Managed members and presences.
	Member(ctx context.Context, sessionID, userID string) (meeting.Member, bool, error)
	CountOccupiedNonOwnerMembers(ctx context.Context, sessionID, ownerID string) (int, error)
	ActivateMember(ctx context.Context, sessionID, userID string, generation int64) error
	IsMemberAuthorized(ctx context.Context, sessionID, userID string, generation int64) (bool, error)
	IsMemberActive(ctx context.Context, sessionID, userID string) (bool, error)
	ListSessionMembers(ctx context.Context, sessionID string) (map[string]meeting.Member, error)
	QueueMemberDisconnect(ctx context.Context, sessionID, userID string, state meeting.MemberState, observed int64) error
	LeaseMemberDisconnect(ctx context.Context, sessionID, userID string) (generation int64, pending bool, err error)
	CompleteMemberDisconnect(ctx context.Context, sessionID, userID string, generation int64, ticketWait time.Duration) error
	SyncPresences(ctx context.Context, sessionID string, presences []meeting.ObservedPresence, at time.Time) error

	// Background claims, one node at a time.
	NodesWithWork(ctx context.Context, kind meeting.WorkKind) ([]string, error)
	ClaimSessionChecks(ctx context.Context, node string, limit int) ([]meeting.ReconcileJob, error)
	ClaimGuestControls(ctx context.Context, node string, limit int) ([]meeting.ReconcileJob, error)
	ClaimMemberControls(ctx context.Context, node string, limit int) ([]meeting.ReconcileJob, error)
	ClaimSessionCleanups(ctx context.Context, node string, limit int) ([]meeting.CleanupJob, error)
	ClaimMovedRooms(ctx context.Context, node string, limit int) ([]meeting.CleanupJob, error)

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
	AppSettings(ctx context.Context, appID string) (meeting.AppSettings, error)
	SettingsChanges(ctx context.Context, appID string, limit int) ([]meeting.SettingsChange, error)
	SessionByRequest(ctx context.Context, appID, requestID string) (meeting.Session, error)
	SessionGuests(ctx context.Context, appID, sessionID string) ([]meeting.Guest, error)
	DailyUsage(ctx context.Context, appID, dayLabel string, start, end time.Time) (meeting.DailyUsage, error)
	AdminOverview(ctx context.Context, appID, usageDay string, dayStart, dayEnd time.Time) (meeting.AdminOverview, error)
	AdminSessions(ctx context.Context, filter meeting.AdminSessionFilter, pageSize int) (meeting.AdminSessionsPage, error)
	SessionExists(ctx context.Context, appID, sessionID string) (bool, error)
	SessionPeople(ctx context.Context, appID, sessionID string, limit, offset int) (meeting.AdminPeoplePage, error)
	SessionByID(ctx context.Context, appID, sessionID string) (meeting.Session, error)
}
