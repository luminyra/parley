package meeting

import (
	"slices"
	"strings"
	"time"
)

// GuestAccess models exact observed guest microphone profiles.
type GuestAccess int

const (
	AccessOther GuestAccess = iota
	AccessListenOnly
	AccessMicrophoneAllowed
)

// ExpectedGuestAccess returns the exact media profile expected for muted state.
func ExpectedGuestAccess(muted bool) GuestAccess {
	if muted {
		return AccessListenOnly
	}
	return AccessMicrophoneAllowed
}

// PublishedSources mirrors observed media tracks published by a connection.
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

// Subscription describes an observed media subscription.
type Subscription struct {
	Layer     string      `json:"layer,omitempty"`
	Publisher string      `json:"publisher"`
	Source    string      `json:"source"`
	Connected bool        `json:"connected"`
	First     *FirstMedia `json:"first,omitempty"`
}

// MediaConnection is a domain representation of one live connection on the media node.
type MediaConnection struct {
	Subscriptions []Subscription
	Published     *PublishedSources
	ID            string
	Identity      string
	JoinedAt      time.Time
	Access        GuestAccess
	Policy        MediaKind
	Role          Role
	Microphone    bool
	Generation    int64
}

// MatchesMember reports whether c carries an exact managed member grant.
func (c MediaConnection) MatchesMember(policy MediaKind, role Role, microphone bool) bool {
	return (policy == MediaKindAudio || policy == MediaKindVideo) &&
		(role == RoleHost || role == RoleMember) &&
		c.Policy == policy && c.Role == role && c.Microphone == microphone
}

// MediaSnapshot is a point-in-time observation of a room on the media node.
type MediaSnapshot struct {
	Exists      bool
	Connections []MediaConnection
	Speech      Speech
}

// ObservedPresence is a normalized live connection to persist in presence history.
type ObservedPresence struct {
	SID      string
	Identity string
	JoinedAt time.Time
}

// GuestReconcilePlan is the pure domain decision produced when reconciling an
// invitation session against a media snapshot.
type GuestReconcilePlan struct {
	Presences      []ObservedPresence
	DirtyGuestIDs  []string
	OnlineGuestIDs []string
	RoomExists     bool
}

// PlanGuestReconcile computes presence updates, guests needing media convergence,
// and currently online admitted guests for an invitation session.
func PlanGuestReconcile(session Session, guests []Guest, snapshot MediaSnapshot, at time.Time) GuestReconcilePlan {
	byIdentity := make(map[string]Guest, len(guests))
	for _, g := range guests {
		byIdentity[g.MediaIdentity()] = g
	}
	plan := GuestReconcilePlan{
		Presences:      make([]ObservedPresence, 0, len(snapshot.Connections)),
		DirtyGuestIDs:  []string{},
		OnlineGuestIDs: []string{},
		RoomExists:     snapshot.Exists,
	}
	hostID := session.HostIdentity()
	for _, p := range snapshot.Connections {
		g, known := byIdentity[p.Identity]
		if known {
			if g.State != GuestAdmitted || p.Access != ExpectedGuestAccess(g.EffectiveMuted(session.AllMuted)) {
				plan.DirtyGuestIDs = append(plan.DirtyGuestIDs, g.ID)
			}
			if g.State != GuestAdmitted {
				continue
			}
			plan.OnlineGuestIDs = append(plan.OnlineGuestIDs, g.ID)
		} else if p.Identity != hostID {
			continue
		}
		joined := p.JoinedAt
		if joined.IsZero() {
			joined = at
		}
		plan.Presences = append(plan.Presences, ObservedPresence{
			SID:      p.ID,
			Identity: p.Identity,
			JoinedAt: joined,
		})
	}
	return plan
}

// MemberReconcilePlan is the pure domain decision produced when reconciling a
// managed session against a media snapshot.
type MemberReconcilePlan struct {
	Presences         []ObservedPresence
	DisconnectUserIDs []string
}

// PlanMemberReconcile computes valid observed presences and unauthorized/stale
// connections to disconnect for a managed session.
func PlanMemberReconcile(session Session, known map[string]Member, snapshot MediaSnapshot, at time.Time) MemberReconcilePlan {
	plan := MemberReconcilePlan{
		Presences:         make([]ObservedPresence, 0, len(snapshot.Connections)),
		DisconnectUserIDs: []string{},
	}
	for _, p := range snapshot.Connections {
		m, ok := known[p.Identity]
		if ok && m.IsOlderConnection(p.Generation) {
			continue
		}
		if !ok || m.State != MemberActive || !m.MatchesGrant(session, p) {
			plan.DisconnectUserIDs = append(plan.DisconnectUserIDs, p.Identity)
			continue
		}
		joined := p.JoinedAt
		if joined.IsZero() {
			joined = at
		}
		plan.Presences = append(plan.Presences, ObservedPresence{
			SID:      p.ID,
			Identity: p.Identity,
			JoinedAt: joined,
		})
	}
	return plan
}

// MemberPresencePlan is the pure domain result for the backend managed presence endpoint.
type MemberPresencePlan struct {
	Snapshot          MemberPresenceSnapshot
	DisconnectUserIDs []string
}

// PlanMemberPresence validates snapshot connections, filters older generations,
// and identifies grant-mismatched members to disconnect.
func PlanMemberPresence(session Session, known map[string]Member, snapshot MediaSnapshot, at time.Time) (MemberPresencePlan, error) {
	out := MemberPresenceSnapshot{
		ObservedAt:  at,
		Exists:      snapshot.Exists,
		Connections: make([]MemberConnection, 0, len(snapshot.Connections)),
	}
	disconnects := []string{}
	for _, p := range snapshot.Connections {
		if p.Identity == "" || p.ID == "" || !snapshot.Exists {
			return MemberPresencePlan{}, ErrMediaUnavailable
		}
		if m, ok := known[p.Identity]; ok {
			if m.IsOlderConnection(p.Generation) {
				continue
			}
			if !m.MatchesGrant(session, p) {
				disconnects = append(disconnects, p.Identity)
				continue
			}
		}
		out.Connections = append(out.Connections, MemberConnection{
			UserID:       p.Identity,
			ConnectionID: p.ID,
		})
	}
	return MemberPresencePlan{Snapshot: out, DisconnectUserIDs: disconnects}, nil
}

// BuildAdminPresence validates and sorts observed connections for the read-only
// admin presence view.
func BuildAdminPresence(snapshot MediaSnapshot, at time.Time) (AdminPresenceSnapshot, error) {
	connections := make([]AdminConnection, 0, len(snapshot.Connections))
	for _, p := range snapshot.Connections {
		if !snapshot.Exists || p.Identity == "" {
			return AdminPresenceSnapshot{}, ErrMediaUnavailable
		}
		connections = append(connections, AdminConnection{
			Subscriptions: p.Subscriptions,
			Identity:      p.Identity,
			Published:     p.Published,
		})
	}
	slices.SortFunc(connections, func(a, b AdminConnection) int {
		return strings.Compare(a.Identity, b.Identity)
	})
	return AdminPresenceSnapshot{
		ObservedAt:  at,
		Exists:      snapshot.Exists,
		Connections: connections,
	}, nil
}
