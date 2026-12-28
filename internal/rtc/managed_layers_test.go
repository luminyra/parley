package rtc

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

func layerSDP(kind, direction string) string {
	codec := "VP8/90000"
	if kind == "audio" {
		codec = "opus/48000/2"
	}
	return "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\nm=" + kind + " 9 UDP/TLS/RTP/SAVPF 96\r\na=mid:0\r\na=" + direction + "\r\na=rtpmap:96 " + codec + "\r\n"
}

func layerAttrs(direction string) string {
	return "a=extmap:1 " + sdp.SDESMidURI + "\r\na=extmap:2 " + sdp.SDESRTPStreamIDURI + "\r\na=rid:low " + direction + "\r\na=rid:high " + direction + "\r\na=simulcast:" + direction + " low;high\r\n"
}

func TestManagedMediaLineLayers(t *testing.T) {
	for _, source := range []string{"camera", "screen"} {
		for _, dir := range []string{"sendonly", "recvonly"} {
			single := layerSDP("video", dir)
			dual := single + layerAttrs(strings.TrimSuffix(dir, "only"))
			for _, up := range []bool{true, false} {
				if layered, ok := mediaLine(single, source, dir, up); !ok || layered {
					t.Errorf("single %s %s %t = (%t,%t)", source, dir, up, layered, ok)
				}
				if layered, ok := mediaLine(dual, source, dir, up); ok != up || (ok && !layered) {
					t.Errorf("dual %s %s %t = (%t,%t)", source, dir, up, layered, ok)
				}
			}
		}
	}
	single := layerSDP("video", "sendonly")
	dual := single + layerAttrs("send")
	pair := "a=ssrc:10 cname:x\r\na=ssrc:20 cname:x\r\na=ssrc-group:FID 10 20\r\n"
	if _, ok := mediaLine(single+pair, "screen", "sendonly", true); !ok {
		t.Fatal("rejected single track with RTX")
	}
	if _, ok := mediaLine(dual+pair+strings.ReplaceAll(strings.ReplaceAll(pair, "10", "11"), "20", "21"), "screen", "sendonly", true); !ok {
		t.Fatal("rejected two primary SSRCs with RTX")
	}
	for name, raw := range map[string]string{
		"opposite direction":    strings.Replace(dual, "a=sendonly", "a=recvonly", 1),
		"conflicting direction": dual + "a=recvonly\r\n",
		"wrong rid direction":   strings.Replace(dual, "high send", "high recv", 1),
		"opposite simulcast":    strings.Replace(dual, "simulcast:send", "simulcast:recv", 1),
		"duplicate RID":         dual + "a=rid:low send\r\n",
		"unknown RID":           strings.ReplaceAll(dual, "high", "middle"),
		"missing RID":           strings.Replace(dual, "a=rid:low send\r\n", "", 1),
		"missing simulcast":     strings.Replace(dual, "a=simulcast:send low;high\r\n", "", 1),
		"missing extension":     strings.Replace(dual, sdp.SDESMidURI, "urn:test:unknown", 1),
		"missing stream ID":     strings.Replace(dual, sdp.SDESRTPStreamIDURI, "urn:test:unknown", 1),
		"undeclared primary":    single + pair + "a=ssrc:11 cname:x\r\n",
		"extra primary":         dual + "a=ssrc:1 cname:x\r\na=ssrc:2 cname:x\r\na=ssrc:3 cname:x\r\n",
		"invalid primary":       dual + "a=ssrc:no cname:x\r\n",
		"conflicting repair":    dual + pair + "a=ssrc-group:FID 11 20\r\n",
		"chained repair":        dual + pair + "a=ssrc-group:FID 20 21\r\n",
		"repeated RTX":          dual + pair + "a=ssrc-group:FID 10 21\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, ok := mediaLine(raw, "camera", "sendonly", true); ok {
				t.Fatal("accepted invalid media line")
			}
		})
	}
	if _, ok := mediaLine(layerSDP("audio", "sendonly")+layerAttrs("send"), "microphone", "sendonly", true); ok {
		t.Fatal("accepted simulcast microphone")
	}
}

