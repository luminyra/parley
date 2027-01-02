package rtc

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
)

const (
	// Speech that the application has not taken yet. The oldest goes first when
	// it does not fit.
	maxRoomSpeech = 16 << 20
	maxNodeSpeech = 64 << 20

	speechSenders = 8
	speechTimeout = 10 * time.Second // of one request
	speechRetries = 2 * time.Minute  // for one segment
	speechBackoff = time.Second      // doubles up to speechMaxWait
	speechMaxWait = 15 * time.Second
	speechSweep   = 500 * time.Millisecond
	// speechFlush is how long a stopping node still sends what it has.
	speechFlush = 4 * time.Second
)

// speechSession is a managed room whose application asked for its speech. It
// outlives the room on this node, which is gone while nobody is connected.
type speechSession struct {
	id string

	// Guarded by Node.mu. The revision numbers the requests of the control plane,
	// so that one that arrives late cannot undo a newer one.
	epoch, revision int64
	on              bool
	refused         bool // the application wants no more, whatever it asked for

	// Guarded by speechCapture.mu.
	left, bytes int             // segments not delivered yet, and what the room holds
	ended       bool            // to be told to the application after the last segment
	done        *speechDelivery // which does that
}

// speechDelivery is one request to the application: a segment, or without one
// the message that the session has no more.
type speechDelivery struct {
	session  *speechSession
	segment  *speechSegment
	size     int
	body     []byte // built for the first attempt, which frees the segment's memory
	duration time.Duration
	deadline time.Time
	due      time.Time
	wait     time.Duration
	busy     bool
}

// speechCapture holds the speech of a node until the application took it. None
// of it is written to disk or to the log.
//
// Locks are taken in the order Node.mu, speechTap.mu, speechCapture.mu, and none
// is held during a request.
type speechCapture struct {
	node          *Node
	endpoint, key string
	client        *http.Client
	retries       time.Duration
	backoff       time.Duration
	roomLimit     int
	nodeLimit     int

	// Publications of microphones also negotiate audio levels.
	media        *webrtc.MediaEngine
	interceptors *interceptor.Registry

	sessions map[string]*speechSession // guarded by Node.mu

	ctx     context.Context
	cancel  context.CancelFunc
	workers sync.WaitGroup

	mu     sync.Mutex
	taps   map[*speechTap]struct{}
	sweep  *time.Timer // while there are taps
	queue  []*speechDelivery
	lost   map[string]int // segments without memory by session, for the next sweep to log
	bytes  int
	active int
	retry  *time.Timer
	empty  chan struct{} // closed with the last delivery, if anybody waits
	closed bool
}

func newSpeechCapture(n *Node, endpoint, key string) *speechCapture {
	c := &speechCapture{
		node: n, endpoint: endpoint, key: key, client: callbackClient(speechTimeout),
		retries: speechRetries, backoff: speechBackoff, roomLimit: maxRoomSpeech, nodeLimit: maxNodeSpeech,
		sessions: make(map[string]*speechSession), taps: make(map[*speechTap]struct{}), lost: make(map[string]int),
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	return c
}

func (c *speechCapture) addTap(s *speechSession, identity string, level uint8) *speechTap {
	t := &speechTap{capture: c, session: s, identity: identity, level: level}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.taps[t] = struct{}{}
	if c.sweep == nil && !c.closed {
		c.sweep = time.AfterFunc(speechSweep, c.expire)
	}
	return t
}

func (c *speechCapture) removeTap(t *speechTap) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.taps, t)
}

// expire ends the segments of microphones that send nothing any more. It also
// logs what was dropped, which the readers of media must not wait for.
func (c *speechCapture) expire() {
	c.mu.Lock()
	taps := make([]*speechTap, 0, len(c.taps))
	for t := range c.taps {
		taps = append(taps, t)
	}
	c.sweep = nil
	if len(taps) > 0 && !c.closed {
		c.sweep = time.AfterFunc(speechSweep, c.expire)
	}
	lost := c.lost
	if len(lost) > 0 {
		c.lost = make(map[string]int)
	}
	c.mu.Unlock()
	for id, segments := range lost {
		slog.Warn("no memory for speech, oldest segments dropped", "session", id, "segments", segments)
	}
	now := time.Now()
	for _, t := range taps {
		t.expire(now)
	}
}

