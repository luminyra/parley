package rtc

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/luminyra/parley/internal/media"
	"github.com/luminyra/parley/internal/media/native"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/webrtc/v4"
	"golang.org/x/net/websocket"
)

// listener is the application that takes the speech.
type listener struct {
	*httptest.Server
	got chan delivered

	mu     sync.Mutex
	status func(delivered) int
	held   chan struct{} // requests wait for it, without the lock
}

type delivered struct {
	identity, segment string
	done              bool
	length            time.Duration
}

func (l *listener) answer(status func(delivered) int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.status = status
}

// hang keeps requests without an answer until the returned function is called.
func (l *listener) hang(t *testing.T) (release func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	held := make(chan struct{})
	l.held = held
	release = sync.OnceFunc(func() {
		l.mu.Lock()
		l.held = nil
		l.mu.Unlock()
		close(held)
	})
	t.Cleanup(release) // before the server closes, which waits for its requests
	return release
}

func always(status int) func(delivered) int { return func(delivered) int { return status } }

func (l *listener) next(t *testing.T) delivered {
	t.Helper()
	select {
	case d := <-l.got:
		return d
	case <-time.After(5 * time.Second):
		t.Fatal("nothing delivered")
		return delivered{}
	}
}

func (l *listener) nothing(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case d := <-l.got:
		t.Fatalf("delivered %+v", d)
	case <-time.After(within):
	}
}

func newListener(t *testing.T, key, session string) *listener {
	l := &listener{got: make(chan delivered, 64), status: always(http.StatusNoContent)}
	l.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("wrong key")
		}
		var d delivered
		if r.Header.Get("Content-Type") == "application/json" {
			var in map[string]any
			if json.Unmarshal(body, &in) != nil || len(in) != 2 || in["sessionId"] != session || in["done"] != true {
				t.Errorf("done: %s", body)
			}
			d.done = true
		} else {
			length, _ := strconv.Atoi(r.Header.Get("Parley-Duration-Ms"))
			d = delivered{identity: r.Header.Get("Parley-Identity"), segment: r.Header.Get("Parley-Segment"), length: time.Duration(length) * time.Millisecond}
			start, err := time.Parse("2006-01-02T15:04:05.000Z", r.Header.Get("Parley-Start"))
			if err != nil || uuid.Validate(d.segment) != nil || r.Header.Get("Parley-Session") != session ||
				r.Header.Get("Content-Type") != "audio/ogg" || !bytes.HasPrefix(body, []byte("OggS")) || time.Since(start) > time.Minute || time.Since(start) < 0 {
				t.Errorf("headers %v, %v", r.Header, err)
			}
		}
		l.mu.Lock()
		held := l.held
		l.mu.Unlock()
		if held != nil {
			<-held
		}
		l.mu.Lock()
		status := l.status(d)
		l.mu.Unlock()
		l.got <- d
		w.WriteHeader(status)
	}))
	t.Cleanup(l.Close)
	return l
}

type speechFixture struct {
	*resumeFixture
	l        *listener
	revision int64
}

func newSpeechFixture(t *testing.T) *speechFixture {
	t.Helper()
	f := &speechFixture{resumeFixture: newResumeFixture(t)}
	key := uuid.NewString()
	f.l = newListener(t, key, f.sid)
	if err := f.n.SetSpeech(f.l.URL, key); err != nil {
		t.Fatal(err)
	}
	f.n.speech.backoff = 10 * time.Millisecond
	return f
}

func (f *speechFixture) set(on bool) {
	f.t.Helper()
	f.revision++
	if got := f.n.setSpeech(native.Target{SessionID: f.sid, Speech: &media.Speech{On: on, Revision: f.revision}}); got != speechApplied {
		f.t.Fatalf("speech %v: %v", on, got)
	}
}

// say delivers a second of speech without a connection.
func (f *speechFixture) say(identity string) {
	f.n.mu.Lock()
	s := f.n.speech.sessions[f.sid]
	f.n.mu.Unlock()
	p := speaker{c: f.n.speech, tap: f.n.speech.addTap(s, identity, 1), now: time.Now().Add(-time.Second)}
	p.talk(time.Second)
	p.tap.close(true)
}

