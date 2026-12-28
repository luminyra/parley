// Package meeting models the pure domain of Parley's meeting control plane:
// sessions, invitation guests, managed members, capacity and permission
// invariants, reconciliation plans, and domain errors.
package meeting

import (
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

// MediaKind distinguishes invitation-based voice rooms from application-managed
// audio or video meetings.
type MediaKind string

const (
	MediaKindInvitation MediaKind = ""
	MediaKindAudio      MediaKind = "audio"
	MediaKindVideo      MediaKind = "video"
)

// Valid reports whether k is a supported meeting media mode.
func (k MediaKind) Valid() bool {
	return k == MediaKindInvitation || k == MediaKindAudio || k == MediaKindVideo
}

// IsManaged reports whether the session uses trusted application membership
// instead of invitation-based guest admission.
func (k MediaKind) IsManaged() bool {
	return k != MediaKindInvitation
}

// RoomKind is the operator-facing classification of a room.
type RoomKind string

const (
	RoomKindAny   RoomKind = ""
	RoomKindGuest RoomKind = "guest"
	RoomKindAudio RoomKind = "audio"
	RoomKindVideo RoomKind = "video"
)

// Valid reports whether k is a valid room kind filter.
func (k RoomKind) Valid() bool {
	return slices.Contains([]RoomKind{RoomKindAny, RoomKindGuest, RoomKindAudio, RoomKindVideo}, k)
}

// SessionStatus is the lifecycle state of a session in admin views.
type SessionStatus string

const (
	SessionStatusAny     SessionStatus = ""
	SessionStatusOpen    SessionStatus = "open"
	SessionStatusEnded   SessionStatus = "ended"
	SessionStatusExpired SessionStatus = "expired"
)

// Valid reports whether s is a valid session status filter.
func (s SessionStatus) Valid() bool {
	return slices.Contains([]SessionStatus{SessionStatusAny, SessionStatusOpen, SessionStatusEnded, SessionStatusExpired}, s)
}

// Role is a participant's media permission role within a session.
type Role string

const (
	RoleHost   Role = "host"
	RoleGuest  Role = "guest"
	RoleMember Role = "member"
)

// GuestState is the admission and moderation lifecycle state of an invited guest.
type GuestState string

const (
	GuestInvited   GuestState = "invited"
	GuestWaiting   GuestState = "waiting"
	GuestAdmitted  GuestState = "admitted"
	GuestDenied    GuestState = "denied"
	GuestRemoving  GuestState = "removing"
	GuestRemoved   GuestState = "removed"
	GuestReleasing GuestState = "releasing"
)

// GuestAction is a moderation or admission command targeting a guest.
type GuestAction string

const (
	GuestActionAdmit  GuestAction = "admit"
	GuestActionDeny   GuestAction = "deny"
	GuestActionRemove GuestAction = "remove"
	GuestActionMute   GuestAction = "mute"
	GuestActionUnmute GuestAction = "unmute"
	GuestActionLeave  GuestAction = "leave"
)

// MemberState is the lifecycle state of a managed meeting member.
type MemberState string

const (
	MemberActive  MemberState = "active"
	MemberLeft    MemberState = "left"
	MemberRemoved MemberState = "removed"
)

// ValidDisconnect reports whether s is a valid terminal or leave state for a member disconnect.
func (s MemberState) ValidDisconnect() bool {
	return s == MemberLeft || s == MemberRemoved
}

// ValidText reports whether v is non-blank, within maxLen bytes, and free of
// Unicode control characters.
func ValidText(v string, maxLen int) bool {
	return strings.TrimSpace(v) != "" && len(v) <= maxLen && strings.IndexFunc(v, unicode.IsControl) < 0
}

// ParseUUID validates and normalizes a UUID string.
func ParseUUID(s string) (string, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return "", err
	}
	return id.String(), nil
}

// ValidUUID reports whether s is a valid UUID string.
func ValidUUID(s string) bool {
	return uuid.Validate(s) == nil
}

// ParseUsageDay validates a YYYY-MM-DD usage query day and returns the UTC
// day start and exclusive end timestamps.
func ParseUsageDay(date string) (start, end time.Time, err error) {
	day, e := time.Parse(time.DateOnly, date)
	if e != nil || day.Year() < 2000 || day.Year() > 9998 {
		return time.Time{}, time.Time{}, ErrInvalidArgument
	}
	return day, day.AddDate(0, 0, 1), nil
}