func TestManagedLayerAvailabilityAndDefault(t *testing.T) {
	for _, first := range []string{"low", "high"} {
		t.Run(first+" first", func(t *testing.T) {
			pub := &mediaPipe{layered: true, source: "screen"}
			if _, ok := pub.subscriptionLayer(""); ok {
				t.Fatal("subscribed before RTP")
			}
			if pub.registerEncoding("", 1) || pub.registerEncoding("other", 1) || !pub.registerEncoding(first, 10) || !pub.ready || !slices.Equal(pub.availableLayers(), []string{first}) {
				t.Fatal("first packet must announce only its actual layer")
			}
			oldLayer, ok := pub.subscriptionLayer("")
			if !ok || oldLayer != first {
				t.Fatalf("default before second layer = %q, %t", oldLayer, ok)
			}
			second := "high"
			if first == "high" {
				second = "low"
			}
			if _, ok = pub.subscriptionLayer(second); ok {
				t.Fatal("subscribed to unseen layer")
			}
			if pub.registerEncoding(first, 11) || pub.registerEncoding(second, 10) || !pub.registerEncoding(second, 11) {
				t.Fatal("duplicate RID/SSRC handling failed")
			}
			if !slices.Equal(pub.availableLayers(), []string{"low", "high"}) {
				t.Fatal("incorrect advertised order")
			}
			if got, ok := pub.subscriptionLayer(""); !ok || got != "high" {
				t.Fatalf("default after second layer = %q, %t", got, ok)
			}
			for _, rid := range []string{"low", "high"} {
				if got, ok := pub.subscriptionLayer(rid); !ok || got != rid {
					t.Fatalf("explicit %q = %q, %t", rid, got, ok)
				}
			}
			if _, ok := pub.subscriptionLayer("middle"); ok {
				t.Fatal("accepted unknown RID")
			}
			// The first subscriber stays on its original SSRC, even when high starts.
			sub := &mediaPipe{layer: oldLayer, packets: make(chan *rtp.Packet, 2)}
			sub.connected.Store(true)
			pub.changeListener(sub, true)
			pub.relayPacket(&rtp.Packet{Header: rtp.Header{SSRC: 10}}, first)
			pub.relayPacket(&rtp.Packet{Header: rtp.Header{SSRC: 11}}, second)
			if len(sub.packets) != 1 || (<-sub.packets).SSRC != 10 {
				t.Fatal("existing subscriber changed SSRC")
			}
		})
	}
	single := &mediaPipe{source: "camera"}
	if single.registerEncoding("high", 2) || !single.registerEncoding("", 1) || single.registerEncoding("", 2) || single.availableLayers() != nil {
		t.Fatal("single-layer registration failed")
	}
	if rid, ok := single.subscriptionLayer(""); !ok || rid != "" {
		t.Fatal("legacy default failed")
	}
	if _, ok := single.subscriptionLayer("low"); ok {
		t.Fatal("accepted RID for unlayered stream")
	}
}

func TestManagedLayerPLI(t *testing.T) {
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	synctest.Test(t, func(t *testing.T) {
		n := &Node{}
		p := &mediaPipe{layered: true, source: "camera", pc: pc}
		p.registerEncoding("low", 10)
		p.registerEncoding("high", 20)
		encoding := func(rid string) receivedEncoding {
			n.mu.Lock()
			defer n.mu.Unlock()
			return *p.encodings[rid]
		}
		start := time.Now()
		n.keyframe(p, "unknown")
		n.keyframe(p, "low")
		n.keyframe(p, "high")
		if !encoding("low").lastPLI.Equal(start) || !encoding("high").lastPLI.Equal(start) {
			t.Fatal("first PLI was delayed")
		}
		time.Sleep(10 * time.Millisecond)
		n.keyframe(p, "low")
		pending := encoding("low").pendingPLI
		for range 100 {
			n.keyframe(p, "low")
		}
		if pending == nil || encoding("low").pendingPLI != pending || encoding("high").pendingPLI != nil {
			t.Fatal("requests did not coalesce per RID")
		}
		time.Sleep(keyframeInterval - 11*time.Millisecond)
		synctest.Wait()
		if !encoding("low").lastPLI.Equal(start) {
			t.Fatal("sent a PLI before interval elapsed")
		}
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if !encoding("low").lastPLI.Equal(time.Now()) || !encoding("high").lastPLI.Equal(start) || encoding("low").pendingPLI != nil {
			t.Fatal("lost the deferred request or sent to the wrong layer")
		}
		last := encoding("low").lastPLI
		n.keyframe(p, "low")
		p.stopped.Store(true)
		time.Sleep(time.Second)
		synctest.Wait()
		if !encoding("low").lastPLI.Equal(last) {
			t.Fatal("sent pending PLI for a stopped publisher")
		}
		n.keyframe(p, "high")
		p.stopped.Store(false)
		p.source = "microphone"
		n.keyframe(p, "high")
		if !encoding("high").lastPLI.Equal(start) || encoding("high").pendingPLI != nil {
			t.Fatal("unexpected request for inactive source or audio")
		}
	})
}

func TestConcurrentManagedLayerRouting(t *testing.T) {
	const packets = 40
	pub := &mediaPipe{source: "camera"}
	var subs []*mediaPipe
	var wg sync.WaitGroup
	for _, rid := range []string{"high", "low"} {
		sub := &mediaPipe{layer: rid, packets: make(chan *rtp.Packet, packets)}
		sub.connected.Store(true)
		pub.changeListener(sub, true)
		subs = append(subs, sub)
	}
	for i, sub := range subs {
		wg.Go(func() {
			for seq := range packets {
				pub.relayPacket(&rtp.Packet{Header: rtp.Header{SSRC: uint32(i + 1), SequenceNumber: uint16(seq)}, Payload: []byte(sub.layer)}, sub.layer)
			}
		})
	}
	wg.Wait()
	for i, sub := range subs {
		if len(sub.packets) != packets {
			t.Fatalf("%s count %d", sub.layer, len(sub.packets))
		}
		for seq := range packets {
			p := <-sub.packets
			if p.SSRC != uint32(i+1) || p.SequenceNumber != uint16(seq) || string(p.Payload) != sub.layer {
				t.Fatalf("%s received wrong stream", sub.layer)
			}
		}
	}
}
