package main

import (
	"errors"
	"net/netip"
	"time"

	"github.com/luminyra/conf"
	"github.com/luminyra/parley/cmd/internal/settings"
	"github.com/luminyra/parley/internal/rtc"
	"github.com/luminyra/veto"
)

type rtcConfig struct {
	Listen         string `env:"RTC_LISTEN" default:"127.0.0.1:7880"`
	AdminListen    string `env:"RTC_ADMIN_LISTEN" default:"127.0.0.1:7881"`
	PublicURL      string `env:"RTC_PUBLIC_URL" default:"ws://127.0.0.1:7880/rtc/v1"`
	Control        settings.Control
	AdvertiseIP    string         `env:"RTC_ADVERTISE_IP"`
	BrowserOrigins string         `env:"RTC_BROWSER_ORIGINS"`
	AdmissionURL   string         `env:"RTC_ADMISSION_URL"`
	AdmissionKey   string         `env:"RTC_ADMISSION_KEY" secret:"true"`
	SpeechURL      string         `env:"RTC_SPEECH_URL"`
	SpeechKey      string         `env:"RTC_SPEECH_KEY" secret:"true"`
	TrustedProxies []netip.Prefix `env:"RTC_TRUSTED_PROXIES"`
	// How long a stopping node waits for its rooms to empty, without taking new ones.
	DrainWait time.Duration `env:"RTC_DRAIN_WAIT" default:"0s"`
	UDPPort   *uint16       `env:"RTC_UDP_PORT"`
	UDPMin    *uint16       `env:"RTC_UDP_MIN"`
	UDPMax    *uint16       `env:"RTC_UDP_MAX"`
}

func (c rtcConfig) Validate() error {
	if err := veto.Field("PARLEY_RTC_DRAIN_WAIT", c.DrainWait, veto.Min[time.Duration](0)); err != nil {
		return err
	}
	if c.UDPPort != nil {
		if *c.UDPPort == 0 || c.UDPMin != nil || c.UDPMax != nil {
			return errors.New("PARLEY_RTC_UDP_PORT must be positive and cannot be combined with a UDP range")
		}
		return nil
	}
	if c.UDPMin == nil && c.UDPMax == nil {
		return nil
	}
	if c.UDPMin == nil || c.UDPMax == nil {
		return errors.New("PARLEY_RTC_UDP_MIN and PARLEY_RTC_UDP_MAX must be set together")
	}
	return veto.All(
		veto.Field("PARLEY_RTC_UDP_MIN", *c.UDPMin, veto.Min[uint16](1)),
		veto.Field("PARLEY_RTC_UDP_MAX", *c.UDPMax, veto.Min(*c.UDPMin)),
	)
}

func (c rtcConfig) network() rtc.NetworkConfig {
	n := rtc.NetworkConfig{AdvertiseIP: c.AdvertiseIP}
	if c.UDPPort != nil {
		n.UDPPort = *c.UDPPort
	}
	if c.UDPMin != nil && c.UDPMax != nil {
		n.UDPMin, n.UDPMax = *c.UDPMin, *c.UDPMax
	}
	return n
}

func loadConfig() (rtcConfig, error) {
	cfg, err := conf.Load[rtcConfig](settings.Env())
	if err != nil {
		// Numeric parse errors include the original input.
		if field, ok := errors.AsType[*conf.FieldError](err); ok && field.Source == "env" {
			if field.Path == "TrustedProxies" {
				return rtcConfig{}, errors.New("PARLEY_RTC_TRUSTED_PROXIES must list prefixes such as 10.0.0.0/8, separated by commas")
			}
			if field.Path == "DrainWait" {
				return rtcConfig{}, errors.New("PARLEY_RTC_DRAIN_WAIT must be a duration such as 30m")
			}
			return rtcConfig{}, errors.New("PARLEY_RTC_UDP_PORT, PARLEY_RTC_UDP_MIN and PARLEY_RTC_UDP_MAX must be ports between 1 and 65535")
		}
		return rtcConfig{}, err
	}
	return cfg, nil
}
