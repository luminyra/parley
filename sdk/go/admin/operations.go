package admin

import (
	"context"
	"errors"
	"net/url"
	"strconv"
)

type Operator struct {
	Apps      []string `json:"apps"`
	CanEnroll bool     `json:"can_enroll"`
}
type Enrollment struct {
	Enabled   bool `json:"enabled"`
	CanEnroll bool `json:"can_enroll"`
}
type EnrollmentResult struct {
	Enabled bool `json:"enabled"`
	// BackendKey is returned only on first enrollment. Store it as a secret.
	BackendKey string `json:"backend_key"`
}
type SessionFilter struct {
	Kind, Status, Search, Before string
}
type PeoplePage struct {
	People  []RoomPerson `json:"people"`
	More    bool         `json:"more"`
	CanLink bool         `json:"canLink"`
}
type UserLink struct {
	Identity string `json:"identity"`
	UserID   string `json:"userId"`
}
type LinkResult struct {
	Linked bool `json:"linked"`
}

func (c *Client) Operator(ctx context.Context, token string) (Operator, error) {
	return call[Operator](ctx, c, token, "GET", "admin/operator", nil, nil)
}

func tenant(app string) url.Values { return url.Values{"app_id": {app}} }

func (c *Client) Enrollment(ctx context.Context, token, app string) (Enrollment, error) {
	return call[Enrollment](ctx, c, token, "GET", "admin/enrollments", tenant(app), nil)
}

// Enroll requires parley_enroll in addition to parley_admin.
func (c *Client) Enroll(ctx context.Context, token, app string) (EnrollmentResult, error) {
	return call[EnrollmentResult](ctx, c, token, "POST", "admin/enrollments", nil, map[string]string{"app_id": app})
}

func (c *Client) Overview(ctx context.Context, token, app string) (AdminOverview, error) {
	return call[AdminOverview](ctx, c, token, "GET", "admin/overview", tenant(app), nil)
}

func (c *Client) Settings(ctx context.Context, token, app string) (SettingsPage, error) {
	return call[SettingsPage](ctx, c, token, "GET", "admin/settings", tenant(app), nil)
}

// UpdateSettings requires parley_settings in addition to parley_admin. It fails
// with PARLEY_CONFLICT when the settings changed since s.Revision was read.
func (c *Client) UpdateSettings(ctx context.Context, token, app string, s AppSettings) (AppSettings, error) {
	return call[AppSettings](ctx, c, token, "POST", "admin/settings", tenant(app), s)
}

func (f SessionFilter) query(app string) url.Values {
	q := tenant(app)
	q.Set("kind", f.Kind)
	q.Set("status", f.Status)
	q.Set("q", f.Search)
	q.Set("before", f.Before)
	return q
}

func (c *Client) Sessions(ctx context.Context, token, app string, f SessionFilter) (AdminSessionsPage, error) {
	return call[AdminSessionsPage](ctx, c, token, "GET", "admin/sessions", f.query(app), nil)
}

func (c *Client) UserSessions(ctx context.Context, token, app, userID string, f SessionFilter) (AdminSessionsPage, error) {
	return call[AdminSessionsPage](ctx, c, token, "GET", "admin/users/"+segment(userID)+"/sessions", f.query(app), nil)
}

func (c *Client) People(ctx context.Context, token, app, session string, offset int) (PeoplePage, error) {
	if offset < 0 {
		return PeoplePage{}, errors.New("parley admin: negative offset")
	}
	q := tenant(app)
	q.Set("offset", strconv.Itoa(offset))
	return call[PeoplePage](ctx, c, token, "GET", "admin/sessions/"+segment(session)+"/people", q, nil)
}

func (c *Client) Presence(ctx context.Context, token, app, session string) (AdminPresenceSnapshot, error) {
	return call[AdminPresenceSnapshot](ctx, c, token, "GET", "admin/sessions/"+segment(session)+"/presence", tenant(app), nil)
}

// LinkUser requires parley_link_users. The server verifies the linked Ward user.
func (c *Client) LinkUser(ctx context.Context, token, app, session string, link UserLink) (LinkResult, error) {
	return call[LinkResult](ctx, c, token, "POST", "admin/sessions/"+segment(session)+"/user-links", tenant(app), link)
}

// UnlinkUser removes the specified identity and Ward user pair.
func (c *Client) UnlinkUser(ctx context.Context, token, app, session string, link UserLink) (LinkResult, error) {
	return call[LinkResult](ctx, c, token, "DELETE", "admin/sessions/"+segment(session)+"/user-links", tenant(app), link)
}
