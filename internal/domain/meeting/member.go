package meeting

// Member models an application-authorized participant in a managed session.
type Member struct {
	SessionID         string
	UserID            string
	Generation        int64
	State             MemberState
	DisconnectPending bool
	TicketBlocked     bool
}

// CanIssueTicket checks whether this member may receive a media join ticket.
func (m Member) CanIssueTicket() error {
	if m.State == MemberRemoved {
		return ErrForbidden
	}
	if m.TicketBlocked {
		return ErrMediaUnavailable
	}
	return nil
}

// NeedsActivation reports whether issuing a ticket must admit or reactivate the member.
func (m Member) NeedsActivation() bool {
	return m.State != MemberActive
}

// IsOlderConnection reports whether a live media connection belongs to an older
// generation of an active member. Media removal addresses an identity, so an
// older device must never revoke a newer grant.
func (m Member) IsOlderConnection(connGeneration int64) bool {
	return m.State == MemberActive && connGeneration > 0 && connGeneration < m.Generation
}

// MatchesGrant reports whether a live media connection matches the member's
// current generation, room policy, role, and microphone grant.
func (m Member) MatchesGrant(session Session, conn MediaConnection) bool {
	return conn.Generation == m.Generation &&
		conn.MatchesMember(session.MediaKind, session.MemberRole(conn.Identity), true)
}
