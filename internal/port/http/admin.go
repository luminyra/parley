package http

import (
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/luminyra/parley/internal/application/meetings"
	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/seal"
	ward "github.com/luminyra/ward/sdk/go"
)

// AdminHandler exposes the Ward-authenticated operator HTTP API restricted to
// explicitly delegated tenants. Enrollment additionally requires parley_enroll,
// and changing settings parley_settings.
func AdminHandler(commands *meetings.Commands, queries meetings.Queries, issuer, audience string, apps []string) (http.Handler, error) {
	if issuer == "" || audience == "" || len(apps) == 0 {
		return nil, errors.New("Parley admin requires a Ward issuer, audience and at least one tenant")
	}
	verifier, err := ward.NewVerifier(ward.VerifierConfig{Issuer: issuer, Apps: []string{audience}})
	if err != nil {
		return nil, err
	}

	operator := func(f endpoint) http.HandlerFunc {
		return serve(func(r *http.Request) (any, error) {
			ctx, err := verifier.AuthenticateRequest(r)
			if errors.Is(err, seal.ErrKeysUnavailable) {
				return nil, meeting.ErrIdentityUnavailable
			}
			if err != nil {
				return nil, meeting.ErrUnauthenticated
			}
			id, ok := ward.UserFromContext(ctx)
			if !ok || id.AppID != audience || !id.HasRole("parley_admin") {
				return nil, meeting.ErrForbidden
			}
			return f(r.WithContext(ctx))
		})
	}

	delegated := func(f tenantEndpoint) http.HandlerFunc {
		return operator(func(r *http.Request) (any, error) {
			app := r.URL.Query().Get("app_id")
			if len(r.URL.Query()["app_id"]) != 1 || !slices.Contains(apps, app) {
				return nil, meeting.ErrForbidden
			}
			return f(r, app)
		})
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/admin/operator", operator(func(r *http.Request) (any, error) {
		ids, err := queries.ListOperatorApps(r.Context(), apps)
		if err != nil {
			return nil, err
		}
		if canEnroll(r) {
			return map[string]any{"apps": ids, "can_enroll": true}, nil
		}
		if len(ids) == 0 {
			return nil, meeting.ErrForbidden
		}
		return map[string]any{"apps": ids}, nil
	}))

	mux.HandleFunc("GET /v1/admin/enrollments", delegated(func(r *http.Request, app string) (any, error) {
		enabled, err := queries.AppEnrolled(r.Context(), app)
		if err != nil {
			return nil, err
		}
		return map[string]bool{"enabled": enabled, "can_enroll": canEnroll(r)}, nil
	}))

	mux.HandleFunc("POST /v1/admin/enrollments", operator(func(r *http.Request) (any, error) {
		if !canEnroll(r) {
			return nil, meeting.ErrForbidden
		}
		var req struct {
			AppID string `json:"app_id"`
		}
		if r.URL.RawQuery != "" || decodeBody(r, &req) != nil || !meeting.ValidText(req.AppID, 128) {
			return nil, meeting.ErrInvalidArgument
		}
		if !slices.Contains(apps, req.AppID) {
			return nil, meeting.ErrForbidden
		}
		key, err := commands.AddApp(r.Context(), req.AppID)
		if errors.Is(err, meeting.ErrConflict) {
			return map[string]bool{"enabled": true}, nil
		}
		if err != nil {
			return nil, err
		}
		return map[string]any{"enabled": true, "backend_key": key}, nil
	}))

	mux.HandleFunc("GET /v1/admin/overview", delegated(func(r *http.Request, app string) (any, error) {
		return queries.AdminOverview(r.Context(), app)
	}))

	mux.HandleFunc("GET /v1/admin/settings", delegated(func(r *http.Request, app string) (any, error) {
		page, err := queries.AdminSettings(r.Context(), app)
		if err != nil {
			return nil, err
		}
		return struct {
			meeting.AdminSettings
			CanChange bool `json:"canChange"`
		}{page, canChangeSettings(r)}, nil
	}))

	mux.HandleFunc("POST /v1/admin/settings", delegated(func(r *http.Request, app string) (any, error) {
		if !canChangeSettings(r) {
			return nil, meeting.ErrForbidden
		}
		var in meeting.AppSettings
		if err := decodeBody(r, &in); err != nil {
			return nil, err
		}
		operator, _ := ward.UserFromContext(r.Context())
		return commands.UpdateSettings(r.Context(), meetings.UpdateSettingsCmd{AppID: app, Actor: operator.UserID, Settings: in})
	}))

	adminSessions := func(r *http.Request, app string) (any, error) {
		q := r.URL.Query()
		return queries.AdminSessions(r.Context(), meeting.AdminSessionFilter{
			AppID:      app,
			Kind:       meeting.RoomKind(q.Get("kind")),
			Status:     meeting.SessionStatus(q.Get("status")),
			Search:     q.Get("q"),
			Before:     q.Get("before"),
			WardUserID: r.PathValue("user"),
		})
	}
	mux.HandleFunc("GET /v1/admin/sessions", delegated(adminSessions))
	mux.HandleFunc("GET /v1/admin/users/{user}/sessions", delegated(adminSessions))

	mux.HandleFunc("GET /v1/admin/sessions/{sid}/people", delegated(func(r *http.Request, app string) (any, error) {
		offset := 0
		if raw := r.URL.Query().Get("offset"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				return nil, meeting.ErrInvalidArgument
			}
			offset = n
		}
		page, err := queries.AdminSessionPeople(r.Context(), app, r.PathValue("sid"), offset)
		if err != nil {
			return nil, err
		}
		return map[string]any{"people": page.People, "more": page.More, "canLink": canLink(r)}, nil
	}))

	changeUserLink := func(r *http.Request, app string) (any, error) {
		if !canLink(r) {
			return nil, meeting.ErrForbidden
		}
		var in struct {
			Identity string `json:"identity"`
			UserID   string `json:"userId"`
		}
		if err := decodeBody(r, &in); err != nil {
			return nil, err
		}
		if r.Method == http.MethodDelete {
			return commands.UnlinkUser(r.Context(), meetings.UnlinkUserCmd{
				AppID:      app,
				SessionID:  r.PathValue("sid"),
				Identity:   in.Identity,
				WardUserID: in.UserID,
			})
		}
		return commands.LinkUser(r.Context(), meetings.LinkUserCmd{
			AppID:      app,
			SessionID:  r.PathValue("sid"),
			Identity:   in.Identity,
			WardUserID: in.UserID,
			AuthHeader: r.Header.Get("Authorization"),
		})
	}
	mux.HandleFunc("POST /v1/admin/sessions/{sid}/user-links", delegated(changeUserLink))
	mux.HandleFunc("DELETE /v1/admin/sessions/{sid}/user-links", delegated(changeUserLink))

	mux.HandleFunc("GET /v1/admin/sessions/{sid}/presence", delegated(func(r *http.Request, app string) (any, error) {
		return queries.AdminPresence(r.Context(), app, r.PathValue("sid"))
	}))

	return mux, nil
}

func canEnroll(r *http.Request) bool {
	id, ok := ward.FromContext(r.Context())
	return ok && id.HasRole("parley_enroll")
}

func canChangeSettings(r *http.Request) bool {
	id, ok := ward.FromContext(r.Context())
	return ok && id.HasRole("parley_settings")
}

func canLink(r *http.Request) bool {
	id, ok := ward.FromContext(r.Context())
	return ok && id.HasRole("parley_link_users")
}
