package http

import (
	"net/http"
	"strconv"

	"github.com/luminyra/parley/internal/application/meetings"
	"github.com/luminyra/parley/internal/domain/meeting"
)

type tenantEndpoint func(*http.Request, string) (any, error)

// Handler returns the HTTP handler serving the tenant backend and guest APIs.
func Handler(commands *meetings.Commands, queries meetings.Queries) http.Handler {
	h := &handler{commands: commands, queries: queries}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /v1/backend/usage", serve(h.tenant(func(r *http.Request, app string) (any, error) {
		return h.queries.DailyUsage(r.Context(), app, r.URL.Query().Get("day"))
	})))
	mux.HandleFunc("POST /v1/backend/meetings", serve(h.tenant(h.createMeeting)))
	mux.HandleFunc("GET /v1/backend/meetings/by-request", serve(h.tenant(func(r *http.Request, app string) (any, error) {
		return h.queries.LookupSessionByRequest(r.Context(), app, r.URL.Query().Get("requestId"))
	})))

	const base = "/v1/backend/sessions/{sid}"
	mux.HandleFunc("POST "+base+"/host-ticket", serve(h.tenant(func(r *http.Request, app string) (any, error) {
		return h.commands.IssueHostTicket(r.Context(), app, r.PathValue("sid"))
	})))
	mux.HandleFunc("POST "+base+"/invitations", serve(h.tenant(func(r *http.Request, app string) (any, error) {
		return h.commands.CreateInvitation(r.Context(), app, r.PathValue("sid"))
	})))
	mux.HandleFunc("GET "+base+"/guests", serve(h.tenant(func(r *http.Request, app string) (any, error) {
		list, err := h.queries.ListGuests(r.Context(), app, r.PathValue("sid"))
		if err != nil {
			return nil, err
		}
		return map[string]any{"guests": list}, nil
	})))
	mux.HandleFunc("POST "+base+"/guests/{gid}/{decision}", serve(h.tenant(func(r *http.Request, app string) (any, error) {
		return h.commands.ControlGuest(r.Context(), meetings.ControlGuestCmd{
			AppID:     app,
			SessionID: r.PathValue("sid"),
			GuestID:   r.PathValue("gid"),
			Action:    meeting.GuestAction(r.PathValue("decision")),
		})
	})))
	mux.HandleFunc("POST "+base+"/microphone-policy", serve(h.tenant(h.microphonePolicy)))
	mux.HandleFunc("POST "+base+"/member-ticket", serve(h.tenant(h.memberTicket)))
	mux.HandleFunc("GET "+base+"/members/authorize", serve(h.tenant(h.authorizeMember)))
	mux.HandleFunc("GET "+base+"/presence", serve(h.tenant(func(r *http.Request, app string) (any, error) {
		return h.commands.ObserveMemberPresence(r.Context(), app, r.PathValue("sid"))
	})))
	mux.HandleFunc("POST "+base+"/members/mute", serve(h.tenant(h.muteMember)))
	mux.HandleFunc("POST "+base+"/members/leave", serve(h.tenant(h.disconnectMember(meeting.MemberLeft))))
	mux.HandleFunc("POST "+base+"/members/remove", serve(h.tenant(h.disconnectMember(meeting.MemberRemoved))))
	mux.HandleFunc("POST "+base+"/speech", serve(h.tenant(h.speech)))
	mux.HandleFunc("POST "+base+"/end", serve(h.tenant(func(r *http.Request, app string) (any, error) {
		return h.commands.EndSession(r.Context(), app, r.PathValue("sid"))
	})))

	mux.HandleFunc("POST /v1/guest/redeem", serve(h.redeem))
	mux.HandleFunc("POST /v1/guest/ticket", serve(h.guestTicket))
	mux.HandleFunc("POST /v1/guest/leave", serve(h.guestLeave))

	return mux
}

type handler struct {
	commands *meetings.Commands
	queries  meetings.Queries
}

func (h *handler) tenant(f tenantEndpoint) endpoint {
	return func(r *http.Request) (any, error) {
		app, err := h.queries.AuthenticateBackend(r.Context(), r.Header.Values("Authorization"))
		if err != nil {
			return nil, err
		}
		return f(r, app)
	}
}

