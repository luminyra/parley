package meeting

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/luminyra/parley/internal/media"
)

type fault struct {
	status int
	code   string
}

func (f *fault) Error() string { return f.code }

var (
	invalid      = &fault{400, "PARLEY_INVALID_ARGUMENT"}
	missing      = &fault{404, "PARLEY_NOT_FOUND"}
	closed       = &fault{410, "PARLEY_SESSION_ENDED"}
	full         = &fault{409, "PARLEY_FULL"}
	conflict     = &fault{409, "PARLEY_CONFLICT"}
	quota        = &fault{429, "PARLEY_QUOTA_EXCEEDED"}
	forbidden    = &fault{403, "PARLEY_FORBIDDEN"}
	unauthorized = &fault{401, "PARLEY_UNAUTHENTICATED"}
	unavailable  = &fault{503, "PARLEY_MEDIA_UNAVAILABLE"}
)

func text(v string, n int) bool {
	return strings.TrimSpace(v) != "" && len(v) <= n && strings.IndexFunc(v, unicode.IsControl) < 0
}
func body(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if e := d.Decode(v); e != nil {
		return invalid
	}
	if d.Decode(new(any)) != io.EOF {
		return invalid
	}
	return nil
}
func bearer(r *http.Request, prefix string) (string, error) {
	k, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(k, prefix) || len(k) != len(prefix)+43 {
		return "", unauthorized
	}
	return k, nil
}

type endpoint func(*http.Request) (any, error)

func serve(f endpoint) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		r = r.WithContext(ctx)
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		result, e := f(r)
		if e != nil {
			var faultValue *fault
			switch {
			case errors.As(e, &faultValue):
			case errors.Is(e, pgx.ErrNoRows):
				faultValue = missing
			default:
				slog.Error("request failed", "route", r.Pattern, "type", "internal error")
				faultValue = &fault{500, "PARLEY_INTERNAL"}
			}
			w.WriteHeader(faultValue.status)
			result = map[string]string{"code": faultValue.code}
		}
		_ = json.NewEncoder(w).Encode(result)
	}
}

type tenantEndpoint func(*http.Request, string) (any, error)

func (s Service) tenant(f tenantEndpoint) endpoint {
	return func(r *http.Request) (any, error) {
		k, e := bearer(r, "parley_sk_")
		if e != nil {
			return nil, e
		}
		var app string
		e = s.DB.QueryRow(r.Context(), `SELECT id FROM parley_apps WHERE key_hash=$1`, hash(k)).Scan(&app)
		if errors.Is(e, pgx.ErrNoRows) {
			return nil, unauthorized
		}
		if e != nil {
			return nil, e
		}
		return f(r, app)
	}
}

type action func(*http.Request, pgx.Tx, Session) (any, error)

