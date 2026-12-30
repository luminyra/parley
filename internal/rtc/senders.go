package rtc

import (
	"encoding/binary"
	"net"
	"net/netip"
	"sync"

	"github.com/pion/ice/v4"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
)

// maxRTCPSenders is far more than a client uses: it sends RTCP from the SSRCs of
// its own streams, and one more when it only receives.
const maxRTCPSenders = 32

// rtcpSenders limits the SSRCs that one connection receives RTCP from. SRTCP keeps
// a replay window for each of them until the connection closes, whether or not the
// packet belongs to a stream. Packets are counted as they arrive, before they are
// authenticated, so further senders are only ignored.
type rtcpSenders struct {
	mu   sync.Mutex
	seen map[uint32]struct{}
}

// admits reports whether a packet may pass. The first 8 bytes of SRTCP are not
// encrypted, and RFC 5761 tells it from RTP.
func (s *rtcpSenders) admits(p []byte) bool {
	if len(p) < 8 || p[0]>>6 != 2 || p[1] < 192 || p[1] > 223 {
		return true
	}
	ssrc := binary.BigEndian.Uint32(p[4:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.seen[ssrc]; ok {
		return true
	}
	if len(s.seen) >= maxRTCPSenders {
		return false
	}
	if s.seen == nil {
		s.seen = make(map[uint32]struct{})
	}
	s.seen[ssrc] = struct{}{}
	return true
}

// configure has ICE read through the filter: from the shared port of mux, or from
// sockets of the connection's own without one.
func (s *rtcpSenders) configure(settings *webrtc.SettingEngine, mux ice.UDPMux) error {
	if mux != nil {
		settings.SetICEUDPMux(filteredMux{mux, s})
		return nil
	}
	std, err := stdnet.NewNet()
	if err != nil {
		return err
	}
	settings.SetNet(filteredNet{std, s})
	return nil
}

type filteredNet struct {
	transport.Net
	senders *rtcpSenders
}

func (n filteredNet) ListenUDP(network string, addr *net.UDPAddr) (transport.UDPConn, error) {
	conn, err := n.Net.ListenUDP(network, addr)
	// Pion's mDNS needs the plain socket of its multicast group.
	if udp, ok := conn.(*net.UDPConn); err == nil && ok && (addr == nil || !addr.IP.IsMulticast()) {
		return filteredUDP{udp, n.senders}, nil
	}
	return conn, err
}

// filteredUDP offers ice.AddrPortReaderWriter, as Pion does for a plain socket.
type filteredUDP struct {
	*net.UDPConn
	senders *rtcpSenders
}

func (c filteredUDP) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		if n, addr, err := c.UDPConn.ReadFrom(b); err != nil || c.senders.admits(b[:n]) {
			return n, addr, err
		}
	}
}

func (c filteredUDP) ReadFromAddrPort(b []byte) (int, netip.AddrPort, error) {
	for {
		if n, addr, err := c.ReadFromUDPAddrPort(b); err != nil || c.senders.admits(b[:n]) {
			return n, addr, err
		}
	}
}

func (c filteredUDP) WriteToAddrPort(b []byte, addr netip.AddrPort) (int, error) {
	return c.WriteToUDPAddrPort(b, addr)
}

type filteredMux struct {
	ice.UDPMux
	senders *rtcpSenders
}

func (m filteredMux) GetConn(ufrag string, addr net.Addr) (net.PacketConn, error) {
	conn, err := m.UDPMux.GetConn(ufrag, addr)
	if err != nil {
		return nil, err
	}
	filtered := filteredPacketConn{conn, m.senders}
	if fast, ok := conn.(ice.AddrPortReaderWriter); ok {
		return filteredAddrPortConn{filtered, fast}, nil
	}
	return filtered, nil
}

type filteredPacketConn struct {
	net.PacketConn
	senders *rtcpSenders
}

func (c filteredPacketConn) ReadFrom(b []byte) (int, net.Addr, error) {
	for {
		if n, addr, err := c.PacketConn.ReadFrom(b); err != nil || c.senders.admits(b[:n]) {
			return n, addr, err
		}
	}
}

type filteredAddrPortConn struct {
	filteredPacketConn
	fast ice.AddrPortReaderWriter
}

func (c filteredAddrPortConn) ReadFromAddrPort(b []byte) (int, netip.AddrPort, error) {
	for {
		if n, addr, err := c.fast.ReadFromAddrPort(b); err != nil || c.senders.admits(b[:n]) {
			return n, addr, err
		}
	}
}

func (c filteredAddrPortConn) WriteToAddrPort(b []byte, addr netip.AddrPort) (int, error) {
	return c.fast.WriteToAddrPort(b, addr)
}