func TestSpeechDelivery(t *testing.T) {
	f := newSpeechFixture(t)
	f.set(true)

	// Failures are repeated as the same segment, refusals are not.
	tries := 0
	f.l.answer(func(delivered) int {
		if tries++; tries < 3 {
			return http.StatusServiceUnavailable
		}
		return http.StatusNoContent
	})
	f.say("ann")
	first := f.l.next(t)
	if first.identity != "ann" || first.length != time.Second {
		t.Fatalf("delivered %+v", first)
	}
	for range 2 {
		if again := f.l.next(t); again != first {
			t.Fatalf("retried as %+v, was %+v", again, first)
		}
	}
	f.l.answer(always(http.StatusBadRequest))
	f.say("ann")
	f.l.next(t)
	f.l.nothing(t, 100*time.Millisecond)

	// The end is told after the last segment, and repeated like one.
	tries = 0
	f.l.answer(func(d delivered) int {
		if tries++; tries%3 != 0 {
			return http.StatusBadGateway
		}
		return http.StatusNoContent
	})
	f.say("ben")
	f.set(false)
	for i := range 6 {
		if d := f.l.next(t); d.done != (i >= 3) {
			t.Fatalf("delivery %d: %+v", i, d)
		}
	}
	f.l.nothing(t, 100*time.Millisecond)

	// A receiver that stays away loses the segment, but not the end.
	f.n.speech.retries = 50 * time.Millisecond
	f.l.answer(func(d delivered) int {
		if d.done {
			return http.StatusNoContent
		}
		return http.StatusInternalServerError
	})
	f.set(true)
	f.say("cat")
	f.set(false)
	for tries := 0; !f.l.next(t).done; tries++ {
		if tries > 20 {
			t.Fatal("does not give up")
		}
	}
	f.l.nothing(t, 100*time.Millisecond)
	if f.n.speech.bytes != 0 {
		t.Fatalf("%d bytes left", f.n.speech.bytes)
	}
}

func TestSpeechRequestsApplyInOrder(t *testing.T) {
	f := newSpeechFixture(t)
	f.set(true)
	f.set(false)
	if !f.l.next(t).done {
		t.Fatal("no end")
	}
	late := native.Target{SessionID: f.sid, Speech: &media.Speech{On: true, Revision: 1}}
	if f.n.setSpeech(late) != speechApplied || f.n.speechState(late) != (media.Speech{Revision: 2}) {
		t.Fatal("a late request undid a newer one")
	}
	// The state comes back with a ticket, as to a node that has restarted.
	f.n.command("close", native.Target{SessionID: f.sid})
	join := media.Join{SessionID: f.sid, Capacity: 3, Identity: "ann", Role: "member", Policy: media.PolicyAudio, Microphone: true, Generation: 1, Speech: media.Speech{On: true, Revision: 7}}
	if _, ok := f.n.issueManaged(join); !ok {
		t.Fatal("ticket rejected")
	}
	if got := f.n.command("snapshot", late).Speech; got != join.Speech {
		t.Fatalf("speech %+v after a ticket", got)
	}
	plain := newResumeFixture(t)
	if plain.n.setSpeech(native.Target{SessionID: plain.sid, Speech: &media.Speech{On: true, Revision: 1}}) != speechUnsupported {
		t.Fatal("recording for nobody")
	}
}

func TestSpeechConfiguration(t *testing.T) {
	f := newResumeFixture(t)
	key := strings.Repeat("k", 32)
	for _, tc := range [][2]string{{"", key}, {"https://app.example/speech", ""}, {"https://app.example/speech", "short"}, {"http://app.example/speech", key}, {"https://app.example/speech?a=b", key}} {
		if f.n.SetSpeech(tc[0], tc[1]) == nil {
			t.Errorf("accepted %q", tc)
		}
	}
	if f.n.SetSpeech("https://app.example/speech", key) != nil || f.n.SetSpeech("", "") != nil || f.n.speech != nil {
		t.Error("rejected a valid configuration")
	}
}

