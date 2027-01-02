package rtc

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

var vp8 = webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000, RTCPFeedback: []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}}}

func sourceCodec(source string) webrtc.RTPCodecCapability {
	if source == "microphone" {
		return opus
	}
	return vp8
}

func permits(j media.Join, source string) bool {
	switch source {
	case "microphone":
		return j.Microphone
	case "camera":
		return j.Policy == media.PolicyVideo
	case "screen":
		return j.Policy == media.PolicyVideo && j.ScreenShare
	}
	return false
}

// Each transport carries exactly one source in one direction. Do not negotiate
// data channels or extra transceivers. Only an upstream video transport may
// negotiate two simulcast encodings, identified by the low and high RIDs.
func mediaLine(raw, source, direction string, allowLayers bool) (layered, ok bool) {
	if len(raw) > 60<<10 {
		return false, false
	}
	var s sdp.SessionDescription
	if s.Unmarshal([]byte(raw)) != nil || len(s.MediaDescriptions) != 1 {
		return false, false
	}
	m := s.MediaDescriptions[0]
	kind := "video"
	codec := "vp8/90000"
	if source == "microphone" {
		kind = "audio"
		codec = "opus/48000/2"
	}
	if m.MediaName.Media != kind || m.MediaName.Port.Value == 0 {
		return false, false
	}
	if _, ok := m.Attribute(direction); !ok {
		return false, false
	}
	encoding := false
	ridDirection := strings.TrimSuffix(direction, "only")
	rids := map[string]bool{}
	simulcast := false
	mid, streamID := false, false
	ssrcs := make(map[uint64]struct{})
	repair := make(map[uint64]uint64)
	type repairFlow struct {
		base uint64
		kind string
	}
	flows := make(map[repairFlow]bool)
	for _, a := range m.Attributes {
		switch a.Key {
		case "simulcast":
			if simulcast || a.Value != ridDirection+" low;high" {
				return false, false
			}
			simulcast = true
		case "rid":
			f := strings.Fields(a.Value)
			if len(f) != 2 || (f[0] != "low" && f[0] != "high") || f[1] != ridDirection || rids[f[0]] {
				return false, false
			}
			rids[f[0]] = true
		case "extmap":
			f := strings.Fields(a.Value)
			if len(f) >= 2 {
				mid = mid || f[1] == sdp.SDESMidURI
				streamID = streamID || f[1] == sdp.SDESRTPStreamIDURI
			}
		case "sendrecv", "inactive":
			return false, false
		case "ssrc-group":
			f := strings.Fields(a.Value)
			if len(f) != 3 || (f[0] != "FID" && f[0] != "FEC-FR") || len(repair) >= 4 {
				return false, false
			}
			base, aerr := strconv.ParseUint(f[1], 10, 32)
			aux, berr := strconv.ParseUint(f[2], 10, 32)
			flow := repairFlow{base, f[0]}
			if _, duplicate := repair[aux]; duplicate || flows[flow] || aerr != nil || berr != nil || base == aux {
				return false, false
			}
			flows[flow] = true
			ssrcs[base] = struct{}{}
			repair[aux] = base
		case "ssrc":
			id, _, _ := strings.Cut(a.Value, " ")
			v, err := strconv.ParseUint(id, 10, 32)
			if err != nil {
				return false, false
			}
			ssrcs[v] = struct{}{}
			if len(ssrcs) > 6 { // at most two primary streams with optional RTX and FEC
				return false, false
			}
		case "sendonly", "recvonly":
			if a.Key != direction {
				return false, false
			}
		case "rtpmap":
			v := strings.Fields(a.Value)
			if len(v) == 2 && slices.Contains(m.MediaName.Formats, v[0]) && strings.EqualFold(v[1], codec) {
				encoding = true
			}
		}
	}
	for aux, base := range repair {
		if _, chained := repair[base]; chained {
			return false, false
		}
		delete(ssrcs, aux)
	}
	if simulcast || len(rids) > 0 {
		return true, encoding && allowLayers && (source == "camera" || source == "screen") && simulcast && len(rids) == 2 && mid && streamID && len(ssrcs) <= 2
	}
	return false, encoding && len(ssrcs) <= 1 && len(repair) <= 2
}