func (h *handler) createMeeting(r *http.Request, app string) (any, error) {
	var in struct {
		RequestID string `json:"requestId"`
		Owner     string `json:"ownerId"`
		Title     string `json:"title"`
		Capacity  int    `json:"capacity"`
		MediaKind string `json:"mediaKind,omitempty"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, err
	}
	return h.commands.CreateMeeting(r.Context(), meetings.CreateMeetingCmd{
		AppID:     app,
		RequestID: in.RequestID,
		OwnerID:   in.Owner,
		Title:     in.Title,
		Capacity:  in.Capacity,
		MediaKind: meeting.MediaKind(in.MediaKind),
	})
}

func (h *handler) microphonePolicy(r *http.Request, app string) (any, error) {
	var in struct {
		Muted *bool `json:"muted"`
	}
	if err := decodeBody(r, &in); err != nil || in.Muted == nil {
		return nil, meeting.ErrInvalidArgument
	}
	return h.commands.SetMicrophonePolicy(r.Context(), app, r.PathValue("sid"), *in.Muted)
}

func (h *handler) memberTicket(r *http.Request, app string) (any, error) {
	var in struct {
		ID   string `json:"userId"`
		Name string `json:"displayName"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, err
	}
	return h.commands.IssueMemberTicket(r.Context(), meetings.IssueMemberTicketCmd{
		AppID:       app,
		SessionID:   r.PathValue("sid"),
		UserID:      in.ID,
		DisplayName: in.Name,
	})
}

func (h *handler) authorizeMember(r *http.Request, app string) (any, error) {
	generation, err := strconv.ParseInt(r.URL.Query().Get("generation"), 10, 64)
	if err != nil {
		generation = 0
	}
	return h.commands.AuthorizeMember(r.Context(), meetings.AuthorizeMemberCmd{
		AppID:      app,
		SessionID:  r.PathValue("sid"),
		UserID:     r.URL.Query().Get("userId"),
		Generation: generation,
	})
}

func decodeMemberID(r *http.Request) (string, error) {
	var in struct {
		ID string `json:"userId"`
	}
	if err := decodeBody(r, &in); err != nil || !meeting.ValidText(in.ID, 128) {
		return "", meeting.ErrInvalidArgument
	}
	return in.ID, nil
}

func (h *handler) muteMember(r *http.Request, app string) (any, error) {
	uid, err := decodeMemberID(r)
	if err != nil {
		return nil, err
	}
	return h.commands.MuteMember(r.Context(), app, r.PathValue("sid"), uid)
}

func (h *handler) speech(r *http.Request, app string) (any, error) {
	var in struct {
		On *bool `json:"on"`
	}
	if err := decodeBody(r, &in); err != nil || in.On == nil {
		return nil, meeting.ErrInvalidArgument
	}
	return h.commands.SetSpeech(r.Context(), app, r.PathValue("sid"), *in.On)
}

func (h *handler) disconnectMember(state meeting.MemberState) tenantEndpoint {
	return func(r *http.Request, app string) (any, error) {
		if !meeting.ValidUUID(r.PathValue("sid")) {
			return nil, meeting.ErrNotFound
		}
		uid, err := decodeMemberID(r)
		if err != nil {
			return nil, err
		}
		return h.commands.DisconnectMember(r.Context(), meetings.DisconnectMemberCmd{
			AppID:     app,
			SessionID: r.PathValue("sid"),
			UserID:    uid,
			State:     state,
		})
	}
}

func (h *handler) redeem(r *http.Request) (any, error) {
	secret, err := meeting.ExtractBearer(r.Header.Get("Authorization"), meeting.InvitationPrefix)
	if err != nil {
		return nil, err
	}
	var in struct {
		Name string `json:"displayName"`
	}
	if err := decodeBody(r, &in); err != nil {
		return nil, err
	}
	return h.commands.RedeemInvitation(r.Context(), secret, in.Name)
}

func (h *handler) guestTicket(r *http.Request) (any, error) {
	cred, err := meeting.ExtractBearer(r.Header.Get("Authorization"), meeting.GuestCredentialPrefix)
	if err != nil {
		return nil, err
	}
	res, err := h.commands.IssueGuestTicket(r.Context(), cred)
	if err != nil {
		return nil, err
	}
	if res.Ticket != nil {
		return res.Ticket, nil
	}
	return map[string]string{"state": res.State}, nil
}

func (h *handler) guestLeave(r *http.Request) (any, error) {
	cred, err := meeting.ExtractBearer(r.Header.Get("Authorization"), meeting.GuestCredentialPrefix)
	if err != nil {
		return nil, err
	}
	return h.commands.GuestLeave(r.Context(), cred)
}
