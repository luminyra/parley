// Package media describes the media operations and observations Parley uses.
// SessionID always names a Parley session, not a provider room.
package media

import (
	"errors"
	"time"
)

var (
	ErrUnavailable     = errors.New("media unavailable")
	ErrInvalidEvent    = errors.New("invalid presence event")
	ErrUnverifiedEvent = errors.New("unverified presence event")
)

type Join struct {
	SessionID               string
	Capacity                int
	Identity, Name, Role    string
	Microphone, ScreenShare bool
}
type Ticket struct {
	Protocol string `json:"protocol,omitempty"`
	URL      string `json:"url"`
	Token    string `json:"token"`
	Role     string `json:"role"`
}

// GuestAccess represents exact guest profiles. Extra privileges or an unknown
// profile must not be treated as a match during reconciliation.
type GuestAccess int

const (
	OtherAccess GuestAccess = iota
	CameraOnly
	CameraAndMicrophone
)

func GuestProfile(muted bool) GuestAccess {
	if muted {
		return CameraOnly
	}
	return CameraAndMicrophone
}

type Connection struct {
	ID, Identity string
	JoinedAt     time.Time // zero if unknown
	Access       GuestAccess
}
type Snapshot struct {
	Exists      bool
	Connections []Connection
}
type Presence struct {
	SessionID, ConnectionID, Identity string
	JoinedAt                          time.Time
	LeftAt                            *time.Time
}
