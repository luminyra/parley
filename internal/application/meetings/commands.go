package meetings

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/luminyra/parley/internal/domain/meeting"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/writ"
)

// Commands holds all write use cases of the meeting control plane as typed
// writ.Command handlers wrapped with the shared middleware chain.
type Commands struct {
	Store       Store
	Media       Media
	Nodes       []string      // RTC nodes that take new rooms; empty means the default one
	LostAfter   time.Duration // see meeting.Service.RTCLostAfter
	Directory   Directory
	MaxCapacity int
	Logger      *slog.Logger
	Layers      []writ.Layer

	once sync.Once
	cmd  commandSet
}

type commandSet struct {
	addApp                writ.Command[AddAppCmd, AddAppResult]
	updateSettings        writ.Command[UpdateSettingsCmd, meeting.AppSettings]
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
	setSpeech             writ.Command[SetSpeechCmd, AppliedResult]
	linkUser              writ.Command[LinkUserCmd, UserLinkResult]
	unlinkUser            writ.Command[UnlinkUserCmd, UserLinkResult]
	reconcileSession      writ.Command[ReconcileSessionCmd, struct{}]
	applyGuestControl     writ.Command[ApplyGuestControlCmd, struct{}]
	applyMemberDisconnect writ.Command[ApplyMemberDisconnectCmd, struct{}]
	cleanupSession        writ.Command[CleanupSessionCmd, struct{}]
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
			updateSettings:        writ.NewCommand("meetings.UpdateSettings", updateSettingsHandler{c}, layers()...),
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
			setSpeech:             writ.NewCommand("meetings.SetSpeech", setSpeechHandler{c}, layers()...),
			linkUser:              writ.NewCommand("meetings.LinkUser", linkUserHandler{c}, layers()...),
			unlinkUser:            writ.NewCommand("meetings.UnlinkUser", unlinkUserHandler{c}, layers()...),
			reconcileSession:      writ.NewCommand("meetings.ReconcileSession", reconcileSessionHandler{c}, layers()...),
			applyGuestControl:     writ.NewCommand("meetings.ApplyGuestControl", applyGuestControlHandler{c}, layers()...),
			applyMemberDisconnect: writ.NewCommand("meetings.ApplyMemberDisconnect", applyMemberDisconnectHandler{c}, layers()...),
			cleanupSession:        writ.NewCommand("meetings.CleanupSession", cleanupSessionHandler{c}, layers()...),
		}
	})
	return &c.cmd
}

// withSession runs fn in a transaction while holding the row lock on the session.
// fn must not call the media node: read or commit an intent here, call the node
// outside, then commit the result in a second withSession that checks that the
// intent still stands.
func (c *Commands) withSession(ctx context.Context, appID, sessionID string, fn func(ctx context.Context, ss meeting.Session) error) error {
	return c.Store.Tx(ctx, func(ctx context.Context) error {
		ss, err := c.Store.LockSession(ctx, appID, sessionID)
		if err != nil {
			return err
		}
		return fn(ctx, ss)
	})
}

// ticketPlan derives the join to sign, or false when no ticket is due now.
type ticketPlan func(context.Context, meeting.Session) (meeting.JoinIntent, bool, error)

// issueTicket has the node sign a ticket between two transactions that both run
// plan. The second hands the ticket out only if plan still asks for exactly the
// join that was signed, on the same node; commit then records it under the same lock. Nobody ever
// sees the token of a ticket withheld here, and the node lets it expire.
func (c *Commands) issueTicket(ctx context.Context, appID, sessionID string, plan ticketPlan, commit func(context.Context, meeting.Session, meeting.JoinIntent) error) (media.Ticket, bool, error) {
	var intent meeting.JoinIntent
	var due bool
	err := c.withSession(ctx, appID, sessionID, func(ctx context.Context, ss meeting.Session) (err error) {
		intent, due, err = plan(ctx, ss)
		return err
	})
	if err != nil || !due {
		return media.Ticket{}, false, err
	}
	ticket, err := c.signTicket(ctx, intent)
	if err != nil {
		return media.Ticket{}, false, err
	}
	issued := false
	var refusal error
	err = c.withSession(ctx, appID, sessionID, func(ctx context.Context, ss meeting.Session) error {
		if ss.Closed {
			// The ticket may have recreated the room after it was closed.
			if err := c.Store.RequeueSessionCleanup(ctx, ss.ID); err != nil {
				return err
			}
		}
		current, due, err := plan(ctx, ss)
		// The node got a later request on its own, and keeps that one.
		current.Speech = intent.Speech
		if err != nil || !due || current != intent {
			refusal = err
			return nil // Keep the requeued cleanup.
		}
		if commit != nil {
			if err := commit(ctx, ss, intent); err != nil {
				return err
			}
		}
		issued = true
		return c.Store.MarkSessionMediaStarted(ctx, ss.ID)
	})
	if err == nil {
		err = refusal
	}
	if err != nil || !issued {
		return media.Ticket{}, false, err
	}
	return ticket, true, nil
}

// signTicket issues a ticket from the media node.
func (c *Commands) signTicket(ctx context.Context, intent meeting.JoinIntent) (media.Ticket, error) {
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
	return out, nil
}

func mediaRoom(ss meeting.Session) media.Room {
	return media.Room{SessionID: ss.ID, Node: ss.Node, Epoch: ss.Epoch, Managed: ss.IsManaged()}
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
		Epoch:       intent.Epoch,
		Node:        intent.Node,
		Speech:      media.Speech(intent.Speech),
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
		Speech:      meeting.Speech(snap.Speech),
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
