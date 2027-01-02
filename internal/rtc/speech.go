package rtc

import (
	"context"
	"errors"

	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
)

// SetSpeech configures where the node delivers what is said in managed rooms
// whose application asks for it. Without an address the node records nothing.
// Configure it before starting either listener.
func (n *Node) SetSpeech(endpoint, key string) error {
	if endpoint == "" && key == "" {
		n.speech = nil
		return nil
	}
	if !validCallback(endpoint, key) {
		return errors.New("invalid speech URL or key")
	}
	c := newSpeechCapture(n, endpoint, key)
	var err error
	if c.media, c.interceptors, err = newMediaEngine(); err != nil {
		return err
	}
	// Receive only: no answer to a subscriber can offer it.
	if err = c.media.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: sdp.AudioLevelURI}, webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverDirectionRecvonly); err != nil {
		return err
	}
	n.speech = c
	return nil
}

// audioLevelID is the negotiated ID of the RFC 6464 extension, or zero.
func audioLevelID(r *webrtc.RTPReceiver) uint8 {
	for _, ext := range r.GetParameters().HeaderExtensions {
		if ext.URI == sdp.AudioLevelURI {
			return uint8(ext.ID)
		}
	}
	return 0
}

type speechAnswer int

const (
	speechApplied speechAnswer = iota
	speechUnsupported
	speechElsewhere // not in this assignment of the room
)

// setSpeech applies a request of the application. It need not wait for anybody
// to be connected: whoever comes later is recorded as well.
func (n *Node) setSpeech(t native.Target) speechAnswer {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.speech == nil {
		return speechUnsupported
	}
	if n.rooms[t.SessionID] != nil || n.lifetime.Err() != nil {
		return speechElsewhere
	}
	if r := n.v2Rooms[t.SessionID]; r != nil && !current("speech", t.Epoch, r.epoch) {
		return speechElsewhere
	}
	s := n.speech.sessions[t.SessionID]
	if s != nil && t.Epoch != 0 && t.Epoch < s.epoch {
		return speechElsewhere
	}
	if s == nil {
		s = n.addSpeechLocked(t.SessionID)
	}
	n.applySpeechLocked(s, t.Epoch, *t.Speech)
	return speechApplied
}

// joinSpeechLocked takes the state that comes with a ticket. It restores the
// capture when a room comes to a node that does not know of it.
func (n *Node) joinSpeechLocked(j media.Join) {
	if n.speech == nil || j.Speech.Revision == 0 {
		return
	}
	s := n.speech.sessions[j.SessionID]
	if s == nil {
		if !j.Speech.On {
			return
		}
		s = n.addSpeechLocked(j.SessionID)
	}
	n.applySpeechLocked(s, j.Epoch, j.Speech)
}

func (n *Node) addSpeechLocked(id string) *speechSession {
	s := &speechSession{id: id}
	n.speech.sessions[id] = s
	return s
}

func (n *Node) applySpeechLocked(s *speechSession, epoch int64, want media.Speech) {
	s.epoch = max(s.epoch, epoch)
	if want.Revision <= s.revision {
		return
	}
	s.revision = want.Revision
	if !want.On {
		n.endSpeechLocked(s)
		return
	}
	s.on, s.refused = true, false
	n.speech.resume(s)
	if r := n.v2Rooms[s.id]; r != nil {
		for _, t := range r.tracks {
			n.recordLocked(t)
		}
	}
}

// recordLocked starts to record a publication if the application wants it.
func (n *Node) recordLocked(t *mediaPipe) {
	if n.speech == nil || t.source != "microphone" || t.stopped.Load() || t.tap.Load() != nil {
		return
	}
	if s := n.speech.sessions[t.owner.room.id]; s != nil && s.on && !s.refused {
		t.tap.Store(n.speech.addTap(s, t.owner.grant.Identity, t.level))
	}
}

// stopRecording returns once no later packet can be recorded.
func (t *mediaPipe) stopRecording(send bool) {
	if tap := t.tap.Swap(nil); tap != nil {
		tap.close(send)
	}
}

func (n *Node) stopTapsLocked(s *speechSession, send bool) {
	if r := n.v2Rooms[s.id]; r != nil {
		for _, t := range r.tracks {
			t.stopRecording(send)
		}
	}
}

func (n *Node) endSpeechLocked(s *speechSession) {
	s.on = false
	n.stopTapsLocked(s, true)
	n.speech.end(s)
}

// closeSpeech ends the capture with the room. A room that moved goes on at
// another node, so this one does not say that it was all.
func (n *Node) closeSpeech(t native.Target) {
	n.mu.Lock()
	defer n.mu.Unlock()
	s := n.speech.sessions[t.SessionID]
	if s == nil || !current("close", t.Epoch, s.epoch) {
		return
	}
	delete(n.speech.sessions, s.id)
	if t.Moved {
		s.on = false
		n.stopTapsLocked(s, true)
	} else if s.on {
		n.endSpeechLocked(s)
	}
}

func (n *Node) speechState(t native.Target) media.Speech {
	n.mu.Lock()
	defer n.mu.Unlock()
	if s := n.speech.sessions[t.SessionID]; s != nil && current("snapshot", t.Epoch, s.epoch) {
		return media.Speech{On: s.on, Revision: s.revision}
	}
	return media.Speech{}
}

func (n *Node) speechRevision(s *speechSession) int64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return s.revision
}

// refuseSpeech stops the capture that the application no longer wants, unless it
// has asked for it again since.
func (n *Node) refuseSpeech(s *speechSession, revision int64) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if s.revision != revision {
		return
	}
	s.refused = true
	n.stopTapsLocked(s, false)
	n.speech.drop(s)
}

// finishSpeech ends all captures and waits for the last deliveries.
func (n *Node) finishSpeech(ctx context.Context) error {
	n.mu.Lock()
	for id, s := range n.speech.sessions {
		delete(n.speech.sessions, id)
		if s.on {
			n.endSpeechLocked(s)
		}
	}
	n.mu.Unlock()
	return n.speech.flush(ctx)
}

func (n *Node) stopSpeech(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, speechFlush)
	defer cancel()
	_ = n.finishSpeech(ctx)
	n.speech.stop()
}
