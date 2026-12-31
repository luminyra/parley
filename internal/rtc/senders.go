package rtc

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/packetio"
	"github.com/pion/transport/v5/stdnet"
	"github.com/pion/webrtc/v4"
)

const (
	// maxRTCPSenders is far more than a client uses: it sends RTCP from the SSRCs of
	// its own streams, and one more when it only receives.
	maxRTCPSenders = 32

	// maxAddresses covers the candidates of a client with many interfaces and the
	// new ports that NATs give it over a long meeting. ICE keeps a candidate for
	// each of them until the connection closes.
	maxAddresses = 256

	// maxQueuedPackets holds the burst of a large keyframe.
	maxQueuedPackets = 512

	// maxChecks is how many STUN packets a second ICE gets to see from the peer of
	// a connection, and again from addresses it does not know yet. Browsers send a
	// check every 20 to 50 ms while they connect and fewer later. ICE computes an
	// HMAC for each packet and answers it, so without a limit a flood keeps a CPU
	// busy. It is far above what a client needs, because the limit comes before
	// authentication: whoever forges packets has to send many times as much to
	// crowd out the client's own checks.
	maxChecks = 2000
)

// packetFilter limits what the peer of one connection makes Pion keep. It sees
// packets before they are authenticated, so it only trusts addresses that ICE has
// sent to: ICE answers a new one once it has proved to know the password. What
// strangers send cannot use up the limits.
type packetFilter struct {
	mu        sync.Mutex
	addresses map[netip.AddrPort]struct{}
	// SRTCP keeps a replay window for every sender until the connection closes,
	// whether or not the packet belongs to a stream.
	senders map[uint32]struct{}
	// STUN of the peer's addresses, and of those that ICE has not sent to.
	checks, newChecks perSecond
}

// perSecond counts events, up to a limit in each second.
type perSecond struct {
	since time.Time
	count int
}

func (s *perSecond) allow(now time.Time, limit int) bool {
	if now.Sub(s.since) >= time.Second {
		*s = perSecond{since: now}
	}
	s.count++
	return s.count <= limit
}

func addressKey(a netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(a.Addr().Unmap().WithZone(""), a.Port())
}

func (f *packetFilter) sendingTo(to netip.AddrPort) {
	to = addressKey(to)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.addresses == nil {
		f.addresses = make(map[netip.AddrPort]struct{})
	}
	f.addresses[to] = struct{}{}
}

// admits reports whether a packet may pass. RFC 7983 tells STUN from the rest by
// the first byte, and RFC 5761 tells RTCP from RTP by the second. The first 8
// bytes of SRTCP are not encrypted.
func (f *packetFilter) admits(p []byte, from netip.AddrPort) bool {
	if len(p) == 0 {
		return false
	}
	from = addressKey(from)
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.addresses[from]; !ok {
		// Media only follows a completed check, so this has to be a new one.
		return p[0] <= 3 && len(f.addresses) < maxAddresses && f.newChecks.allow(time.Now(), maxChecks)
	}
	if p[0] <= 3 {
		return f.checks.allow(time.Now(), maxChecks)
	}
	if len(p) < 8 || p[0]>>6 != 2 || p[1] < 192 || p[1] > 223 {
		return true
	}
	ssrc := binary.BigEndian.Uint32(p[4:])
	if _, ok := f.senders[ssrc]; ok {
		return true
	}
	if len(f.senders) >= maxRTCPSenders {
		return false
	}
	if f.senders == nil {
		f.senders = make(map[uint32]struct{})
	}
	f.senders[ssrc] = struct{}{}
	return true
}

// configure has ICE read through the filter: from the shared port of mux, or from
// sockets of the connection's own without one.
func (f *packetFilter) configure(settings *webrtc.SettingEngine, mux ice.UDPMux) error {
	if mux != nil {
		settings.SetICEUDPMux(filteredMux{mux, f})
		return nil
	}
	std, err := stdnet.NewNet()
	if err != nil {
		return err
	}
	settings.SetNet(filteredNet{std, f})
	return nil
}

type filteredNet struct {
	transport.Net
	filter *packetFilter
}

func (n filteredNet) ListenUDP(network string, addr *net.UDPAddr) (transport.UDPConn, error) {
	conn, err := n.Net.ListenUDP(network, addr)
	// Pion's mDNS needs the plain socket of its multicast group.
	if udp, ok := conn.(*net.UDPConn); err == nil && ok && (addr == nil || !addr.IP.IsMulticast()) {
		return filteredUDP{udp, n.filter}, nil
	}
	return conn, err
}

// filteredUDP offers ice.AddrPortReaderWriter, as Pion does for a plain socket.
// ICE then uses nothing else to read and write.
type filteredUDP struct {
	*net.UDPConn
	filter *packetFilter
}

func (c filteredUDP) ReadFromAddrPort(b []byte) (int, netip.AddrPort, error) {
	for {
		if n, addr, err := c.ReadFromUDPAddrPort(b); err != nil || c.filter.admits(b[:n], addr) {
			return n, addr, err
		}
	}
}

func (c filteredUDP) WriteToAddrPort(b []byte, addr netip.AddrPort) (int, error) {
	c.filter.sendingTo(addr)
	return c.WriteToUDPAddrPort(b, addr)
}

type filteredMux struct {
	ice.UDPMux
	filter *packetFilter
}

func (m filteredMux) GetConn(ufrag string, addr net.Addr) (net.PacketConn, error) {
	conn, err := m.UDPMux.GetConn(ufrag, addr)
	if err != nil {
		return nil, err
	}
	fast, ok := conn.(ice.AddrPortReaderWriter)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("shared RTC port reads no address ports")
	}
	c := filteredConn{conn, fast, m.filter, packetio.NewBuffer()}
	c.queue.SetLimitCount(maxQueuedPackets)
	c.queue.SetLimitSize(mediaBuffer)
	go c.receive()
	return c, nil
}

// filteredConn is a connection's part of the shared port. Pion queues any number
// of packets for it, in 8 KiB each, and ICE can be slower than a peer that floods
// it. So they move at once to a queue that drops what does not fit.
type filteredConn struct {
	net.PacketConn
	fast   ice.AddrPortReaderWriter
	filter *packetFilter
	queue  *packetio.Buffer // each packet with its source as the only attribute
}

// receive runs until ICE closes the connection.
func (c filteredConn) receive() {
	defer c.queue.Close()
	var b [receiveMTU]byte
	for {
		n, addr, err := c.fast.ReadFromAddrPort(b[:])
		if errors.Is(err, io.ErrShortBuffer) {
			continue // Larger than the media transport takes.
		}
		if err != nil {
			return
		}
		if c.filter.admits(b[:n], addr) {
			_, _ = c.queue.Write(b[:n], packetio.Attributes{{Value: addr}})
		}
	}
}

func (c filteredConn) ReadFromAddrPort(b []byte) (int, netip.AddrPort, error) {
	n, source, err := c.queue.Read(b, nil)
	if err != nil {
		return n, netip.AddrPort{}, err
	}
	return n, source[0].Value.(netip.AddrPort), nil
}

func (c filteredConn) WriteToAddrPort(b []byte, addr netip.AddrPort) (int, error) {
	c.filter.sendingTo(addr)
	return c.fast.WriteToAddrPort(b, addr)
}
