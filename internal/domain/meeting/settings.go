package meeting

import "time"

const (
	// MinParticipants is the least an app can be limited to: a call needs two.
	MinParticipants = InvitationMaxCapacity
	// MinInvitations is the least number of invitations an app can be limited to.
	MinInvitations = 1
)

// AppSettings are the limits that operators set for the rooms of an app. They
// can only lower DefaultMaxCapacity and MaxInvitationsPerSession, which are the
// defaults as well.
type AppSettings struct {
	// MaxParticipants bounds the capacity of new rooms, the host included.
	// Rooms that exist keep theirs.
	MaxParticipants int `json:"maxParticipants"`
	// MaxInvitations bounds the invitations a room makes in total.
	MaxInvitations int `json:"maxInvitations"`
	// Revision grows with each change. A change names the one it was made from.
	Revision int64 `json:"revision"`
}

// Validate checks that the settings stay within what Parley supports.
func (s AppSettings) Validate() error {
	if s.MaxParticipants < MinParticipants || s.MaxParticipants > DefaultMaxCapacity ||
		s.MaxInvitations < MinInvitations || s.MaxInvitations > MaxInvitationsPerSession || s.Revision < 1 {
		return ErrInvalidArgument
	}
	return nil
}

// AppLimits are all limits of an app.
type AppLimits struct {
	AppSettings
	MaxOpen int // open rooms at a time
}

// SettingsChange records who changed an app's settings.
type SettingsChange struct {
	Revision        int64     `json:"revision"`
	ChangedAt       time.Time `json:"changedAt"`
	Actor           string    `json:"actor"` // Ward user ID of the operator
	OldParticipants int       `json:"oldMaxParticipants"`
	NewParticipants int       `json:"newMaxParticipants"`
	OldInvitations  int       `json:"oldMaxInvitations"`
	NewInvitations  int       `json:"newMaxInvitations"`
	// Via is the MCP client through which an AI made the change for the
	// operator. It is empty for a change made in the console.
	Via string `json:"via,omitempty"`
}

// Range is what a setting may be set to.
type Range struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// SettingsRanges are the ranges of AppSettings.
type SettingsRanges struct {
	MaxParticipants Range `json:"maxParticipants"`
	MaxInvitations  Range `json:"maxInvitations"`
}

// AdminSettings is the settings page of an app for operators.
type AdminSettings struct {
	Settings AppSettings      `json:"settings"`
	Ranges   SettingsRanges   `json:"ranges"`
	Changes  []SettingsChange `json:"changes"` // newest first
}
