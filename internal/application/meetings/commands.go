package meetings

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/writ"
)

// Commands holds all write use cases of the meeting control plane as typed
// writ.Command handlers wrapped with the shared middleware chain.
type Commands struct {
	Store       Store
	Media       MediaClient
	Directory   Directory
	MaxCapacity int
	Logger      *slog.Logger
	Layers      []writ.Layer

	once sync.Once
	cmd  commandSet
}

type commandSet struct {
	addApp                writ.Command[AddAppCmd, AddAppResult]
	createMeeting         writ.Command[CreateMeetingCmd, meeting.Session]
	endSession            writ.Command[EndSessionCmd, EndSessionResult]
	issueHostTicket       writ.Command[IssueHostTicketCmd, media.Ticket]
	createInvitation      writ.Command[CreateInvitationCmd, meeting.Invitation]
	redeemInvitation      writ.Command[RedeemInvitationCmd, meeting.GuestRedemption]
	controlGuest          writ.Command[ControlGuestCmd, meeting.GuestControl]
	issueGuestTicket      writ.Command[IssueGuestTicketCmd, GuestTicketResult]
	guestLeave            writ.Command[GuestLeaveCmd, meeting.GuestControl]
	setMicrophonePolicy   writ.Command[SetMicrophonePolicyCmd, MicrophonePolicyResult]
	issueMemberTicket     writ.Command[IssueMemberTicketCmd, media.Ticket]
	authorizeMember       writ.Command[AuthorizeMemberCmd, AuthorizeMemberResult]
	observeMemberPresence writ.Command[ObserveMemberPresenceCmd, meeting.MemberPresenceSnapshot]
	muteMember            writ.Command[MuteMemberCmd, AppliedResult]
	disconnectMember      writ.Command[DisconnectMemberCmd, AppliedResult]
	linkUser              writ.Command[LinkUserCmd, UserLinkResult]
	unlinkUser            writ.Command[UnlinkUserCmd, UserLinkResult]
	reconcileSession      writ.Command[ReconcileSessionCmd, struct{}]
	applyGuestControl     writ.Command[ApplyGuestControlCmd, struct{}]
	applyMemberDisconnect writ.Command[ApplyMemberDisconnectCmd, struct{}]
	cleanupSessions       writ.Command[CleanupSessionsCmd, struct{}]
}

func (c *Commands) init() *commandSet {
	c.once.Do(func() {
		base := make([]writ.Layer, 0, len(c.Layers)+2)
		base = append(base, c.Layers...)
		base = append(base,
			writ.Log(c.Logger, writ.RefusedWhen(meeting.IsRefusal)),
			writ.Validate(),
		)
		layers := func(extra ...writ.Layer) []writ.Layer {
			return append(slices.Clone(base), extra...)
		}
		c.cmd = commandSet{
			addApp:                writ.NewCommand("meetings.AddApp", addAppHandler{c}, layers()...),
			createMeeting:         writ.NewCommand("meetings.CreateMeeting", createMeetingHandler{c}, layers()...),
			endSession:            writ.NewCommand("meetings.EndSession", endSessionHandler{c}, layers()...),
			issueHostTicket:       writ.NewCommand("meetings.IssueHostTicket", issueHostTicketHandler{c}, layers()...),
			createInvitation:      writ.NewCommand("meetings.CreateInvitation", createInvitationHandler{c}, layers()...),
			redeemInvitation:      writ.NewCommand("meetings.RedeemInvitation", redeemInvitationHandler{c}, layers()...),
			controlGuest:          writ.NewCommand("meetings.ControlGuest", controlGuestHandler{c}, layers()...),
			issueGuestTicket:      writ.NewCommand("meetings.IssueGuestTicket", issueGuestTicketHandler{c}, layers()...),
			guestLeave:            writ.NewCommand("meetings.GuestLeave", guestLeaveHandler{c}, layers()...),
			setMicrophonePolicy:   writ.NewCommand("meetings.SetMicrophonePolicy", setMicrophonePolicyHandler{c}, layers()...),
			issueMemberTicket:     writ.NewCommand("meetings.IssueMemberTicket", issueMemberTicketHandler{c}, layers()...),
			authorizeMember:       writ.NewCommand("meetings.AuthorizeMember", authorizeMemberHandler{c}, layers()...),
			observeMemberPresence: writ.NewCommand("meetings.ObserveMemberPresence", observeMemberPresenceHandler{c}, layers()...),
			muteMember:            writ.NewCommand("meetings.MuteMember", muteMemberHandler{c}, layers()...),
			disconnectMember:      writ.NewCommand("meetings.DisconnectMember", disconnectMemberHandler{c}, layers()...),
			linkUser:              writ.NewCommand("meetings.LinkUser", linkUserHandler{c}, layers()...),
			unlinkUser:            writ.NewCommand("meetings.UnlinkUser", unlinkUserHandler{c}, layers()...),
			reconcileSession:      writ.NewCommand("meetings.ReconcileSession", reconcileSessionHandler{c}, layers()...),
			applyGuestControl:     writ.NewCommand("meetings.ApplyGuestControl", applyGuestControlHandler{c}, layers()...),
			applyMemberDisconnect: writ.NewCommand("meetings.ApplyMemberDisconnect", applyMemberDisconnectHandler{c}, layers()...),
			cleanupSessions:       writ.NewCommand("meetings.CleanupSessions", cleanupSessionsHandler{c}, layers()...),
		}
	})
	return &c.cmd
}

