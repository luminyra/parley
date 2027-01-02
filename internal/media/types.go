// Package media describes the media operations and observations Parley uses.
// SessionID always names a Parley session, not a provider room.
package media

import (
	"errors"
	"time"
)

var ErrUnavailable = errors.New("media unavailable")

// ErrSpeechUnsupported means that the node has nowhere to deliver speech to, or
// is too old to record any.
var ErrSpeechUnsupported = errors.New("speech capture unsupported")

// Room addresses a session's room on the node it is assigned to. The epoch grows
// with every assignment, so a call meant for an earlier one has no effect on the
// room as it is now, and a node cannot serve a room that has moved on.
type Room struct {
	SessionID string
	Node      string
	Epoch     int64
	Managed   bool // application-managed members instead of invited guests
}

// NodeStatus is what a node reports about itself. Capacity is zero if the node
// is too old to report it.
type NodeStatus struct {
	Rooms    int  `json:"rooms"`
	Peers    int  `json:"peers"`
	Capacity int  `json:"capacity"`
	Draining bool `json:"draining"`
}

type Join struct {
	SessionID               string
	Capacity                int
	Identity, Name, Role    string
	Microphone, ScreenShare bool
	Policy                  string // empty for an invitation-based meeting
	Generation              int64  // positive for one managed membership, including its ticket refreshes
	Epoch                   int64  `json:",omitempty"`
	Node                    string `json:"-"`
	Speech                  Speech `json:",omitzero"`
}

// Speech says whether the application wants what is said in a room. The revision
// grows with every request, and a node ignores those before the one it has.
type Speech struct {
	On       bool
	Revision int64
}

const (
	PolicyAudio = "audio"
	PolicyVideo = "video"

	NativeV1Protocol = "parley-rtc.v1"
	NativeV2Protocol = "parley-rtc.v2"
)

type Ticket struct {
	AdmissionRequired bool      `json:"admissionRequired,omitempty"`
	Protocol          string    `json:"protocol,omitempty"`
	URL               string    `json:"url"`
	Token             string    `json:"token"`
	Role              string    `json:"role"`
	ExpiresAt         time.Time `json:"expiresAt"`
}

// GuestAccess represents exact guest profiles. Extra privileges or an unknown
// profile must not be treated as a match during reconciliation.
type GuestAccess int

const (
	OtherAccess GuestAccess = iota
	ListenOnly
	MicrophoneAllowed
)

func GuestProfile(muted bool) GuestAccess {
	if muted {
		return ListenOnly
	}
	return MicrophoneAllowed
}

type PublishedSources struct {
	Microphone bool `json:"microphone"`
	Camera     bool `json:"camera"`
	Screen     bool `json:"screen"`
}

// FirstMedia is a one-time receiver observation, independent of speaker output.
type FirstMedia struct {
	ElapsedMS int    `json:"elapsedMs"`
	Path      string `json:"path"`
}

type Subscription struct {
	Layer     string      `json:"layer,omitempty"`
	Publisher string      `json:"publisher"`
	Source    string      `json:"source"`
	Connected bool        `json:"connected"`
	First     *FirstMedia `json:"first,omitempty"`
}

type Connection struct {
	Subscriptions []Subscription    `json:",omitempty"`
	Published     *PublishedSources `json:",omitempty"` // nil for nodes or protocols without source reporting
	ID, Identity  string
	JoinedAt      time.Time // zero if unknown
	Access        GuestAccess
	Policy, Role  string // policy is populated only for an exact managed grant
	Microphone    bool
	Generation    int64
}

func (c Connection) MatchesMember(policy, role string, microphone bool) bool {
	return (policy == PolicyAudio || policy == PolicyVideo) && (role == "host" || role == "member") &&
		c.Policy == policy && c.Role == role && c.Microphone == microphone
}

type Snapshot struct {
	Exists      bool
	Connections []Connection
	Speech      Speech `json:",omitzero"` // also of a room where nobody is connected
}