func (n *Node) offer(p *managedPeer, m wireMessage) {
	select {
	case n.offers <- struct{}{}:
	default:
		p.emit(wireMessage{Type: "error", ID: m.ID, Reason: "busy"})
		return
	}
	release := func() { <-n.offers }
	n.mu.Lock()
	if p.offers >= 8 {
		n.mu.Unlock()
		release()
		p.emit(wireMessage{Type: "error", ID: m.ID, Reason: "busy"})
		return
	}
	var pub *mediaPipe
	var layer string
	source := m.Source
	valid := p.room.peers[p.grant.Identity] == p && p.pipes[m.ID] == nil && n.pipes < 4096
	if m.Type == "publish" {
		valid = valid && permits(p.grant, source) && m.Layer == ""
		for _, t := range p.pipes {
			if t.publisher == nil && t.source == source {
				valid = false
				break
			}
		}
	} else {
		pub = p.room.tracks[m.Track]
		valid = valid && pub != nil && pub.ready && pub.owner != p
		if pub != nil {
			source = pub.source
			var available bool
			layer, available = pub.subscriptionLayer(m.Layer)
			valid = valid && available
			for _, t := range p.pipes {
				if t.publisher == pub {
					valid = false
					break
				}
			}
		}
	}
	if !valid {
		n.mu.Unlock()
		release()
		p.emit(wireMessage{Type: "error", ID: m.ID, Reason: "unavailable"})
		return
	}
	t := &mediaPipe{id: m.ID, layer: layer, source: source, owner: p, publisher: pub, done: make(chan struct{}), setupDone: make(chan struct{})}
	if pub == nil {
		t.trackID = uuid.NewString()
	} else {
		out, err := webrtc.NewTrackLocalStaticRTP(sourceCodec(source), pub.trackID, pub.owner.sid)
		if err != nil {
			n.mu.Unlock()
			release()
			p.emit(wireMessage{Type: "error", ID: m.ID, Reason: "unavailable"})
			return
		}
		t.output = out
		// Buffer bursts from packetized video frames without blocking other
		// subscribers. Audio keeps a shorter queue to bound playout delay.
		depth := 24
		if source != "microphone" {
			depth = 96
		}
		if m.LayerSwitch && pub.layered && layer != "" {
			t.switching = newSubscriptionSwitch(layer, depth)
		} else {
			t.packets = make(chan *rtp.Packet, depth)
		}
		t.writerDone = make(chan struct{})
		pub.subs.Add(1)
		if t.switching == nil {
			go n.writeSubscription(t)
		} else {
			go n.writeSwitchingSubscription(t)
		}
		pub.changeListener(t, true)
	}
	p.pipes[t.id] = t
	p.offers++
	n.pipes++
	n.mu.Unlock()
	p.workers.Go(func() {
		defer func() {
			n.mu.Lock()
			p.offers--
			n.mu.Unlock()
			release()
		}()
		ok := n.negotiate(t, m.SDP)
		close(t.setupDone)
		if !ok {
			n.fail(t, "negotiation_failed")
		}
	})
}
func (n *Node) fail(t *mediaPipe, reason string) {
	n.mu.Lock()
	var c retirement
	if !t.stopped.Load() {
		t.owner.emit(wireMessage{Type: "error", ID: t.id, Reason: reason})
		n.dropLocked(t, &c)
	}
	n.mu.Unlock()
	c.finish(n, "")
}
func (n *Node) negotiate(t *mediaPipe, raw string) bool {
	up := t.publisher == nil
	direction := "recvonly"
	if up {
		direction = "sendonly"
	}
	layered, valid := mediaLine(raw, t.source, direction, up)
	if t.stopped.Load() || !valid {
		return false
	}
	limit := newStreamLimit(up, func() { n.fail(t, "transport_failed") })
	limit.levels = up && t.source == "microphone" && n.speech != nil
	pc, err := n.connect(limit)
	if err != nil {
		return false
	}
	n.mu.Lock()
	if t.stopped.Load() {
		n.mu.Unlock()
		_ = pc.Close()
		return false
	}
	t.pc = pc
	t.layered = layered
	n.mu.Unlock()
	pc.OnConnectionStateChange(func(_ webrtc.PeerConnectionState) {
		// Pion dispatches callbacks concurrently. Read the latest state while
		// applying the transition so a delayed event cannot undo a later one.
		n.mu.Lock()
		state := pc.ConnectionState()
		connected := state == webrtc.PeerConnectionStateConnected
		wasConnected := t.connected.Swap(connected)
		if connected && t.timer != nil {
			t.timer.Stop()
			t.timer = nil
		}
		n.mu.Unlock()
		if state == webrtc.PeerConnectionStateFailed {
			n.fail(t, "transport_failed")
		} else if connected && !wasConnected && !up {
			n.subscriptionPLI(t)
		}
	})
	if up {
		pc.OnTrack(func(in *webrtc.TrackRemote, r *webrtc.RTPReceiver) { n.forward(t, in, audioLevelID(r)) })
	} else {
		// SetRemoteDescription matches this transceiver to the offered receive-only
		// media line, without introducing an additional transceiver.
		var output webrtc.TrackLocal = t.output
		if n.traceVideo != nil && t.source != "microphone" {
			output = n.traceVideo(SubscriptionTrace{ID: t.id, TrackID: t.publisher.trackID, Subscriber: t.owner.grant.Identity, Source: t.source, Layer: t.traceLayer}, output)
		}
		tr, err := pc.AddTransceiverFromTrack(output, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
		if err != nil {
			return false
		}
		sender := tr.Sender()
		go func() {
			for {
				packets, _, e := sender.ReadRTCP()
				if e != nil {
					return
				}
				for _, packet := range packets {
					switch packet.(type) {
					case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
						n.subscriptionPLI(t)
					}
				}
			}
		}()
	}
	if err = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: raw}); err != nil {
		return false
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return false
	}
	done := webrtc.GatheringCompletePromise(pc)
	if pc.SetLocalDescription(answer) != nil {
		return false
	}
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		return false
	case <-t.done:
		return false
	}
	local := pc.LocalDescription()
	answerDirection := "sendonly"
	if up {
		answerDirection = "recvonly"
	}
	if local == nil {
		return false
	}
	answerLayered, valid := mediaLine(local.SDP, t.source, answerDirection, up)
	if !valid || answerLayered != layered {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if t.stopped.Load() {
		return false
	}
	t.owner.emit(wireMessage{Type: "answer", ID: t.id, SDP: local.SDP, Layer: t.layer, LayerSwitch: t.switching != nil})
	if !t.connected.Load() && pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
		t.timer = time.AfterFunc(20*time.Second, func() {
			n.mu.Lock()
			var c retirement
			if !t.stopped.Load() && t.timer != nil && pc.ConnectionState() != webrtc.PeerConnectionStateConnected {
				t.owner.emit(wireMessage{Type: "error", ID: t.id, Reason: "connect_timeout"})
				n.dropLocked(t, &c)
			}
			n.mu.Unlock()
			c.finish(n, "")
		})
	}
	return true
}
func (n *Node) forward(t *mediaPipe, in *webrtc.TrackRemote, level uint8) {
	if !strings.EqualFold(in.Codec().MimeType, sourceCodec(t.source).MimeType) {
		go n.fail(t, "unsupported_codec")
		return
	}
	n.mu.Lock()
	if t.stopped.Load() {
		n.mu.Unlock()
		return
	}
	layer := in.RID()
	if !t.registerEncoding(layer, in.SSRC()) {
		n.mu.Unlock()
		go n.fail(t, "unexpected_track")
		return
	}
	t.owner.room.tracks[t.trackID] = t
	t.level = level
	n.recordLocked(t)
	t.owner.room.notify()
	n.mu.Unlock()
	var raw [receiveMTU]byte
	var pkt rtp.Packet
	for {
		nr, _, err := in.Read(raw[:])
		if err != nil || pkt.Unmarshal(raw[:nr]) != nil {
			break
		}
		if t.stopped.Load() {
			return
		}
		t.relayPacket(&pkt, layer)
		if tap := t.tap.Load(); tap != nil {
			tap.push(&pkt, time.Now())
		}
	}
	go n.fail(t, "source_ended")
}