func (s Service) action(fn action) endpoint {
	return s.tenant(func(r *http.Request, app string) (out any, err error) {
		id, e := uuid.Parse(r.PathValue("sid"))
		if e != nil {
			return nil, missing
		}
		err = s.withSession(r.Context(), app, id.String(), func(tx pgx.Tx, ss Session) error { out, e = fn(r, tx, ss); return e })
		return
	})
}
func (s Service) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /v1/backend/usage", serve(s.tenant(s.usage)))
	mux.HandleFunc("POST /v1/backend/meetings", serve(s.tenant(func(r *http.Request, app string) (any, error) {
		var in Create
		if e := body(r, &in); e != nil {
			return nil, e
		}
		return s.create(r.Context(), app, in)
	})))
	const base = "/v1/backend/sessions/{sid}"
	mux.HandleFunc("POST "+base+"/host-ticket", serve(s.action(func(r *http.Request, tx pgx.Tx, ss Session) (any, error) {
		if ss.Closed {
			return nil, closed
		}
		return s.issue(r.Context(), tx, ss, "u-"+ss.Owner, ss.Owner, "host", false)
	})))
	mux.HandleFunc("POST "+base+"/invitations", serve(s.action(invite)))
	mux.HandleFunc("GET "+base+"/guests", serve(s.action(guests)))
	mux.HandleFunc("POST "+base+"/guests/{gid}/{decision}", serve(s.action(decide)))
	mux.HandleFunc("POST "+base+"/microphone-policy", serve(s.action(microphonePolicy)))
	mux.HandleFunc("POST "+base+"/end", serve(s.action(func(r *http.Request, tx pgx.Tx, ss Session) (any, error) {
		_, e := tx.Exec(r.Context(), `UPDATE parley_sessions SET ended_at=coalesce(ended_at,now()) WHERE id=$1`, ss.ID)
		return map[string]bool{"ended": true}, e
	})))
	mux.HandleFunc("POST /v1/guest/redeem", serve(s.redeem))
	mux.HandleFunc("POST /v1/guest/ticket", serve(s.guestTicket))
	mux.HandleFunc("POST /v1/guest/leave", serve(s.leave))
	return mux
}
func invite(r *http.Request, tx pgx.Tx, s Session) (any, error) {
	if s.Closed {
		return nil, closed
	}
	var n int
	ctx := r.Context()
	if e := tx.QueryRow(ctx, `SELECT count(*) FROM parley_guests WHERE session_id=$1`, s.ID).Scan(&n); e != nil {
		return nil, e
	}
	if n >= 500 {
		return nil, quota
	}
	k := secret("parley_inv_")
	var id string
	var exp time.Time
	e := tx.QueryRow(ctx, `INSERT INTO parley_guests(id,session_id,invitation,state) VALUES(gen_random_uuid(),$1,$2,'invited') RETURNING id::text,invite_until`, s.ID, hash(k)).Scan(&id, &exp)
	return map[string]any{"guestId": id, "invitation": k, "expiresAt": exp}, e
}
func guests(r *http.Request, tx pgx.Tx, s Session) (any, error) {
	rows, e := tx.Query(r.Context(), `SELECT id::text,name,state,muted,apply_after IS NOT NULL FROM parley_guests WHERE session_id=$1 ORDER BY id`, s.ID)
	if e != nil {
		return nil, e
	}
	list, e := pgx.CollectRows(rows, pgx.RowToStructByPos[Guest])
	return map[string]any{"guests": list}, e
}
func decide(r *http.Request, tx pgx.Tx, s Session) (any, error) {
	if s.Closed {
		return nil, closed
	}
	ctx := r.Context()
	id, e := uuid.Parse(r.PathValue("gid"))
	if e != nil {
		return nil, missing
	}
	state := "admitted"
	switch r.PathValue("decision") {
	case "remove", "mute", "unmute":
		return moderate(ctx, tx, s.ID, id.String(), r.PathValue("decision"))
	case "admit":
	case "deny":
		state = "denied"
	default:
		return nil, missing
	}
	var old string
	if e := tx.QueryRow(ctx, `SELECT state FROM parley_guests WHERE id=$1 AND session_id=$2`, id.String(), s.ID).Scan(&old); e != nil {
		return nil, e
	}
	if old != state {
		if old != "waiting" {
			return nil, conflict
		}
		if state == "admitted" {
			var n int
			if e := tx.QueryRow(ctx, `SELECT count(*) FROM parley_guests WHERE session_id=$1 AND state IN ('admitted','removing','releasing')`, s.ID).Scan(&n); e != nil {
				return nil, e
			}
			if n+1 >= s.Capacity {
				return nil, full
			}
		}
		if _, e := tx.Exec(ctx, `UPDATE parley_guests SET state=$2,absent_since=now() WHERE id=$1`, id.String(), state); e != nil {
			return nil, e
		}
	}
	return map[string]string{"state": state}, nil
}
func (s Service) redeem(r *http.Request) (any, error) {
	k, e := bearer(r, "parley_inv_")
	if e != nil {
		return nil, e
	}
	var in struct {
		Name string `json:"displayName"`
	}
	if e = body(r, &in); e != nil {
		return nil, e
	}
	if !text(in.Name, 96) {
		return nil, invalid
	}
	cred := secret("parley_guest_")
	var id, sid string
	e = s.DB.QueryRow(r.Context(), `UPDATE parley_guests g SET invitation=NULL,credential=$2,name=$3,state='waiting' FROM parley_sessions s WHERE g.session_id=s.id AND s.ended_at IS NULL AND s.expires_at>now() AND g.invitation=$1 AND g.invite_until>now() AND g.state='invited' RETURNING g.id::text,s.id::text`, hash(k), hash(cred), in.Name).Scan(&id, &sid)
	return map[string]string{"guestId": id, "sessionId": sid, "credential": cred, "state": "waiting"}, e
}
func (s Service) guestTicket(r *http.Request) (out any, err error) {
	k, e := bearer(r, "parley_guest_")
	if e != nil {
		return nil, e
	}
	ctx := r.Context()
	var sid, app string
	if e = s.DB.QueryRow(ctx, `SELECT s.id::text,s.app_id FROM parley_guests g JOIN parley_sessions s ON s.id=g.session_id WHERE g.credential=$1`, hash(k)).Scan(&sid, &app); e != nil {
		return nil, e
	}
	err = s.withSession(ctx, app, sid, func(tx pgx.Tx, ss Session) error {
		if ss.Closed {
			return closed
		}
		var g Guest
		if e := tx.QueryRow(ctx, `SELECT id::text,name,state,muted,(apply_after IS NOT NULL OR coalesce(ticket_after>clock_timestamp(),false)) FROM parley_guests WHERE credential=$1 AND session_id=$2`, hash(k), sid).Scan(&g.ID, &g.Name, &g.State, &g.Muted, &g.Pending); e != nil {
			return e
		}
		switch g.State {
		case "releasing", "waiting":
			out = map[string]string{"state": "waiting"}
			return nil
		case "admitted":
			if g.Pending {
				out = map[string]string{"state": "syncing"}
				return nil
			}
			out, e = s.issue(ctx, tx, ss, "g-"+g.ID, g.Name, "guest", g.Muted || ss.AllMuted)
			return e
		default:
			return forbidden
		}
	})
	return
}

// PresenceHandler keeps the standard request limits and error envelope. Only
// verified, provider-independent presence events reach the meeting store.
func (s Service) PresenceHandler(decode func(*http.Request) (*media.Presence, error)) http.Handler {
	return serve(func(r *http.Request) (any, error) {
		p, e := decode(r)
		switch {
		case errors.Is(e, media.ErrUnverifiedEvent):
			return nil, unauthorized
		case errors.Is(e, media.ErrInvalidEvent):
			return nil, invalid
		case e != nil || p == nil:
			return nil, e
		}
		return nil, s.Observe(r.Context(), *p)
	})
}
