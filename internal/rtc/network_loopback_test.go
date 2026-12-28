package rtc

import (
	"net"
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
	pc, err := n.api.NewPeerConnection(webrtc.Configuration{})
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