// reserve takes memory for a recording, if need be from the oldest segments that
// still wait to be sent.
func (c *speechCapture) reserve(s *speechSession, size int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	for s.bytes+size > c.roomLimit || c.bytes+size > c.nodeLimit {
		oldest := slices.IndexFunc(c.queue, func(d *speechDelivery) bool {
			return d.segment != nil && !d.busy && (s.bytes+size <= c.roomLimit || d.session == s)
		})
		if oldest < 0 {
			c.lost[s.id]++
			return false
		}
		d := c.queue[oldest]
		c.lost[d.session.id]++
		c.removeLocked(d)
	}
	s.bytes += size
	c.bytes += size
	return true
}

func (c *speechCapture) release(s *speechSession, size int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s.bytes -= size
	c.bytes -= size
}

// enqueue sends a segment whose memory is reserved.
func (c *speechCapture) enqueue(s *speechSession, seg *speechSegment) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	s.left++
	c.addLocked(&speechDelivery{session: s, segment: seg, size: len(seg.chunks) * speechChunk})
}

func (c *speechCapture) addLocked(d *speechDelivery) {
	d.due = time.Now()
	d.deadline, d.wait = d.due.Add(c.retries), c.backoff
	c.queue = append(c.queue, d)
	c.dispatchLocked()
}

// end has the application told once everything was sent.
func (c *speechCapture) end(s *speechSession) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s.ended = true
	c.settleLocked(s)
}

// resume takes that back.
func (c *speechCapture) resume(s *speechSession) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s.ended = false
	if d := s.done; d != nil && !d.busy {
		c.removeLocked(d)
	}
	s.done = nil
}

func (c *speechCapture) settleLocked(s *speechSession) {
	if s.ended && s.left == 0 && s.done == nil && !c.closed {
		s.done = &speechDelivery{session: s}
		c.addLocked(s.done)
	}
}

// drop discards the segments that are not being sent right now.
func (c *speechCapture) drop(s *speechSession) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, d := range slices.Clone(c.queue) {
		if d.session == s && d.segment != nil && !d.busy {
			c.removeLocked(d)
		}
	}
}

func (c *speechCapture) removeLocked(d *speechDelivery) {
	i := slices.Index(c.queue, d)
	if i < 0 {
		return
	}
	c.queue = slices.Delete(c.queue, i, i+1)
	s := d.session
	if d.segment != nil {
		s.left--
		s.bytes -= d.size
		c.bytes -= d.size
		c.settleLocked(s)
	} else if s.done == d {
		s.done, s.ended = nil, false
	}
	if len(c.queue) == 0 && c.empty != nil {
		close(c.empty)
		c.empty = nil
	}
}

func (c *speechCapture) giveUpLocked(d *speechDelivery, status int) {
	id, done := d.session.id, d.segment == nil
	go slog.Warn("speech could not be delivered", "session", id, "status", status, "done", done)
	c.removeLocked(d)
}

// dispatchLocked starts the requests that are due, oldest first.
func (c *speechCapture) dispatchLocked() {
	if c.closed {
		return
	}
	if c.retry != nil {
		c.retry.Stop()
		c.retry = nil
	}
	now := time.Now()
	// Behind a receiver that hangs, a segment may not even get its first attempt.
	for {
		// The queue is in the order of the deadlines.
		i := slices.IndexFunc(c.queue, func(d *speechDelivery) bool { return !d.busy })
		if i < 0 || !now.After(c.queue[i].deadline) {
			break
		}
		c.giveUpLocked(c.queue[i], 0)
	}
	var next time.Time
	for _, d := range c.queue {
		if d.busy {
			continue
		}
		if d.due.After(now) {
			if next.IsZero() || d.due.Before(next) {
				next = d.due
			}
			continue
		}
		if c.active == speechSenders {
			return // The next one to finish continues here.
		}
		d.busy = true
		c.active++
		c.workers.Go(func() { c.deliver(d) })
	}
	if !next.IsZero() {
		c.retry = time.AfterFunc(next.Sub(now), func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.dispatchLocked()
		})
	}
}