// microphone publishes RTP with audio levels over a real connection.
type microphone struct {
	rawClient
	id    string
	track *webrtc.TrackLocalStaticRTP
	level uint8
	p     rtp.Packet
}

// await skips the other messages.
func await(c rawClient, want string) wireMessage {
	c.t.Helper()
	for {
		var m wireMessage
		if err := websocket.JSON.Receive(c.Conn, &m); err != nil || m.Type == "error" {
			c.t.Fatalf("got %q (%s), %v; want %q", m.Type, m.Reason, err, want)
		}
		if m.Type == want {
			return m
		}
	}
}

func clientConnection(t *testing.T) *webrtc.PeerConnection {
	t.Helper()
	m := &webrtc.MediaEngine{}
	if err := m.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	if err := m.RegisterHeaderExtension(webrtc.RTPHeaderExtensionCapability{URI: sdp.AudioLevelURI}, webrtc.RTPCodecTypeAudio); err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	return pc
}

func exchange(c rawClient, pc *webrtc.PeerConnection, m wireMessage) (answer string) {
	c.t.Helper()
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		c.t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(offer); err != nil {
		c.t.Fatal(err)
	}
	<-gathered
	m.SDP = pc.LocalDescription().SDP
	if !strings.Contains(m.SDP, sdp.AudioLevelURI) {
		c.t.Fatal("the offer has no audio levels")
	}
	c.sendMessage(m)
	answer = await(c, "answer").SDP
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		c.t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); pc.ConnectionState() != webrtc.PeerConnectionStateConnected; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			c.t.Fatal("media did not connect")
		}
	}
	return answer
}

func (f *speechFixture) speak(c rawClient) *microphone {
	f.t.Helper()
	_ = c.SetDeadline(time.Now().Add(time.Minute)) // these tests take longer than a few messages
	pc := clientConnection(f.t)
	track, err := webrtc.NewTrackLocalStaticRTP(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus}, "a", "a")
	if err != nil {
		f.t.Fatal(err)
	}
	tr, err := pc.AddTransceiverFromTrack(track, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionSendonly})
	if err != nil {
		f.t.Fatal(err)
	}
	mic := &microphone{rawClient: c, id: uuid.NewString(), track: track}
	if answer := exchange(c, pc, wireMessage{Type: "publish", Source: "microphone", ID: mic.id}); !strings.Contains(answer, sdp.AudioLevelURI) {
		f.t.Fatal("the node did not accept audio levels")
	}
	for _, ext := range tr.Sender().GetParameters().HeaderExtensions {
		if ext.URI == sdp.AudioLevelURI {
			mic.level = uint8(ext.ID)
		}
	}
	mic.p = rtp.Packet{Version: 2, Payload: append([]byte{31 << 3}, make([]byte, 60)...)}
	return mic
}

// talk sends 20 ms packets in a tenth of the time.
func (m *microphone) talk(d time.Duration, level uint8) {
	m.t.Helper()
	for range d / (20 * time.Millisecond) {
		if err := m.p.SetExtension(m.level, []byte{level}); err != nil {
			m.t.Fatal(err)
		}
		if err := m.track.WriteRTP(&m.p); err != nil {
			m.t.Fatal(err)
		}
		m.p.SequenceNumber++
		m.p.Timestamp += 960
		time.Sleep(2 * time.Millisecond)
	}
}

func (f *speechFixture) track(identity string) string {
	f.t.Helper()
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		f.n.mu.Lock()
		if r := f.n.v2Rooms[f.sid]; r != nil {
			for id, t := range r.tracks {
				if t.owner.grant.Identity == identity {
					f.n.mu.Unlock()
					return id
				}
			}
		}
		f.n.mu.Unlock()
	}
	f.t.Fatalf("%s does not publish", identity)
	return ""
}

