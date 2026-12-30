package meeting

import (
	"strings"
	"time"
)

// DailyUsage holds observed (not billable) daily usage totals for a tenant.
type DailyUsage struct {
	Day         string `json:"day"`
	Sessions    int64  `json:"sessionsCreated"`
	Connections int64  `json:"observedConnections"`
	Seconds     int64  `json:"observedParticipantSeconds"`
}

// MemberConnection represents one live member connection in a managed room.
type MemberConnection struct {
	UserID       string `json:"userId"`
	ConnectionID string `json:"connectionId"`
}

// MemberPresenceSnapshot is the backend-facing presence snapshot for a managed room.
type MemberPresenceSnapshot struct {
	ObservedAt  time.Time          `json:"observedAt"`
	Exists      bool               `json:"exists"`
	Connections []MemberConnection `json:"connections"`
}

// AdminSessionSummary is the concise session row shown in the admin overview.
type AdminSessionSummary struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Created  time.Time `json:"createdAt"`
	Capacity int       `json:"capacity"`
	Status   string    `json:"status"`
}

// AdminOverview is the tenant dashboard payload for operators.
type AdminOverview struct {
	Usage        DailyUsage            `json:"usage"`
	Sessions     []AdminSessionSummary `json:"sessions"`
	MaxOpen      int                   `json:"maxOpen"`
	OpenSessions int                   `json:"openSessions"`
}

// RoomRecord is a detailed session row returned by admin session history queries.
type RoomRecord struct {
	ID       string     `json:"id"`
	Title    string     `json:"title"`
	Created  time.Time  `json:"createdAt"`
	Expires  time.Time  `json:"expiresAt"`
	Ended    *time.Time `json:"endedAt"`
	Capacity int        `json:"capacity"`
	Kind     string     `json:"kind"`
	Status   string     `json:"status"`
	RTCNode  string     `json:"rtcNode"`
}

// AdminSessionFilter selects sessions for operator history queries.
type AdminSessionFilter struct {
	AppID      string
	Kind       RoomKind
	Status     SessionStatus
	Search     string
	Before     string
	WardUserID string
}

// NormalizeAndValidate trims and validates all filter fields.
func (f AdminSessionFilter) NormalizeAndValidate() (AdminSessionFilter, error) {
	f.Search = strings.TrimSpace(f.Search)
	if !f.Kind.Valid() || !f.Status.Valid() ||
		(f.Search != "" && !ValidText(f.Search, 512)) ||
		(f.Before != "" && !ValidUUID(f.Before)) ||
		(f.WardUserID != "" && !ValidUUID(f.WardUserID)) {
		return AdminSessionFilter{}, ErrInvalidArgument
	}
	return f, nil
}

// AdminSessionsPage is a cursor-paginated page of room records.
type AdminSessionsPage struct {
	Sessions []RoomRecord `json:"sessions"`
	Next     string       `json:"next"`
}

// RoomPerson is an application identity associated with a room (owner or member)
// and its optional linked Ward user ID.
type RoomPerson struct {
	Identity string `json:"identity"`
	Owner    bool   `json:"owner"`
	UserID   string `json:"userId"`
}

// AdminPeoplePage is an offset-paginated list of room people.
type AdminPeoplePage struct {
	People []RoomPerson
	More   bool
}

// AdminConnection is one connection in the read-only admin presence snapshot.
type AdminConnection struct {
	Subscriptions []Subscription    `json:"subscriptions,omitempty"`
	Identity      string            `json:"identity"`
	Published     *PublishedSources `json:"published"`
}

// AdminPresenceSnapshot is the read-only operator presence response.
type AdminPresenceSnapshot struct {
	ObservedAt  time.Time         `json:"observedAt"`
	Exists      bool              `json:"exists"`
	Connections []AdminConnection `json:"connections"`
}

// ReconcileJob identifies one claimed background reconciliation or control unit.
type ReconcileJob struct {
	AppID     string
	SessionID string
	TargetID  string
}

// CleanupJob is one claimed attempt to close an ended or moved room on a node. Lease
// identifies the claim, so an attempt overtaken by a later one cannot finish it.
type CleanupJob struct {
	SessionID string
	Node      string
	Epoch     int64
	Managed   bool
	Moved     bool // the session goes on, on another node
	Lease     time.Time
}

// WorkKind names a kind of background work that is divided by RTC node.
type WorkKind int

const (
	WorkRoomChecks WorkKind = iota
	WorkGuestControls
	WorkMemberControls
	WorkCleanup
	WorkMovedRooms
)
