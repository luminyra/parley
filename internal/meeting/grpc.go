package meeting

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	pb "github.com/luminyra/parley/api/gen/go/parley/v1"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type backendRPC struct {
	pb.UnimplementedBackendServiceServer
	s Service
}

// RegisterBackend exposes the tenant-authenticated backend API.
func (s Service) RegisterBackend(reg grpc.ServiceRegistrar) {
	pb.RegisterBackendServiceServer(reg, &backendRPC{s: s})
}

var grpcCodes = map[*fault]codes.Code{
	invalid:      codes.InvalidArgument,
	missing:      codes.NotFound,
	closed:       codes.FailedPrecondition,
	full:         codes.ResourceExhausted,
	conflict:     codes.FailedPrecondition,
	quota:        codes.ResourceExhausted,
	forbidden:    codes.PermissionDenied,
	unauthorized: codes.Unauthenticated,
	unavailable:  codes.Unavailable,
}

func rpcError(e error) error {
	if e == nil {
		return nil
	}
	if errors.Is(e, context.DeadlineExceeded) {
		return status.FromContextError(context.DeadlineExceeded).Err()
	}
	if errors.Is(e, context.Canceled) {
		return status.FromContextError(context.Canceled).Err()
	}
	if errors.Is(e, pgx.ErrNoRows) {
		e = missing
	}
	var f *fault
	if !errors.As(e, &f) {
		return status.Error(codes.Internal, "PARLEY_INTERNAL")
	}
	code, ok := grpcCodes[f]
	if !ok {
		return status.Error(codes.Internal, "PARLEY_INTERNAL")
	}

	st := status.New(code, f.code)
	with, e := st.WithDetails(&errdetails.ErrorInfo{Domain: "parley", Reason: f.code})
	if e != nil {
		return st.Err()
	}
	return with.Err()
}
func backendCall[T any](ctx context.Context, s Service, do func(context.Context, string) (*T, error)) (*T, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	app, e := s.authenticateBackend(ctx, metadata.ValueFromIncomingContext(ctx, "authorization"))
	if e != nil {
		return nil, rpcError(e)
	}
	out, e := do(ctx, app)
	if e != nil {
		return nil, rpcError(e)
	}
	return out, nil
}
func sessionCall[T any](ctx context.Context, s Service, id string, do func(context.Context, pgx.Tx, Session) (*T, error)) (*T, error) {
	return backendCall(ctx, s, func(ctx context.Context, app string) (out *T, e error) {
		u, e := uuid.Parse(id)
		if e != nil {
			return nil, missing
		}
		e = s.withSession(ctx, app, u.String(), func(tx pgx.Tx, ss Session) error {
			var err error
			out, err = do(ctx, tx, ss)
			return err
		})
		return
	})
}
func (r *backendRPC) CreateMeeting(ctx context.Context, in *pb.CreateMeetingRequest) (*pb.Session, error) {
	return backendCall(ctx, r.s, func(ctx context.Context, app string) (*pb.Session, error) {
		x, e := r.s.create(ctx, app, Create{RequestID: in.RequestId, Owner: in.OwnerId, Title: in.Title, Capacity: int(in.Capacity)})
		if e != nil {
			return nil, e
		}
		return &pb.Session{SessionId: x.ID, MeetingId: x.Meeting, OwnerId: x.Owner, Title: x.Title, Capacity: int32(x.Capacity), Closed: x.Closed, AllMuted: x.AllMuted}, nil
	})
}
func (r *backendRPC) IssueHostTicket(ctx context.Context, in *pb.SessionRequest) (*pb.Ticket, error) {
	return sessionCall(ctx, r.s, in.SessionId, func(ctx context.Context, tx pgx.Tx, s Session) (*pb.Ticket, error) {
		t, e := r.s.hostTicket(ctx, tx, s)
		if e != nil {
			return nil, e
		}
		return &pb.Ticket{Url: t.URL, Token: t.Token, Role: t.Role, Protocol: t.Protocol}, nil
	})
}
func (r *backendRPC) CreateInvitation(ctx context.Context, in *pb.SessionRequest) (*pb.Invitation, error) {
	return sessionCall(ctx, r.s, in.SessionId, func(ctx context.Context, tx pgx.Tx, s Session) (*pb.Invitation, error) {
		x, e := invite(ctx, tx, s)
		if e != nil {
			return nil, e
		}
		return &pb.Invitation{GuestId: x.ID, Invitation: x.Secret, ExpiresAt: timestamppb.New(x.Expires)}, nil
	})
}
func (r *backendRPC) ListGuests(ctx context.Context, in *pb.SessionRequest) (*pb.ListGuestsResponse, error) {
	return sessionCall(ctx, r.s, in.SessionId, func(ctx context.Context, tx pgx.Tx, s Session) (*pb.ListGuestsResponse, error) {
		xs, e := guests(ctx, tx, s)
		if e != nil {
			return nil, e
		}
		res := new(pb.ListGuestsResponse)
		for _, x := range xs {
			res.Guests = append(res.Guests, &pb.Guest{GuestId: x.ID, Name: x.Name, State: x.State, Muted: x.Muted, MediaPending: x.Pending})
		}
		return res, nil
	})
}
func (r *backendRPC) ControlGuest(ctx context.Context, in *pb.ControlGuestRequest) (*pb.GuestControl, error) {
	return sessionCall(ctx, r.s, in.SessionId, func(ctx context.Context, tx pgx.Tx, s Session) (*pb.GuestControl, error) {
		cmd := map[pb.GuestAction]string{pb.GuestAction_GUEST_ACTION_ADMIT: "admit", pb.GuestAction_GUEST_ACTION_DENY: "deny", pb.GuestAction_GUEST_ACTION_REMOVE: "remove", pb.GuestAction_GUEST_ACTION_MUTE: "mute", pb.GuestAction_GUEST_ACTION_UNMUTE: "unmute"}[in.Action]
		if cmd == "" {
			return nil, invalid
		}
		x, e := decide(ctx, tx, s, in.GuestId, cmd)
		if e != nil {
			return nil, e
		}
		return &pb.GuestControl{State: x.State, Muted: x.Muted, MediaPending: x.Pending}, nil
	})
}
func (r *backendRPC) SetMicrophonePolicy(ctx context.Context, in *pb.SetMicrophonePolicyRequest) (*pb.MicrophonePolicy, error) {
	return sessionCall(ctx, r.s, in.SessionId, func(ctx context.Context, tx pgx.Tx, s Session) (*pb.MicrophonePolicy, error) {
		if in.Muted == nil {
			return nil, invalid
		}
		return &pb.MicrophonePolicy{AllMuted: *in.Muted}, setMicrophone(ctx, tx, s, *in.Muted)
	})
}
func (r *backendRPC) EndSession(ctx context.Context, in *pb.SessionRequest) (*pb.EndSessionResponse, error) {
	return sessionCall(ctx, r.s, in.SessionId, func(ctx context.Context, tx pgx.Tx, s Session) (*pb.EndSessionResponse, error) {
		return &pb.EndSessionResponse{Ended: true}, endSession(ctx, tx, s)
	})
}
func (r *backendRPC) GetUsage(ctx context.Context, in *pb.GetUsageRequest) (*pb.DailyUsage, error) {
	return backendCall(ctx, r.s, func(ctx context.Context, app string) (*pb.DailyUsage, error) {
		x, e := r.s.dailyUsage(ctx, app, in.Day)
		if e != nil {
			return nil, e
		}
		return &pb.DailyUsage{Day: x.Day, SessionsCreated: x.Sessions, ObservedConnections: x.Connections, ObservedParticipantSeconds: x.Seconds}, nil
	})
}
