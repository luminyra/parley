package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/luminyra/parley/internal/meeting"
)

func TestGRPCListener(t *testing.T) {
	s := meeting.Service{}
	for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0", "localhost:0", "invalid"} {
		if _, err := backendEndpoint(s, addr, "", ""); err == nil {
			t.Fatalf("plaintext allowed on %s", addr)
		}
	}
	missing := filepath.Join(t.TempDir(), "private-key")
	if _, err := backendEndpoint(s, "127.0.0.1:0", "", missing); err == nil || strings.Contains(err.Error(), missing) {
		t.Fatal("invalid TLS configuration must fail without exposing paths")
	}
	if endpoint, err := backendEndpoint(s, "", "", ""); endpoint != nil || err != nil {
		t.Fatal("listener should be opt-in")
	}
	endpoint, err := backendEndpoint(s, "127.0.0.1:0", "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer endpoint.Close()
	if _, ok := endpoint.Server().GetServiceInfo()["parley.v1.BackendService"]; !ok {
		t.Fatal("service not registered")
	}
	if err := endpoint.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	conflict, err := backendEndpoint(s, endpoint.Addr().String(), "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer conflict.Close()
	if err := conflict.Start(t.Context()); err == nil {
		t.Fatal("expected bind failure")
	}
	if err := endpoint.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := endpoint.Wait(); err != nil {
		t.Fatal(err)
	}
}