func (t *mediaPipe) relayPacket(in *rtp.Packet, layer string) {
	subs := t.listeners.Load()
	if subs == nil {
		return
	}
	var pkt *rtp.Packet
	for _, sub := range *subs {
		var route *layerRoute
		if sw := sub.switching; sw != nil {
			route = sw.route.Load()
			if layer != route.current && layer != route.target {
				continue
			}
		} else if sub.layer != layer {
			continue
		}
		if sub.stopped.Load() || !sub.connected.Load() {
			continue
		}
		if pkt == nil {
			// The next read reuses the input. Queued writes share one immutable
			// copy of the payload and never retain inbound header extensions.
			out := *in
			out.Extension = false
			out.Extensions = nil
			out.CSRC = nil
			out.Payload = slices.Clone(in.Payload)
			pkt = &out
		}
		if route != nil {
			select {
			case sub.switching.packets <- layerPacket{layer, pkt, route}:
			default:
			}
			continue
		}
		select {
		case sub.packets <- pkt:
		default: // Drop for this subscriber only instead of blocking the room.
			if t.source == "microphone" {
				// Resume with recent speech. Only one reader produces packets
				// for each microphone, and its queues are always buffered.
				select {
				case <-sub.packets:
				default:
				}
				sub.packets <- pkt
			}
		}
	}
}