// The whole path over real connections. A receiver that never answers must not
// keep a packet from the other participants.
func TestSpeechOfARoom(t *testing.T) {
	f := newSpeechFixture(t)
	release := f.l.hang(t)

	a, _ := f.join("ann", false)
	ann := f.speak(a)
	ann.talk(40*time.Millisecond, 20)
	id := f.track("ann")

	b, _ := f.join("ben", false)
	pc := clientConnection(t)
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		t.Fatal(err)
	}
	heard := make(chan *rtp.Packet, 8192)
	pc.OnTrack(func(in *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			p, _, err := in.ReadRTP()
			if err != nil {
				return
			}
			heard <- p
		}
	})
	if answer := exchange(b, pc, wireMessage{Type: "subscribe", ID: uuid.NewString(), Track: id}); strings.Contains(answer, sdp.AudioLevelURI) {
		t.Fatal("audio levels offered to a subscriber")
	}
	time.Sleep(100 * time.Millisecond) // until the node sees the connection as well

	// On while she already publishes, with segments that nobody takes.
	f.set(true)
	sent := 0
	for range 12 {
		ann.talk(time.Second, 20)
		ann.talk(1400*time.Millisecond, 127)
		sent += 120
	}
	time.Sleep(100 * time.Millisecond)
	if got := len(heard); got < sent-5 {
		t.Fatalf("ben heard %d of %d packets", got, sent)
	}
	for range len(heard) {
		if p := <-heard; p.Extension || len(p.Extensions) != 0 {
			t.Fatal("an extension reached a subscriber")
		}
	}
	f.n.speech.mu.Lock()
	busy := f.n.speech.active
	f.n.speech.mu.Unlock()
	if busy != speechSenders {
		t.Fatalf("%d requests under way, want all %d", busy, speechSenders)
	}
	release()
	for range 12 {
		if d := f.l.next(t); d.identity != "ann" || d.length < 900*time.Millisecond || d.length > 1800*time.Millisecond {
			t.Fatalf("delivered %+v", d)
		}
	}

	// Whoever publishes later is recorded too, and muting ends the segment.
	ben := f.speak(b)
	ben.talk(time.Second, 20)
	time.Sleep(50 * time.Millisecond)
	f.l.nothing(t, 0)
	ben.sendMessage(wireMessage{Type: "drop", ID: ben.id})
	if d := f.l.next(t); d.identity != "ben" {
		t.Fatalf("delivered %+v", d)
	}

	// The application has enough: the microphone goes on, its recording does not.
	f.l.answer(func(d delivered) int {
		if d.done {
			return http.StatusNoContent
		}
		return http.StatusGone
	})
	ann.talk(time.Second, 20)
	ann.talk(1400*time.Millisecond, 127)
	f.l.next(t)
	time.Sleep(50 * time.Millisecond)
	ann.talk(time.Second, 20)
	ann.talk(1400*time.Millisecond, 127)
	f.l.nothing(t, 100*time.Millisecond)

	// Asked for again, it goes on until the room closes.
	f.l.answer(always(http.StatusNoContent))
	f.set(true)
	ann.talk(time.Second, 20)
	time.Sleep(50 * time.Millisecond)
	f.n.command("close", native.Target{SessionID: f.sid})
	if d := f.l.next(t); d.identity != "ann" {
		t.Fatalf("delivered %+v", d)
	}
	if !f.l.next(t).done {
		t.Fatal("no end after the last segment")
	}
}

func TestStoppingNodeDeliversSpeech(t *testing.T) {
	f := newSpeechFixture(t)
	f.set(true)
	a, _ := f.join("ann", false)
	ann := f.speak(a)
	ann.talk(time.Second, 20)
	time.Sleep(50 * time.Millisecond)
	shutdownNode(t, f.n)
	if d := f.l.next(t); d.identity != "ann" {
		t.Fatalf("delivered %+v", d)
	}
	if !f.l.next(t).done {
		t.Fatal("no end")
	}
}
