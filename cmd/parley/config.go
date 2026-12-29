package main

import (
	"github.com/luminyra/parley/cmd/internal/settings"
	"github.com/luminyra/veto"
)

// Database-only commands do not need access to control or TLS credentials.
type databaseConfig struct {
	URL string `env:"DATABASE_URL" required:"true" secret:"true"`
}

type controlConfig struct {
	Listen       string `env:"LISTEN" default:"127.0.0.1:8080"`
	Control      settings.Control
	RTCAdminURL  string `env:"RTC_ADMIN_URL" required:"true"`
	RTCNodes string `env:"RTC_NODES" secret:"true"`
	WardIssuer   string `env:"WARD_ISSUER"`
	AdminApp     string `env:"ADMIN_APP"`
	AdminTenants string `env:"ADMIN_TENANTS"`
	GRPCListen   string `env:"GRPC_LISTEN"`
	GRPCTLSCert  string `env:"GRPC_TLS_CERT" secret:"true"`
	GRPCTLSKey   string `env:"GRPC_TLS_KEY" secret:"true"`
}

func (c controlConfig) Validate() error {
	if c.WardIssuer == "" && c.AdminApp == "" && c.AdminTenants == "" {
		return nil
	}
	return veto.All(
		veto.Field("PARLEY_WARD_ISSUER", c.WardIssuer, veto.Required),
		veto.Field("PARLEY_ADMIN_APP", c.AdminApp, veto.Required),
		veto.Field("PARLEY_ADMIN_TENANTS", c.AdminTenants, veto.NotBlank),
	)
}
