//go:build parley_sdk_consumer

package consumer

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	pb "github.com/luminyra/parley/api/gen/go/parley/v1"
	"github.com/luminyra/parley/sdk/go"
	"github.com/luminyra/trans/rpc"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestConsumer(t *testing.T) {
	cert, e := os.ReadFile(os.Getenv("PARLEY_GRPC_TLS_CERT"))
	if e != nil {
		t.Fatal(e)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(cert) {
		t.Fatal("test CA missing")
	}
	client := func(key string) *parley.Client {
		c, e := parley.Connect(parley.ClientConfig{Address: os.Getenv("PARLEY_GRPC_LISTEN"), Key: key}, rpc.ClientOptions{TLS: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}})
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	a, b := client(os.Getenv("TEST_KEY_A")), client(os.Getenv("TEST_KEY_B"))
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	ctx = rpc.WithBearer(ctx, os.Getenv("TEST_KEY_B"))
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	want := func(e error, code codes.Code, reason string) {
		t.Helper()
		s := status.Convert(rpc.Public(e))
		if s.Code() != code {
			t.Fatalf("got %s, want %s", s.Code(), code)
		}
		for _, d := range s.Details() {
			if v, ok := d.(*errdetails.ErrorInfo); ok && v.Domain == "parley" && v.Reason == reason {
				return
			}
		}
		t.Fatalf("missing reason %s", reason)
	}
	req := &pb.CreateMeetingRequest{RequestId: "order", Title: "SDK", OwnerId: "verified-host", Capacity: 2}
	session, e := a.CreateMeeting(ctx, req)
	must(e)
	id := session.GetSessionId()
	again, e := a.CreateMeeting(ctx, req)
	must(e)
	if id == "" || again.GetSessionId() != id {
		t.Fatal("idempotency")
	}
	_, e = b.HostTicket(ctx, id)
	want(e, codes.NotFound, "PARLEY_NOT_FOUND")
	bad := client("parley_sk_" + strings.Repeat("x", 43))
	_, e = bad.Guests(ctx, id)
	want(e, codes.Unauthenticated, "PARLEY_UNAUTHENTICATED")
	ticket, e := a.HostTicket(ctx, id)
	must(e)
	if ticket.GetRole() != "host" || ticket.GetToken() == "" || ticket.GetProtocol() != "parley-rtc.v1" {
		t.Fatal("wrong native ticket")
	}
	inv, e := a.Invite(ctx, id)
	must(e)
	if !inv.GetExpiresAt().AsTime().After(time.Now()) {
		t.Fatal("invitation expiry")
	}
	r, e := http.NewRequestWithContext(ctx, "POST", "http://"+os.Getenv("PARLEY_LISTEN")+"/v1/guest/redeem", strings.NewReader(`{"displayName":"guest"}`))
	must(e)
	r.Header.Set("Authorization", "Bearer "+inv.GetInvitation())
	resp, e := http.DefaultClient.Do(r)
	must(e)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("redeem: %d", resp.StatusCode)
	}
	g, e := a.ControlGuest(ctx, id, inv.GuestId, pb.GuestAction_GUEST_ACTION_ADMIT)
	must(e)
	if g.State != "admitted" || g.Muted != nil {
		t.Fatal("admission result")
	}
	g, e = a.ControlGuest(ctx, id, inv.GuestId, pb.GuestAction_GUEST_ACTION_MUTE)
	must(e)
	if !g.GetMuted() || !g.GetMediaPending() {
		t.Fatal("mute not scheduled")
	}
	roster, e := a.Guests(ctx, id)
	must(e)
	if len(roster) != 1 || !roster[0].Muted {
		t.Fatal("roster mismatch")
	}
	must(a.MuteAll(ctx, id, true))
	_, e = a.Backend.SetMicrophonePolicy(ctx, &pb.SetMicrophonePolicyRequest{SessionId: id})
	want(e, codes.InvalidArgument, "PARLEY_INVALID_ARGUMENT")
	must(a.MuteAll(ctx, id, false))
	day, e := a.Usage(ctx, time.Now())
	must(e)
	if day.SessionsCreated != 1 {
		t.Fatal("usage for A")
	}
	day, e = b.Usage(ctx, time.Now())
	must(e)
	if day.SessionsCreated != 0 {
		t.Fatal("usage for B")
	}
	must(a.End(ctx, id))
	_, e = a.HostTicket(ctx, id)
	want(e, codes.FailedPrecondition, "PARLEY_SESSION_ENDED")
}