func (n *Node) writeSubscription(t *mediaPipe) {
	defer close(t.writerDone)
	for {
		select {
		case <-t.done:
			return
		case pkt := <-t.packets:
			if t.stopped.Load() || t.publisher.stopped.Load() {
				return
			}
			if t.connected.Load() && t.output.WriteRTP(pkt) != nil {
				go n.fail(t, "transport_failed")
				return
			}
		}
	}
}

// These encoding operations run under Node.mu. Never trust the SDP alone to
// announce a layer: register it only once Pion has identified actual RTP.
func (t *mediaPipe) registerEncoding(rid string, ssrc webrtc.SSRC) bool {
	if (t.layered && rid != "low" && rid != "high") || (!t.layered && rid != "") {
		return false
	}
	for id, enc := range t.encodings {
		if id == rid || enc.ssrc == ssrc {
			return false
		}
	}
	if t.encodings == nil {
		t.encodings = make(map[string]*receivedEncoding)
	}
	t.encodings[rid] = &receivedEncoding{ssrc: ssrc}
	t.ready = true
	return true
}

func (t *mediaPipe) availableLayers() []string {
	if !t.layered {
		return nil
	}
	var layers []string
	for _, rid := range []string{"low", "high"} {
		if t.encodings[rid] != nil {
			layers = append(layers, rid)
		}
	}
	return layers
}

func (t *mediaPipe) subscriptionLayer(rid string) (string, bool) {
	if t.layered && rid == "" {
		// Chromium may suppress the high encoding indefinitely. A legacy
		// subscriber still receives media, staying on its chosen SSRC even
		// if high becomes available after negotiation.
		rid = "low"
		if t.encodings["high"] != nil {
			rid = "high"
		}
	}
	return rid, t.encodings[rid] != nil
}

const keyframeInterval = 200 * time.Millisecond

func (n *Node) keyframe(t *mediaPipe, layer string) {
	n.mu.Lock()
	enc := t.encodings[layer]
	if enc == nil || t.stopped.Load() || t.source == "microphone" || enc.pendingPLI != nil {
		n.mu.Unlock()
		return
	}
	pc := t.pc
	now := time.Now()
	if delay := keyframeInterval - now.Sub(enc.lastPLI); delay > 0 {
		// A late join or a damaged keyframe can require another one in the
		// same interval. Coalesce all such requests into one per encoding.
		enc.pendingPLI = time.AfterFunc(delay, func() {
			n.mu.Lock()
			enc.pendingPLI = nil
			if t.stopped.Load() {
				n.mu.Unlock()
				return
			}
			enc.lastPLI = time.Now()
			n.mu.Unlock()
			sendPLI(pc, enc.ssrc)
		})
		n.mu.Unlock()
		return
	}
	enc.lastPLI = now
	n.mu.Unlock()
	sendPLI(pc, enc.ssrc)
}

func sendPLI(pc *webrtc.PeerConnection, ssrc webrtc.SSRC) {
	_ = pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(ssrc)}})
}
