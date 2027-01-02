package meeting

import "time"

const (
	DefaultMaxCapacity       = 100
	InvitationMaxCapacity    = 2
	MaxInvitationsPerSession = 500
)

// Session is the root aggregate for a Parley meeting room.
type Session struct {
	ID        string    `json:"sessionId"`
	MeetingID string    `json:"meetingId"`
	OwnerID   string    `json:"ownerId"`
	Title     string    `json:"title"`
	Capacity  int       `json:"capacity"`
	Closed    bool      `json:"closed"`
	AllMuted  bool      `json:"allMuted"`
	MediaKind MediaKind `json:"mediaKind,omitempty"`
	Node      string    `json:"-"` // RTC node that holds the room
	Epoch     int64     `json:"-"` // grows whenever the room moves to another node
	ReadAt    time.Time `json:"-"` // database time of this read
	// DefaultCapacity means that the request left the capacity to Parley.
	DefaultCapacity bool   `json:"-"`
	Speech          Speech `json:"-"`
}

// Speech is whether the application wants what is said in a managed room. Every
// request has a revision of its own, so that a late one undoes nothing.
type Speech struct {
	On       bool
	Revision int64
}

// NeedsSpeech reports whether the node holds an older state than the session,
// as after it restarted.
func (s Session) NeedsSpeech(observed Speech) bool {
	return s.IsManaged() && observed.Revision < s.Speech.Revision && (s.Speech.On || observed.On)
}

// CreateSessionSpec describes the desired configuration for a new session.
type CreateSessionSpec struct {
	RequestID string
	OwnerID   string
	Title     string
	Capacity  int
	MediaKind MediaKind
	// DefaultCapacity is set by NormalizeAndValidate for a spec without a
	// capacity.
	DefaultCapacity bool
}

// NormalizeAndValidate checks all session creation invariants and applies the
// default capacity for the room mode.
func (spec CreateSessionSpec) NormalizeAndValidate(maxCapacity int) (CreateSessionSpec, error) {
	limit := maxCapacity
	if limit <= 0 {
		limit = DefaultMaxCapacity
	}
	if !spec.MediaKind.Valid() {
		return CreateSessionSpec{}, ErrInvalidArgument
	}
	if !spec.MediaKind.IsManaged() {
		// Invitation calls use the two-party voice protocol.
		limit = min(limit, InvitationMaxCapacity)
	}
	if spec.Capacity == 0 {
		spec.Capacity = limit
		spec.DefaultCapacity = true
	}
	if !ValidText(spec.OwnerID, 128) || !ValidText(spec.RequestID, 128) || !ValidText(spec.Title, 160) ||
		spec.Capacity < 1 || spec.Capacity > limit || spec.Capacity > DefaultMaxCapacity {
		return CreateSessionSpec{}, ErrInvalidArgument
	}
	return spec, nil
}

// Within applies the limit that the app sets for new rooms to a normalized spec.
func (spec CreateSessionSpec) Within(app AppSettings) (CreateSessionSpec, error) {
	if spec.Capacity <= app.MaxParticipants {
		return spec, nil
	}
	if !spec.DefaultCapacity {
		return CreateSessionSpec{}, ErrQuotaExceeded
	}
	spec.Capacity = app.MaxParticipants
	return spec, nil
}

// MatchesCreateSpec reports whether an existing session matches a normalized
// idempotent creation request. The app's limit may have changed since, so two
// requests without a capacity match whatever the room got.
func (s Session) MatchesCreateSpec(spec CreateSessionSpec) bool {
	return s.OwnerID == spec.OwnerID &&
		s.Title == spec.Title &&
		(s.Capacity == spec.Capacity || s.DefaultCapacity && spec.DefaultCapacity) &&
		s.MediaKind == spec.MediaKind
}

// IsManaged reports whether the session uses trusted application membership.
func (s Session) IsManaged() bool {
	return s.MediaKind.IsManaged()
}

