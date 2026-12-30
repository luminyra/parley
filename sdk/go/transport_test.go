package parley_test

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/luminyra/parley/api/gen/go/parley/v1"
	"github.com/luminyra/parley/sdk/go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type usageServer struct {
	pb.UnimplementedBackendServiceServer
	calls atomic.Int32
}

func (s *usageServer) GetUsage(_ context.Context, in *pb.GetUsageRequest) (*pb.DailyUsage, error) {
	s.calls.Add(1)
	return &pb.DailyUsage{Day: in.Day}, nil
}

// A plaintext endpoint cannot receive the key from a default-configured SDK.
func TestDialRequiresTLSUnlessExplicit(t *testing.T) {
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	server := grpc.NewServer()
	impl := new(usageServer)
	pb.RegisterBackendServiceServer(server, impl)
	go server.Serve(l)
	t.Cleanup(server.Stop)
	when := time.Date(2026, 1, 2, 0, 10, 0, 0, time.FixedZone("UTC+8", 8*3600))
	cfg := parley.ClientConfig{Address: l.Addr().String(), Key: "parley_sk_" + strings.Repeat("x", 43)}
	for _, plaintext := range []bool{false, true} {
		cfg.Insecure = plaintext
		c, e := parley.Dial(cfg)
		if e != nil {
			t.Fatal(e)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		v, e := c.Usage(ctx, when)
		cancel()
		c.Close()
		if !plaintext {
			if status.Code(e) != codes.Unavailable || impl.calls.Load() != 0 {
				t.Fatal("TLS should fail before making an RPC")
			}
		} else if e != nil || v.GetDay() != "2026-01-01" || impl.calls.Load() != 1 {
			t.Fatalf("explicit loopback call failed: %v", e)
		}
	}
}
