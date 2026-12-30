// Package grpc implements the inbound gRPC transport adapter for Parley's
// tenant-authenticated BackendService.
package grpc

import (
	"context"
	"errors"
	"time"

	pb "github.com/luminyra/parley/api/gen/go/parley/v1"
	"github.com/luminyra/parley/internal/application/meetings"
	"github.com/luminyra/parley/internal/domain/meeting"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	gogrpc "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type backendServer struct {
	pb.UnimplementedBackendServiceServer
	commands *meetings.Commands
	queries  meetings.Queries
}

// RegisterBackend exposes the tenant-authenticated BackendService gRPC API.
func RegisterBackend(reg gogrpc.ServiceRegistrar, commands *meetings.Commands, queries meetings.Queries) {
	pb.RegisterBackendServiceServer(reg, &backendServer{commands: commands, queries: queries})
}

var grpcCodes = map[*meeting.Error]codes.Code{
	meeting.ErrInvalidArgument:      codes.InvalidArgument,
	meeting.ErrNotFound:             codes.NotFound,
	meeting.ErrSessionEnded:         codes.FailedPrecondition,
	meeting.ErrFull:                 codes.ResourceExhausted,
	meeting.ErrConflict:             codes.FailedPrecondition,
	meeting.ErrQuotaExceeded:        codes.ResourceExhausted,
	meeting.ErrForbidden:            codes.PermissionDenied,
	meeting.ErrUnauthenticated:      codes.Unauthenticated,
	meeting.ErrNoCapacity:           codes.ResourceExhausted,
	meeting.ErrMediaUnavailable:     codes.Unavailable,
	meeting.ErrIdentityUnavailable:  codes.Unavailable,
	meeting.ErrDirectoryUnavailable: codes.Unavailable,
}

func rpcError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(context.DeadlineExceeded).Err()
	}
	if errors.Is(err, context.Canceled) {
		return status.FromContextError(context.Canceled).Err()
	}
	var domErr *meeting.Error
	if !errors.As(err, &domErr) {
		return status.Error(codes.Internal, "PARLEY_INTERNAL")
	}
	code, ok := grpcCodes[domErr]
	if !ok {
		return status.Error(codes.Internal, "PARLEY_INTERNAL")
	}
	st := status.New(code, domErr.Code)
	with, detailErr := st.WithDetails(&errdetails.ErrorInfo{Domain: "parley", Reason: domErr.Code})
	if detailErr != nil {
		return st.Err()
	}
	return with.Err()
}

func backendCall[T any](ctx context.Context, queries meetings.Queries, do func(context.Context, string) (*T, error)) (*T, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	app, err := queries.AuthenticateBackend(ctx, metadata.ValueFromIncomingContext(ctx, "authorization"))
	if err != nil {
		return nil, rpcError(err)
	}
	out, err := do(ctx, app)
	if err != nil {
		return nil, rpcError(err)
	}
	return out, nil
}

func (s *backendServer) CreateMeeting(ctx context.Context, in *pb.CreateMeetingRequest) (*pb.Session, error) {
	return backendCall(ctx, s.queries, func(ctx context.Context, app string) (*pb.Session, error) {
		x, err := s.commands.CreateMeeting(ctx, meetings.CreateMeetingCmd{
			AppID:     app,
			RequestID: in.RequestId,
			OwnerID:   in.OwnerId,
			Title:     in.Title,
			Capacity:  int(in.Capacity),
		})
		if err != nil {
			return nil, err
		}
		return &pb.Session{
			SessionId: x.ID,
			MeetingId: x.MeetingID,
			OwnerId:   x.OwnerID,
			Title:     x.Title,
			Capacity:  int32(x.Capacity),
			Closed:    x.Closed,
			AllMuted:  x.AllMuted,
		}, nil
	})
}

func (s *backendServer) IssueHostTicket(ctx context.Context, in *pb.SessionRequest) (*pb.Ticket, error) {
	return backendCall(ctx, s.queries, func(ctx context.Context, app string) (*pb.Ticket, error) {
		t, err := s.commands.IssueHostTicket(ctx, app, in.SessionId)
		if err != nil {
			return nil, err
		}
		return &pb.Ticket{Url: t.URL, Token: t.Token, Role: t.Role, Protocol: t.Protocol}, nil
	})
}