func (c *speechCapture) deliver(d *speechDelivery) {
	if d.segment != nil && d.body == nil {
		body, length := oggOpus(d.segment.packets())
		d.body, d.duration = body, time.Duration(length)*time.Second/opusRate
		d.segment.chunks = nil
		c.mu.Lock()
		d.session.bytes += len(body) - d.size
		c.bytes += len(body) - d.size
		d.size = len(body)
		c.mu.Unlock()
	}
	revision := c.node.speechRevision(d.session)
	status, err := c.send(d)
	if status == http.StatusGone && d.segment != nil {
		c.node.refuseSpeech(d.session, revision)
	}
	refused := err == nil && status >= 300 && status < 500 && status != http.StatusGone
	if refused {
		slog.Warn("the application refused speech", "session", d.session.id, "status", status, "done", d.segment == nil)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active--
	d.busy = false
	switch {
	case refused || status == http.StatusNoContent || status == http.StatusGone:
		c.removeLocked(d)
	case d.segment == nil && d.session.done != d || c.ctx.Err() != nil:
		c.removeLocked(d) // Speech is wanted again, or the node has stopped.
	default:
		wait := d.wait/2 + rand.N(d.wait/2+1)
		d.wait = min(2*d.wait, speechMaxWait)
		d.due = time.Now().Add(wait)
		if d.due.After(d.deadline) {
			c.giveUpLocked(d, status)
		}
	}
	c.dispatchLocked()
}

// send makes one attempt. Errors of the client name the address, so they are
// not for the log.
func (c *speechCapture) send(d *speechDelivery) (status int, err error) {
	body, kind := d.body, "audio/ogg"
	if d.segment == nil {
		body, err = json.Marshal(struct {
			SessionID string `json:"sessionId"`
			Done      bool   `json:"done"`
		}{d.session.id, true})
		if err != nil {
			return 0, err
		}
		kind = "application/json"
	}
	req, err := http.NewRequestWithContext(c.ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", kind)
	if s := d.segment; s != nil {
		req.Header.Set("Parley-Session", d.session.id)
		req.Header.Set("Parley-Identity", s.identity)
		req.Header.Set("Parley-Segment", s.id)
		req.Header.Set("Parley-Start", s.start.UTC().Format("2006-01-02T15:04:05.000Z07:00"))
		req.Header.Set("Parley-Duration-Ms", strconv.FormatInt(d.duration.Milliseconds(), 10))
	}
	res, err := c.client.Do(req)
	if err != nil {
		return 0, err
	}
	_ = res.Body.Close()
	return res.StatusCode, nil
}

// flush waits until nothing is left to send.
func (c *speechCapture) flush(ctx context.Context) error {
	c.mu.Lock()
	if len(c.queue) == 0 {
		c.mu.Unlock()
		return nil
	}
	if c.empty == nil {
		c.empty = make(chan struct{})
	}
	empty := c.empty
	c.mu.Unlock()
	select {
	case <-empty:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// stop gives up what flush did not get to.
func (c *speechCapture) stop() {
	c.mu.Lock()
	lost := 0
	for _, d := range c.queue {
		if d.segment != nil {
			lost++
		}
	}
	if lost > 0 {
		slog.Warn("speech lost, the node has stopped", "segments", lost)
	}
	c.closed = true
	for _, timer := range []*time.Timer{c.sweep, c.retry} {
		if timer != nil {
			timer.Stop()
		}
	}
	c.cancel()
	c.mu.Unlock()
	c.workers.Wait()
	c.client.CloseIdleConnections()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queue, c.bytes = nil, 0
}