// EnsureOpenInvitation enforces that the session is an open invitation room.
func (s Session) EnsureOpenInvitation() error {
	if s.IsManaged() {
		return ErrForbidden
	}
	if s.Closed {
		return ErrSessionEnded
	}
	return nil
}

// EnsureOpenManaged enforces that the session is an open application-managed room.
func (s Session) EnsureOpenManaged() error {
	if !s.IsManaged() {
		return ErrForbidden
	}
	if s.Closed {
		return ErrSessionEnded
	}
	return nil
}

// CanInvite enforces invitation room mode, open state, and the app's
// limit of invitations per session.
func (s Session) CanInvite(existingGuestCount int, app AppSettings) error {
	if err := s.EnsureOpenInvitation(); err != nil {
		return err
	}
	if existingGuestCount >= app.MaxInvitations {
		return ErrQuotaExceeded
	}
	return nil
}

// HasGuestSeat checks whether another guest may occupy a seat alongside the host.
func (s Session) HasGuestSeat(occupiedGuestSeats int) error {
	if occupiedGuestSeats+1 >= s.Capacity {
		return ErrFull
	}
	return nil
}

// HasMemberSeat checks whether userID can take an active seat in a managed room.
// The room owner always has a reserved seat.
func (s Session) HasMemberSeat(userID string, occupiedNonOwnerSeats int) error {
	if userID == s.OwnerID {
		return nil
	}
	if occupiedNonOwnerSeats >= s.Capacity-1 {
		return ErrFull
	}
	return nil
}

// MemberRole returns the participant role for userID in a managed session.
func (s Session) MemberRole(userID string) Role {
	if userID == s.OwnerID {
		return RoleHost
	}
	return RoleMember
}

// HostIdentity returns the media identity assigned to an invitation room's host.
func (s Session) HostIdentity() string {
	return "u-" + s.OwnerID
}

// SetAllMuted updates the room-wide microphone ban policy and reports whether it changed.
func (s *Session) SetAllMuted(muted bool) (bool, error) {
	if err := s.EnsureOpenInvitation(); err != nil {
		return false, err
	}
	if s.AllMuted == muted {
		return false, nil
	}
	s.AllMuted = muted
	return true, nil
}

// JoinIntent describes the pure media authorization intent derived from domain state.
type JoinIntent struct {
	SessionID   string
	Capacity    int
	Identity    string
	Name        string
	Role        Role
	Microphone  bool
	ScreenShare bool
	Policy      MediaKind
	Generation  int64
	Node        string
	Epoch       int64
	Speech      Speech
}

// HostJoinIntent produces the media join intent for an invitation room host.
func (s Session) HostJoinIntent() JoinIntent {
	return JoinIntent{
		SessionID:   s.ID,
		Node:        s.Node,
		Epoch:       s.Epoch,
		Capacity:    s.Capacity,
		Identity:    s.HostIdentity(),
		Name:        s.OwnerID,
		Role:        RoleHost,
		Microphone:  true,
		ScreenShare: true,
	}
}

// GuestJoinIntent produces the media join intent for an admitted invitation guest.
func (s Session) GuestJoinIntent(g Guest) JoinIntent {
	return JoinIntent{
		SessionID:   s.ID,
		Node:        s.Node,
		Epoch:       s.Epoch,
		Capacity:    s.Capacity,
		Identity:    g.MediaIdentity(),
		Name:        g.Name,
		Role:        RoleGuest,
		Microphone:  !g.EffectiveMuted(s.AllMuted),
		ScreenShare: false,
	}
}

// MemberJoinIntent produces the media join intent for an authorized managed member.
func (s Session) MemberJoinIntent(userID, displayName string, generation int64) JoinIntent {
	return JoinIntent{
		SessionID:   s.ID,
		Node:        s.Node,
		Epoch:       s.Epoch,
		Capacity:    s.Capacity,
		Identity:    userID,
		Name:        displayName,
		Role:        s.MemberRole(userID),
		Policy:      s.MediaKind,
		Generation:  generation,
		Microphone:  true,
		ScreenShare: s.MediaKind == MediaKindVideo,
		Speech:      s.Speech,
	}
}