func (s *backendServer) CreateInvitation(ctx context.Context, in *pb.SessionRequest) (*pb.Invitation, error) {
	return backendCall(ctx, s.queries, func(ctx context.Context, app string) (*pb.Invitation, error) {
		x, err := s.commands.CreateInvitation(ctx, app, in.SessionId)
		if err != nil {
			return nil, err
		}
		return &pb.Invitation{GuestId: x.GuestID, Invitation: x.Secret, ExpiresAt: timestamppb.New(x.ExpiresAt)}, nil
	})
}

func (s *backendServer) ListGuests(ctx context.Context, in *pb.SessionRequest) (*pb.ListGuestsResponse, error) {
	return backendCall(ctx, s.queries, func(ctx context.Context, app string) (*pb.ListGuestsResponse, error) {
		xs, err := s.queries.ListGuests(ctx, app, in.SessionId)
		if err != nil {
			return nil, err
		}
		res := new(pb.ListGuestsResponse)
		for _, x := range xs {
			res.Guests = append(res.Guests, &pb.Guest{
				GuestId:      x.ID,
				Name:         x.Name,
				State:        string(x.State),
				Muted:        x.Muted,
				MediaPending: x.Pending,
			})
		}
		return res, nil
	})
}

func (s *backendServer) ControlGuest(ctx context.Context, in *pb.ControlGuestRequest) (*pb.GuestControl, error) {
	return backendCall(ctx, s.queries, func(ctx context.Context, app string) (*pb.GuestControl, error) {
		if !meeting.ValidUUID(in.SessionId) {
			return nil, meeting.ErrNotFound
		}
		action := map[pb.GuestAction]meeting.GuestAction{
			pb.GuestAction_GUEST_ACTION_ADMIT:  meeting.GuestActionAdmit,
			pb.GuestAction_GUEST_ACTION_DENY:   meeting.GuestActionDeny,
			pb.GuestAction_GUEST_ACTION_REMOVE: meeting.GuestActionRemove,
			pb.GuestAction_GUEST_ACTION_MUTE:   meeting.GuestActionMute,
			pb.GuestAction_GUEST_ACTION_UNMUTE: meeting.GuestActionUnmute,
		}[in.Action]
		if action == "" {
			return nil, meeting.ErrInvalidArgument
		}
		x, err := s.commands.ControlGuest(ctx, meetings.ControlGuestCmd{
			AppID:     app,
			SessionID: in.SessionId,
			GuestID:   in.GuestId,
			Action:    action,
		})
		if err != nil {
			return nil, err
		}
		return &pb.GuestControl{State: string(x.State), Muted: x.Muted, MediaPending: x.Pending}, nil
	})
}

func (s *backendServer) SetMicrophonePolicy(ctx context.Context, in *pb.SetMicrophonePolicyRequest) (*pb.MicrophonePolicy, error) {
	return backendCall(ctx, s.queries, func(ctx context.Context, app string) (*pb.MicrophonePolicy, error) {
		if !meeting.ValidUUID(in.SessionId) {
			return nil, meeting.ErrNotFound
		}
		if in.Muted == nil {
			return nil, meeting.ErrInvalidArgument
		}
		res, err := s.commands.SetMicrophonePolicy(ctx, app, in.SessionId, *in.Muted)
		if err != nil {
			return nil, err
		}
		return &pb.MicrophonePolicy{AllMuted: res.AllMuted}, nil
	})
}

func (s *backendServer) EndSession(ctx context.Context, in *pb.SessionRequest) (*pb.EndSessionResponse, error) {
	return backendCall(ctx, s.queries, func(ctx context.Context, app string) (*pb.EndSessionResponse, error) {
		res, err := s.commands.EndSession(ctx, app, in.SessionId)
		if err != nil {
			return nil, err
		}
		return &pb.EndSessionResponse{Ended: res.Ended}, nil
	})
}

func (s *backendServer) GetUsage(ctx context.Context, in *pb.GetUsageRequest) (*pb.DailyUsage, error) {
	return backendCall(ctx, s.queries, func(ctx context.Context, app string) (*pb.DailyUsage, error) {
		x, err := s.queries.DailyUsage(ctx, app, in.Day)
		if err != nil {
			return nil, err
		}
		return &pb.DailyUsage{
			Day:                        x.Day,
			SessionsCreated:            x.Sessions,
			ObservedConnections:        x.Connections,
			ObservedParticipantSeconds: x.Seconds,
		}, nil
	})
}
