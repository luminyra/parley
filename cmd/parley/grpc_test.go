package main

import (
	"testing"

	"github.com/luminyra/parley/internal/meeting"
)

func TestGRPCListener(t *testing.T) {
	s := meeting.Service{}
	for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0", "localhost:0"} {
		if _, _, e := backendListener(s, addr, "", ""); e == nil {
			t.Fatalf("plaintext allowed on %s", addr)
		}
	}
	srv, l, e := backendListener(s, "", "", "")
	if srv != nil || l != nil || e != nil {
		t.Fatal("listener should be opt-in")
	}
	srv, l, e = backendListener(s, "127.0.0.1:0", "", "")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	defer srv.Stop()
	if _, ok := srv.GetServiceInfo()["parley.v1.BackendService"]; !ok {
		t.Fatal("service not registered")
	}
}
