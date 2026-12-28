package rtc

import (
	"errors"
	"net"
	"net/netip"

	"github.com/pion/webrtc/v4"
)

// Match the Pion default and keep the managed reader and transport in sync.
const receiveMTU = 1500

// NetworkConfig optionally bounds ICE's UDP ports and advertises a
// port-preserving NAT address in addition to directly reachable host candidates.
type NetworkConfig struct {
	AdvertiseIP    string
	UDPMin, UDPMax uint16
	LoopbackOnly   bool // isolate local callers from host and VPN interfaces
}

func (c NetworkConfig) configure(s *webrtc.SettingEngine) error {
	s.SetReceiveMTU(receiveMTU)
	if c.UDPMin != 0 || c.UDPMax != 0 {
		if c.UDPMin == 0 || c.UDPMax < c.UDPMin {
			return errors.New("RTC UDP port range requires a positive minimum and a maximum at least as large")
		}
		if err := s.SetEphemeralUDPPortRange(c.UDPMin, c.UDPMax); err != nil {
			return err
		}
	}
	s.SetIncludeLoopbackCandidate(c.AdvertiseIP == "")
	if c.LoopbackOnly {
		if c.AdvertiseIP != "" {
			return errors.New("loopback-only ICE cannot advertise an external address")
		}
		s.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
		s.SetIPFilter(net.IP.IsLoopback)
	}
	if c.AdvertiseIP == "" {
		return nil
	}
	ip, err := netip.ParseAddr(c.AdvertiseIP)
	if err != nil || ip.Zone() != "" || !ip.Unmap().IsGlobalUnicast() {
		return errors.New("RTC advertised address must be a unicast IP literal")
	}
	ip = ip.Unmap()
	network := webrtc.NetworkTypeUDP4
	if ip.Is6() {
		network = webrtc.NetworkTypeUDP6
	}
	return s.SetICEAddressRewriteRules(webrtc.ICEAddressRewriteRule{
		External:        []string{ip.String()},
		AsCandidateType: webrtc.ICECandidateTypeSrflx,
		Mode:            webrtc.ICEAddressRewriteAppend,
		Networks:        []webrtc.NetworkType{network},
	})
}