// withSession runs fn in a transaction while holding the row lock on the session.
func (c *Commands) withSession(ctx context.Context, appID, sessionID string, fn func(ctx context.Context, ss meeting.Session) error) error {
	return c.Store.Tx(ctx, func(ctx context.Context) error {
		ss, err := c.Store.LockSession(ctx, appID, sessionID)
		if err != nil {
			return err
		}
		return fn(ctx, ss)
	})
}

// signTicket issues a ticket from the media node and marks the session as started.
func (c *Commands) signTicket(ctx context.Context, ss meeting.Session, intent meeting.JoinIntent) (media.Ticket, error) {
	if c.Media == nil {
		return media.Ticket{}, meeting.ErrMediaUnavailable
	}
	out, err := c.Media.Issue(ctx, toMediaJoin(intent))
	if errors.Is(err, media.ErrUnavailable) {
		return media.Ticket{}, meeting.ErrMediaUnavailable
	}
	if err != nil {
		return media.Ticket{}, err
	}
	if err := c.Store.MarkSessionMediaStarted(ctx, ss.ID); err != nil {
		return media.Ticket{}, err
	}
	return out, nil
}

func (c *Commands) memberMedia() (MemberMediaClient, bool) {
	m, ok := c.Media.(MemberMediaClient)
	return m, ok
}

func toMediaJoin(intent meeting.JoinIntent) media.Join {
	return media.Join{
		SessionID:   intent.SessionID,
		Capacity:    intent.Capacity,
		Identity:    intent.Identity,
		Name:        intent.Name,
		Role:        string(intent.Role),
		Microphone:  intent.Microphone,
		ScreenShare: intent.ScreenShare,
		Policy:      string(intent.Policy),
		Generation:  intent.Generation,
	}
}

func toDomainSnapshot(snap media.Snapshot) meeting.MediaSnapshot {
	conns := make([]meeting.MediaConnection, len(snap.Connections))
	for i, p := range snap.Connections {
		var pub *meeting.PublishedSources
		if p.Published != nil {
			pub = &meeting.PublishedSources{
				Microphone: p.Published.Microphone,
				Camera:     p.Published.Camera,
				Screen:     p.Published.Screen,
			}
		}
		var subs []meeting.Subscription
		if len(p.Subscriptions) > 0 {
			subs = make([]meeting.Subscription, len(p.Subscriptions))
			for j, sub := range p.Subscriptions {
				var first *meeting.FirstMedia
				if sub.First != nil {
					first = &meeting.FirstMedia{
						ElapsedMS: sub.First.ElapsedMS,
						Path:      sub.First.Path,
					}
				}
				subs[j] = meeting.Subscription{
					Layer:     sub.Layer,
					Publisher: sub.Publisher,
					Source:    sub.Source,
					Connected: sub.Connected,
					First:     first,
				}
			}
		}
		conns[i] = meeting.MediaConnection{
			Subscriptions: subs,
			Published:     pub,
			ID:            p.ID,
			Identity:      p.Identity,
			JoinedAt:      p.JoinedAt,
			Access:        toDomainAccess(p.Access),
			Policy:        meeting.MediaKind(p.Policy),
			Role:          meeting.Role(p.Role),
			Microphone:    p.Microphone,
			Generation:    p.Generation,
		}
	}
	return meeting.MediaSnapshot{
		Exists:      snap.Exists,
		Connections: conns,
	}
}

func toDomainAccess(a media.GuestAccess) meeting.GuestAccess {
	switch a {
	case media.ListenOnly:
		return meeting.AccessListenOnly
	case media.MicrophoneAllowed:
		return meeting.AccessMicrophoneAllowed
	default:
		return meeting.AccessOther
	}
}
