package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/luminyra/conf"
	"github.com/luminyra/parley/cmd/internal/settings"
)

func configureControl(t *testing.T) {
	t.Helper()
	for _, key := range []string{"LISTEN", "WARD_ISSUER", "ADMIN_APP", "ADMIN_TENANTS", "GRPC_LISTEN", "GRPC_TLS_CERT", "GRPC_TLS_KEY"} {
		t.Setenv("PARLEY_"+key, "")
	}
	t.Setenv("PARLEY_DATABASE_URL", "postgres://tester@127.0.0.1:1/parley?sslmode=disable")
	t.Setenv("PARLEY_RTC_ADMIN_URL", "http://127.0.0.1:7881")
	t.Setenv("PARLEY_RTC_KEY", strings.Repeat("k", 32))
}

func TestDatabaseCommandsIgnoreControlSettings(t *testing.T) {
	configureControl(t)
	t.Setenv("PARLEY_RTC_KEY", "")
	t.Setenv("PARLEY_RTC_ADMIN_URL", "")
	t.Setenv("PARLEY_ADMIN_APP", "incomplete")
	t.Setenv("PARLEY_GRPC_TLS_KEY", "unreadable")
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // Exercise database access without a running PostgreSQL instance.
	for _, cmd := range [][]string{{"migrate"}, {"app-create", "tenant"}} {
		t.Run(cmd[0], func(t *testing.T) {
			if err := run(ctx, cmd); !errors.Is(err, context.Canceled) {
				t.Fatalf("expected cancelled database operation: %v", err)
			}
		})
	}
	if err := run(ctx, []string{"serve"}); err == nil || !strings.Contains(err.Error(), "PARLEY_RTC_KEY") {
		t.Fatalf("serve must validate RTC credentials: %v", err)
	}
}

func TestControlDefaultsAndOverrides(t *testing.T) {
	configureControl(t)
	t.Setenv("PARLEY_LISTEN_FILE", "/unrelated/file")
	t.Setenv("PARLEY_RTC_KEY", strings.Repeat("界", 11)) // 33 bytes.
	cfg, err := conf.Load[controlConfig](settings.Env())
	if err != nil || cfg.Listen != "127.0.0.1:8080" || cfg.GRPCListen != "" {
		t.Fatalf("unexpected listener defaults: %v", err)
	}
	t.Setenv("PARLEY_LISTEN", "127.0.0.1:6001")
	t.Setenv("PARLEY_WARD_ISSUER", "https://ward.example")
	t.Setenv("PARLEY_ADMIN_APP", "deck")
	t.Setenv("PARLEY_ADMIN_TENANTS", "one\ttwo three")
	t.Setenv("PARLEY_GRPC_LISTEN", "127.0.0.1:6002")
	t.Setenv("PARLEY_GRPC_TLS_CERT", "/cert")
	t.Setenv("PARLEY_GRPC_TLS_KEY", "/key")
	cfg, err = conf.Load[controlConfig](settings.Env())
	if err != nil || cfg.Listen != "127.0.0.1:6001" || cfg.AdminTenants != "one\ttwo three" ||
		cfg.GRPCListen != "127.0.0.1:6002" || cfg.GRPCTLSCert != "/cert" || cfg.GRPCTLSKey != "/key" {
		t.Fatalf("unexpected control settings: %v", err)
	}
	for _, key := range []string{"WARD_ISSUER", "ADMIN_APP", "ADMIN_TENANTS"} {
		t.Run(key, func(t *testing.T) {
			v := ""
			if key == "ADMIN_TENANTS" {
				v = " \t"
			}
			t.Setenv("PARLEY_"+key, v)
			_, err := conf.Load[controlConfig](settings.Env())
			if err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("missing admin field accepted: %v", err)
			}
		})
	}
}

func TestControlErrorsHideValues(t *testing.T) {
	configureControl(t)
	for _, tt := range []struct{ key, value, want string }{
		{"DATABASE_URL", "", "missing PARLEY_DATABASE_URL"},
		{"DATABASE_URL", "postgres://user:private@host:bad", "invalid database configuration"},
		{"RTC_ADMIN_URL", "http://user:private@host", "private RTC URL"},
		{"RTC_KEY", "private-value", "PARLEY_RTC_KEY"},
		{"RTC_NODE_KEYS", "default=private-value", "PARLEY_RTC_NODE_KEYS"},
		{"RTC_ADMIN_URL", "http://203.0.113.7:7881", "PARLEY_RTC_ALLOW_PUBLIC_HTTP"},
	} {
		t.Run(tt.key, func(t *testing.T) {
			t.Setenv("PARLEY_"+tt.key, tt.value)
			err := run(t.Context(), []string{"serve"})
			if err == nil || !strings.Contains(err.Error(), tt.want) || (tt.value != "" && strings.Contains(err.Error(), tt.value)) || strings.Contains(err.Error(), "user:private") {
				t.Fatal("expected a redacted startup error")
			}
		})
	}
}
