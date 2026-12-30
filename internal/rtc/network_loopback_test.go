package rtc

import (
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

func TestLoopbackOnlyGathersLocalUDP(t *testing.T) {
	const url = "ws://127.0.0.1" + ManagedSignalPath
	key := strings.Repeat("x", 32)
	if _, err := NewWithNetwork(url, key, NetworkConfig{LoopbackOnly: true, AdvertiseIP: "192.0.2.1"}); err == nil {
		t.Fatal("loopback mode accepted external ICE advertisement")
	}
	n, err := NewWithNetwork(url, key, NetworkConfig{LoopbackOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	pc, err := n.newPeerConnection(true, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err = pc.CreateDataChannel("probe", nil); err != nil {
		t.Fatal(err)
	}
	var gathered []webrtc.ICECandidate
	complete := make(chan struct{})
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			close(complete)
			return
		}
		gathered = append(gathered, *c)
	})
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-complete:
	case <-time.After(5 * time.Second):
		t.Fatal("ICE candidate gathering timed out")
	}
	if len(gathered) == 0 {
		t.Fatal("no usable candidates")
	}
	for _, c := range gathered {
		ip := net.ParseIP(c.Address)
		if ip.To4() == nil || !ip.IsLoopback() || c.Protocol != webrtc.ICEProtocolUDP || c.Typ != webrtc.ICECandidateTypeHost {
			t.Fatalf("unexpected ICE candidate: %+v", c)
		}
	}
}

func TestSharedPortLifecycle(t *testing.T) {
	addr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
	reserve, err := net.ListenUDP("udp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	cfg := NetworkConfig{LoopbackOnly: true, UDPPort: uint16(reserve.LocalAddr().(*net.UDPAddr).Port)}
	reserve.Close()
	open := func() (*Node, error) {
		return NewWithNetwork("ws://localhost"+ManagedSignalPath, strings.Repeat("x", 32), cfg)
	}
	n, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer n.Shutdown(t.Context())
	if other, err := open(); err == nil {
		other.Shutdown(t.Context())
		t.Fatal("occupied shared port accepted")
	}
	for range 2 {
		count := 0
		for line := range strings.SplitSeq(sharedSDP(t, func() (*webrtc.PeerConnection, error) { return n.newPeerConnection(true, func() {}) }), "\n") {
			if strings.HasPrefix(line, "a=candidate:") {
				fields := strings.Fields(line)
				if fields[4] != "127.0.0.1" || fields[5] != strconv.Itoa(int(cfg.UDPPort)) {
					t.Fatal(line)
				}
				count++
			}
		}
		if count == 0 {
			t.Fatal("missing shared candidates")
		}
	}
	if err = n.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	next, err := open()
	if err != nil {
		t.Fatal(err)
	}
	next.Shutdown(t.Context())
}

func sharedSDP(t *testing.T, connect func() (*webrtc.PeerConnection, error)) string {
	t.Helper()
	pc, err := connect()
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	if _, err = pc.CreateDataChannel("probe", nil); err != nil {
		t.Fatal(err)
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	done := webrtc.GatheringCompletePromise(pc)
	if err = pc.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("gather timeout")
	}

	return pc.LocalDescription().SDP
}

func TestSharedPortAdvertisedIP(t *testing.T) {
	mux, err := (NetworkConfig{LoopbackOnly: true}).listenMux()
	if err != nil {
		t.Fatal(err)
	}
	defer mux.Close()
	port := mux.GetListenAddresses()[0].(*net.UDPAddr).Port
	cfg := NetworkConfig{UDPPort: uint16(port), AdvertiseIP: "192.0.2.1"}
	var settings webrtc.SettingEngine
	if err = cfg.configure(&settings); err != nil {
		t.Fatal(err)
	}
	settings.SetICEUDPMux(mux)
	sdp := sharedSDP(t, func() (*webrtc.PeerConnection, error) {
		return webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
	})
	seen := map[string]bool{}
	for line := range strings.SplitSeq(sdp, "\n") {
		if strings.HasPrefix(line, "a=candidate:") {
			fields := strings.Fields(line)
			if fields[5] != strconv.Itoa(port) {
				t.Fatal(line)
			}
			seen[fields[4]] = true
		}
	}
	if !seen[cfg.AdvertiseIP] || !seen["127.0.0.1"] {
		t.Fatalf("missing public or local address: %v", seen)
	}
}
