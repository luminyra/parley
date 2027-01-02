package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRTCConfigDefaults(t *testing.T) {
	configureRTC(t)
	t.Setenv("PARLEY_RTC_LISTEN", "")
	t.Setenv("PARLEY_RTC_ADMIN_LISTEN", "")
	t.Setenv("PARLEY_RTC_PUBLIC_URL_FILE", "/unrelated/file")
	cfg, err := loadConfig()
	if err != nil || cfg.Listen != "127.0.0.1:7880" || cfg.AdminListen != "127.0.0.1:7881" ||
		cfg.PublicURL != "ws://127.0.0.1:7880/rtc/v1" || cfg.network().UDPMin != 0 || cfg.network().UDPMax != 0 {
		t.Fatalf("unexpected RTC defaults: %v", err)
	}
	t.Setenv("PARLEY_RTC_ADVERTISE_IP", "192.0.2.1")
	t.Setenv("PARLEY_RTC_UDP_MIN", "1")
	t.Setenv("PARLEY_RTC_UDP_MAX", "65535")
	cfg, err = loadConfig()
	network := cfg.network()
	if err != nil || network.AdvertiseIP != "192.0.2.1" || network.UDPMin != 1 || network.UDPMax != 65535 {
		t.Fatalf("unexpected RTC network: %v", err)
	}
}

func TestRTCRejectsInvalidUDPRange(t *testing.T) {
	configureRTC(t)
	for _, tt := range []struct{ name, min, max string }{
		{"explicit zero", "0", "0"},
		{"missing maximum", "1", ""},
		{"missing minimum", "", "1"},
		{"reversed", "2", "1"},
		{"negative", "-1", "1"},
		{"overflow", "1", "65536"},
		{"malformed", "private-value", "1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PARLEY_RTC_UDP_MIN", tt.min)
			t.Setenv("PARLEY_RTC_UDP_MAX", tt.max)
			_, err := loadConfig()
			if err == nil || !strings.Contains(err.Error(), "PARLEY_RTC_UDP_") || strings.Contains(err.Error(), "private-value") {
				t.Fatal("expected redacted UDP range error")
			}
		})
	}
}

func TestRTCStartupErrorsHideSecrets(t *testing.T) {
	configureRTC(t)
	for _, key := range []string{"KEY", "ADMISSION_KEY", "SPEECH_URL", "SPEECH_KEY", "PUBLIC_URL", "BROWSER_ORIGINS"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("PARLEY_RTC_"+key, "private-value")
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			if err := run(ctx); err == nil || ctx.Err() != nil || strings.Contains(err.Error(), "private-value") {
				t.Fatal("expected a redacted startup error")
			}
		})
	}
}

func TestSharedUDPPort(t *testing.T) {
	configureRTC(t)
	for _, value := range []string{"0", "65536", "private-value"} {
		t.Setenv("PARLEY_RTC_UDP_PORT", value)
		if _, err := loadConfig(); err == nil || strings.Contains(err.Error(), "private-value") {
			t.Fatal("invalid port accepted or leaked")
		}
	}
	t.Setenv("PARLEY_RTC_UDP_PORT", "443")
	cfg, err := loadConfig()
	if err != nil || cfg.network().UDPPort != 443 {
		t.Fatalf("shared port: %v", err)
	}
	t.Setenv("PARLEY_RTC_UDP_MIN", "41000")
	t.Setenv("PARLEY_RTC_UDP_MAX", "41099")
	if _, err := loadConfig(); err == nil {
		t.Fatal("conflicting port range accepted")
	}
}

func TestTrustedProxies(t *testing.T) {
	configureRTC(t)
	t.Setenv("PARLEY_RTC_TRUSTED_PROXIES", "127.0.0.0/8,10.1.0.0/16")
	cfg, err := loadConfig()
	if err != nil || len(cfg.TrustedProxies) != 2 || cfg.TrustedProxies[1].String() != "10.1.0.0/16" {
		t.Fatalf("proxies: %v %v", cfg.TrustedProxies, err)
	}
	t.Setenv("PARLEY_RTC_TRUSTED_PROXIES", "private-value")
	if _, err := loadConfig(); err == nil || !strings.Contains(err.Error(), "PARLEY_RTC_TRUSTED_PROXIES") || strings.Contains(err.Error(), "private-value") {
		t.Fatal("invalid proxy accepted or misreported")
	}
}
