package main

import (
	"time"

	"github.com/luminyra/parley/cmd/internal/settings"
	"github.com/luminyra/veto"
)

// Database-only commands do not need access to control or TLS credentials.
type databaseConfig struct {
	URL string `env:"DATABASE_URL" required:"true" secret:"true"`
}

type controlConfig struct {
	Listen      string `env:"LISTEN" default:"127.0.0.1:8080"`
	Control     settings.Control
	RTCAdminURL string `env:"RTC_ADMIN_URL" required:"true"`
	RTCNodes    string `env:"RTC_NODES" secret:"true"`
	// Keys of nodes that do not share PARLEY_RTC_KEY, as name=key pairs.
	RTCNodeKeys string `env:"RTC_NODE_KEYS" secret:"true"`
	// Permits plain HTTP to nodes at public addresses.
	RTCAllowPublicHTTP bool `env:"RTC_ALLOW_PUBLIC_HTTP" default:"false"`
	// How long a node must fail every check before its rooms move to the other
	// nodes. Zero never moves a room.
	RTCLostAfter time.Duration `env:"RTC_LOST_AFTER" default:"30s"`
	// Seats that rooms can reserve on each node. Zero uses the limit the node reports.
	RTCNodeCapacity int    `env:"RTC_NODE_CAPACITY" default:"0"`
	WardIssuer      string `env:"WARD_ISSUER"`
	AdminApp        string `env:"ADMIN_APP"`
	AdminTenants    string `env:"ADMIN_TENANTS"`
	GRPCListen      string `env:"GRPC_LISTEN"`
	GRPCTLSCert     string `env:"GRPC_TLS_CERT" secret:"true"`
	GRPCTLSKey      string `env:"GRPC_TLS_KEY" secret:"true"`
}

func (c controlConfig) Validate() error {
	if err := veto.All(
		veto.Field("PARLEY_RTC_LOST_AFTER", c.RTCLostAfter, veto.Min[time.Duration](0)),
		veto.Field("PARLEY_RTC_NODE_CAPACITY", c.RTCNodeCapacity, veto.Min(0)),
	); err != nil {
		return err
	}
	if c.WardIssuer == "" && c.AdminApp == "" && c.AdminTenants == "" {
		return nil
	}
	return veto.All(
		veto.Field("PARLEY_WARD_ISSUER", c.WardIssuer, veto.Required),
		veto.Field("PARLEY_ADMIN_APP", c.AdminApp, veto.Required),
		veto.Field("PARLEY_ADMIN_TENANTS", c.AdminTenants, veto.NotBlank),
	)
}
