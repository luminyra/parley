package grpc

import (
	"context"
	"errors"
	"strings"
	"testing"

	pb "github.com/luminyra/parley/api/gen/go/parley/v1"
	"github.com/luminyra/parley/internal/domain/meeting"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestBackendRequiresOneAppKey(t *testing.T) {
	// No database: an invalid credential must be rejected before tenant lookup.
	r := new(backendServer)
	valid := "Bearer parley_sk_" + strings.Repeat("a", 43)
	for _, auth := range [][]string{nil, {"Bearer parley_guest_" + strings.Repeat("a", 43)}, {valid, valid}} {
		ctx := metadata.NewIncomingContext(t.Context(), metadata.MD{"authorization": auth})
		_, err := r.GetUsage(ctx, &pb.GetUsageRequest{})
		if status.Code(err) != codes.Unauthenticated {
			t.Fatalf("got %v", status.Code(err))
		}
	}
}

func TestBackendStatusDoesNotExposePrivateCause(t *testing.T) {
	private := errors.New("private connection details")
	for _, tc := range []struct {
		cause error
		want  codes.Code
	}{
		{private, codes.Internal},
		{errors.Join(private, context.Canceled), codes.Canceled},
		{errors.Join(private, context.DeadlineExceeded), codes.DeadlineExceeded},
		{errors.Join(private, meeting.ErrMediaUnavailable), codes.Unavailable},
	} {
		st := status.Convert(rpcError(tc.cause))
		if st.Code() != tc.want || strings.Contains(st.Message(), private.Error()) {
			t.Fatalf("incorrect public status for %s: %v", tc.want, st)
		}
	}

	st := status.Convert(rpcError(meeting.ErrFull))
	if st.Code() != codes.ResourceExhausted || st.Message() != "PARLEY_FULL" {
		t.Fatalf("unexpected status: %v", st)
	}
	details := st.Details()
	if len(details) != 1 {
		t.Fatalf("expected ErrorInfo detail, got %v", details)
	}
	info, ok := details[0].(*errdetails.ErrorInfo)
	if !ok || info.Domain != "parley" || info.Reason != "PARLEY_FULL" {
		t.Fatalf("unexpected ErrorInfo: %+v", details[0])
	}
}
