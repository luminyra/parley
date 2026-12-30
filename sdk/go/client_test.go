package parley_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	pb "github.com/luminyra/parley/api/gen/go/parley/v1"
	"github.com/luminyra/parley/sdk/go"
)

func TestDialValidatesConfigWithoutEchoingKey(t *testing.T) {
	for _, cfg := range []parley.ClientConfig{{Key: "private-user-token"}, {Address: "localhost:443", Key: "private-user-token"}, {Address: "localhost:443", Key: "parley_sk_short"}} {
		c, err := parley.Dial(cfg)
		if err == nil || c != nil || strings.Contains(err.Error(), cfg.Key) {
			t.Fatal("expected a safe configuration error")
		}
	}
}
func TestDialIsLazy(t *testing.T) {
	c, err := parley.Dial(parley.ClientConfig{Address: "127.0.0.1:1", Key: "parley_sk_" + strings.Repeat("a", 43)})
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
}

func ExampleClient_CreateMeeting() {
	c, err := parley.Dial(parley.ClientConfig{Address: "meet.example.com:443", Key: os.Getenv("PARLEY_APP_KEY")})
	if err != nil {
		return
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Your backend must first verify that the caller may host this meeting.
	_, err = c.CreateMeeting(ctx, &pb.CreateMeetingRequest{RequestId: "meeting-order-42", OwnerId: "verified-host", Title: "项目评审", Capacity: 2})
	if err != nil {
		return
	}
}
