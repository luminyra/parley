package meeting

import (
	"context"
	"errors"
	"strings"
	"testing"

	pb "github.com/luminyra/parley/api/gen/go/parley/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestBackendRequiresOneAppKey(t *testing.T) {
	// No database: an invalid credential must be rejected before tenant lookup.
	r := new(backendRPC)
	valid := "Bearer parley_sk_" + strings.Repeat("a", 43)
	for _, auth := range [][]string{nil, {"Bearer parley_guest_" + strings.Repeat("a", 43)}, {valid, valid}} {
		ctx := metadata.NewIncomingContext(t.Context(), metadata.MD{"authorization": auth})
		_, e := r.GetUsage(ctx, &pb.GetUsageRequest{})
		if status.Code(e) != codes.Unauthenticated {
			t.Fatalf("got %v", status.Code(e))
		}
	}
}
func TestBackendStatusDoesNotExposePrivateCause(t *testing.T) {
	private := errors.New("private connection details")
	for _, tc := range []struct {
		cause error
		want  codes.Code
	}{{private, codes.Internal}, {errors.Join(private, context.Canceled), codes.Canceled}, {errors.Join(private, context.DeadlineExceeded), codes.DeadlineExceeded}, {errors.Join(private, unavailable), codes.Unavailable}} {
		st := status.Convert(rpcError(tc.cause))
		if st.Code() != tc.want || strings.Contains(st.Message(), private.Error()) {
			t.Fatalf("incorrect public status for %s", tc.want)
		}
	}
}
