package meetings

import (
	"context"
	"errors"
	"time"

	"github.com/luminyra/parley/internal/domain/meeting"
)

// Queries provides direct, lightweight read-only operations against the
// persistence reader and media snapshot boundary. Reads are intentionally not
// wrapped in writ.Query.
type Queries struct {
	Reader Reader
	Media  Media
}

// AuthenticateBackend validates a tenant Authorization header list and resolves
// the owning application ID.
func (q Queries) AuthenticateBackend(ctx context.Context, authHeaders []string) (string, error) {
	key, err := meeting.ExtractBackendKey(authHeaders)
	if err != nil {
		return "", err
	}
	if q.Reader == nil {
		return "", meeting.ErrUnauthenticated
	}
	app, err := q.Reader.AppByKeyHash(ctx, meeting.HashSecret(key))
	if errors.Is(err, meeting.ErrNotFound) {
		return "", meeting.ErrUnauthenticated
	}
	return app, err
}

// LookupSessionByRequest looks up a session created by (appID, requestID).
func (q Queries) LookupSessionByRequest(ctx context.Context, appID, requestID string) (meeting.Session, error) {
	if !meeting.ValidText(requestID, 128) {
		return meeting.Session{}, meeting.ErrInvalidArgument
	}
	return q.Reader.SessionByRequest(ctx, appID, requestID)
}

// ListGuests returns the current guest roster for a session owned by appID.
func (q Queries) ListGuests(ctx context.Context, appID, sessionID string) ([]meeting.Guest, error) {
	sid, err := meeting.ParseUUID(sessionID)
	if err != nil {
		return nil, meeting.ErrNotFound
	}
	return q.Reader.SessionGuests(ctx, appID, sid)
}

// DailyUsage returns observed daily usage totals for appID on date (YYYY-MM-DD).
func (q Queries) DailyUsage(ctx context.Context, appID, date string) (meeting.DailyUsage, error) {
	start, end, err := meeting.ParseUsageDay(date)
	if err != nil {
		return meeting.DailyUsage{}, err
	}
	return q.Reader.DailyUsage(ctx, appID, date, start, end)
}

// ListOperatorApps returns the subset of allowedApps currently enrolled.
func (q Queries) ListOperatorApps(ctx context.Context, allowedApps []string) ([]string, error) {
	return q.Reader.ExistingApps(ctx, allowedApps)
}

// AppEnrolled reports whether appID is enrolled.
func (q Queries) AppEnrolled(ctx context.Context, appID string) (bool, error) {
	return q.Reader.AppExists(ctx, appID)
}

// AdminSettings returns the app's settings, what they may be set to, and the
// latest changes.
func (q Queries) AdminSettings(ctx context.Context, appID string) (meeting.AdminSettings, error) {
	settings, err := q.Reader.AppSettings(ctx, appID)
	if err != nil {
		return meeting.AdminSettings{}, err
	}
	changes, err := q.Reader.SettingsChanges(ctx, appID, 10)
	if err != nil {
		return meeting.AdminSettings{}, err
	}
	return meeting.AdminSettings{
		Settings: settings,
		Ranges: meeting.SettingsRanges{
			MaxParticipants: meeting.Range{Min: meeting.MinParticipants, Max: meeting.DefaultMaxCapacity},
			MaxInvitations:  meeting.Range{Min: meeting.MinInvitations, Max: meeting.MaxInvitationsPerSession},
		},
		Changes: changes,
	}, nil
}

// AdminOverview returns tenant quota, today's observed usage, and recent sessions.
func (q Queries) AdminOverview(ctx context.Context, appID string) (meeting.AdminOverview, error) {
	now := time.Now().UTC()
	dayLabel := now.Format(time.DateOnly)
	start, end, err := meeting.ParseUsageDay(dayLabel)
	if err != nil {
		return meeting.AdminOverview{}, err
	}
	return q.Reader.AdminOverview(ctx, appID, dayLabel, start, end)
}

// AdminSessions returns a filtered, cursor-paginated page of sessions for appID
// (optionally scoped to a linked Ward user).
func (q Queries) AdminSessions(ctx context.Context, filter meeting.AdminSessionFilter) (meeting.AdminSessionsPage, error) {
	normalized, err := filter.NormalizeAndValidate()
	if err != nil {
		return meeting.AdminSessionsPage{}, err
	}
	return q.Reader.AdminSessions(ctx, normalized, 20)
}

// AdminSessionPeople returns an offset-paginated list of application identities
// associated with a session and their optional Ward user links.
func (q Queries) AdminSessionPeople(ctx context.Context, appID, sessionID string, offset int) (meeting.AdminPeoplePage, error) {
	if offset < 0 || !meeting.ValidUUID(sessionID) {
		return meeting.AdminPeoplePage{}, meeting.ErrInvalidArgument
	}
	exists, err := q.Reader.SessionExists(ctx, appID, sessionID)
	if err != nil {
		return meeting.AdminPeoplePage{}, err
	}
	if !exists {
		return meeting.AdminPeoplePage{}, meeting.ErrNotFound
	}
	return q.Reader.SessionPeople(ctx, appID, sessionID, 20, offset)
}

// AdminPresence observes a room's media snapshot without renewing the session
// or changing membership.
func (q Queries) AdminPresence(ctx context.Context, appID, sessionID string) (meeting.AdminPresenceSnapshot, error) {
	if !meeting.ValidUUID(sessionID) {
		return meeting.AdminPresenceSnapshot{}, meeting.ErrInvalidArgument
	}
	ss, err := q.Reader.SessionByID(ctx, appID, sessionID)
	if err != nil {
		return meeting.AdminPresenceSnapshot{}, err
	}
	if ss.Closed {
		return meeting.AdminPresenceSnapshot{}, meeting.ErrSessionEnded
	}
	if q.Media == nil {
		return meeting.AdminPresenceSnapshot{}, meeting.ErrMediaUnavailable
	}
	at := time.Now().UTC()
	snap, err := q.Media.Snapshot(ctx, mediaRoom(ss))
	if err != nil {
		return meeting.AdminPresenceSnapshot{}, meeting.ErrMediaUnavailable
	}
	return meeting.BuildAdminPresence(toDomainSnapshot(snap), at)
}
