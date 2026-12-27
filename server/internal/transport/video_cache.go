package transport

import (
	"bytes"
	"context"
	"errors"
	"log"
	"sync"
	"time"
)

const (
	maxGOPBytes            = 8 << 20
	maxGOPFrames           = 180
	maxQueueBytes          = 16 << 20
	maxQueueFrames         = 360
	replayInterval         = time.Second / 60
	subscriberReadyTimeout = 8 * time.Second
)

// videoCache owns one decodable GOP. A partial or oversized GOP is never replayed.
type videoCache struct {
	sps, pps []byte
	frames   []VideoPacket
	size     int
}

func (c *videoCache) clearGOP()   { c.frames = nil; c.size = 0 }
func (c *videoCache) ready() bool { return len(c.sps) > 0 && len(c.pps) > 0 && len(c.frames) > 0 }

func (c *videoCache) add(p VideoPacket) (changed bool) {
	sps, pps := ExtractH264ParameterSets(p.Data)
	if len(sps) > 0 && !bytes.Equal(c.sps, sps) {
		c.sps = sps
		changed = true
	}
	if len(pps) > 0 && !bytes.Equal(c.pps, pps) {
		c.pps = pps
		changed = true
	}
	if changed {
		c.clearGOP()
	}
	if p.Config {
		return changed
	}
	if p.KeyFrame {
		c.clearGOP()
	}
	if !p.KeyFrame && len(c.frames) == 0 {
		return changed
	}
	if len(c.sps) == 0 || len(c.pps) == 0 {
		return changed
	}
	if len(c.frames) >= maxGOPFrames || c.size+len(p.Data) > maxGOPBytes {
		c.clearGOP()
		return changed
	}
	c.frames = append(c.frames, p)
	c.size += len(p.Data)
	return changed
}

func (c *videoCache) snapshot() []VideoPacket {
	if !c.ready() {
		return nil
	}
	data := make([]byte, 0, 8+len(c.sps)+len(c.pps))
	data = append(data, 0, 0, 0, 1)
	data = append(data, c.sps...)
	data = append(data, 0, 0, 0, 1)
	data = append(data, c.pps...)
	out := make([]VideoPacket, 1, len(c.frames)+1)
	out[0] = VideoPacket{Data: data, Codec: "h264", Config: true}
	return append(out, c.frames...)
}

type queuedVideo struct {
	packet VideoPacket
	replay bool
}

type videoSubscriber struct {
	queue  chan queuedVideo
	done   chan struct{}
	send   func(VideoPacket) error
	close  func()
	bytes  int // protected by hub.mu; includes queued and in-flight data
	synced bool
}

// VideoHub is the sole owner of stream caching and video fan-out. Snapshot and
// subscription registration share the publication lock. Each subscriber sends
// asynchronously, so replay or a slow browser cannot stall the Android encoder.
// HideInput drops video during sensitive input, including GOP replay.
// Returning subscribers resynchronize on the next complete keyframe.
func (h *VideoHub) HideInput(hide bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.hidden == hide {
		return
	}
	h.hidden = hide
	h.resuming = !hide
	h.privacyEpoch++
	if !hide {
		epoch := h.privacyEpoch
		for id, s := range h.subscribers {
			id, s := id, s
			time.AfterFunc(subscriberReadyTimeout, func() { h.expirePending(id, s, epoch) })
		}
	}
	if hide {
		h.cache.clearGOP()
		for _, s := range h.subscribers {
			s.synced = false
		}
		h.signalLocked()
	}
}

func (h *VideoHub) Resuming() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.resuming
}

type VideoHub struct {
	resuming     bool
	privacyEpoch uint64
	hidden       bool
	mu           sync.Mutex
	cache        videoCache
	subscribers  map[any]*videoSubscriber
	notify       chan struct{}
}

func NewVideoHub() *VideoHub {
	return &VideoHub{subscribers: make(map[any]*videoSubscriber), notify: make(chan struct{})}
}

func (h *VideoHub) signalLocked() { close(h.notify); h.notify = make(chan struct{}) }

func (h *VideoHub) WaitReady(ctx context.Context) error {
	for {
		h.mu.Lock()
		if err := ctx.Err(); err != nil {
			h.mu.Unlock()
			return err
		}
		if h.cache.ready() {
			h.mu.Unlock()
			return nil
		}
		notify := h.notify
		h.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-notify:
		}
	}
}

func (h *VideoHub) enqueue(s *videoSubscriber, packets []VideoPacket, replay bool) bool {
	size := 0
	for _, p := range packets {
		size += len(p.Data)
	}
	if s.bytes+size > maxQueueBytes || len(s.queue)+len(packets) > cap(s.queue) {
		return false
	}
	for _, p := range packets {
		s.bytes += len(p.Data)
		s.queue <- queuedVideo{p, replay}
	}
	return true
}

// Subscribe is idempotent for an existing transport connection. active is
// checked under the publication lock to reject connections already removed.
func (h *VideoHub) Subscribe(id any, active func() bool, send func(VideoPacket) error, closeConn func()) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !active() {
		return 0, errors.New("video subscriber is no longer active")
	}
	if _, ok := h.subscribers[id]; ok {
		return 0, nil
	}
	s := &videoSubscriber{queue: make(chan queuedVideo, maxQueueFrames), done: make(chan struct{}), send: send, close: closeConn}
	snapshot := h.cache.snapshot()
	if len(snapshot) > 0 {
		if !h.enqueue(s, snapshot, true) {
			return 0, errors.New("video replay exceeds queue limit")
		}
		s.synced = true
	}
	h.subscribers[id] = s
	go h.run(id, s)
	if !s.synced {
		epoch := h.privacyEpoch
		time.AfterFunc(subscriberReadyTimeout, func() { h.expirePending(id, s, epoch) })
	}
	return len(snapshot), nil
}

// Do not leave a browser connected indefinitely to an incomplete GOP.
func (h *VideoHub) expirePending(id any, s *videoSubscriber, epoch uint64) {
	h.mu.Lock()
	pending := !h.hidden && h.privacyEpoch == epoch && h.subscribers[id] == s && !s.synced
	if pending {
		delete(h.subscribers, id)
		close(s.done)
	}
	h.mu.Unlock()
	if pending {
		log.Printf("[video] subscriber timed out waiting for a keyframe")
		s.close()
	}
}

func (h *VideoHub) run(id any, s *videoSubscriber) {
	// Pace only historical frames; current frames follow the encoder. Do not
	// burst a full GOP into a browser's small WebCodecs decode queue.
	for {
		select {
		case <-s.done:
			return
		default:
		}
		select {
		case <-s.done:
			return
		case q := <-s.queue:
			select {
			case <-s.done:
				return
			default:
			}
			if err := s.send(q.packet); err != nil {
				h.remove(id, s, true)
				return
			}
			h.mu.Lock()
			s.bytes -= len(q.packet.Data)
			h.mu.Unlock()
			if (q.replay || len(s.queue) > 0) && !q.packet.Config {
				timer := time.NewTimer(replayInterval)
				select {
				case <-s.done:
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}
	}
}

func (h *VideoHub) remove(id any, expected *videoSubscriber, closeConn bool) {
	h.mu.Lock()
	s := h.subscribers[id]
	if s != nil && (expected == nil || expected == s) {
		delete(h.subscribers, id)
		close(s.done)
	} else {
		s = nil
	}
	h.mu.Unlock()
	if s != nil && closeConn {
		s.close()
	}
}

func (h *VideoHub) Unsubscribe(id any) { h.remove(id, nil, false) }

func (h *VideoHub) Publish(ctx context.Context, p VideoPacket) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(p.Data) == 0 {
		return errors.New("empty video packet")
	}
	// All consumers and the cache share an immutable copy of this access unit.
	p.Data = append([]byte(nil), p.Data...)
	h.mu.Lock()
	if h.hidden && !p.Config {
		h.mu.Unlock()
		return nil
	}
	wasReady := h.cache.ready()
	changed := h.cache.add(p)
	ready := h.cache.ready()
	if ready {
		h.resuming = false
	}
	if ready != wasReady || changed {
		h.signalLocked()
	}
	if ready && !wasReady {
		log.Printf("[video] stream ready (GOP frames=%d)", len(h.cache.frames))
	}
	var failed []*videoSubscriber
	for id, s := range h.subscribers {
		if changed {
			s.synced = false
		}
		var ok bool
		if !s.synced {
			if !ready {
				continue
			}
			ok = h.enqueue(s, h.cache.snapshot(), true)
			s.synced = ok
		} else {
			ok = h.enqueue(s, []VideoPacket{p}, false)
		}
		if !ok {
			delete(h.subscribers, id)
			close(s.done)
			failed = append(failed, s)
		}
	}
	h.mu.Unlock()
	for _, s := range failed {
		log.Printf("[video] subscriber queue overflow; closing slow subscriber")
		go s.close()
	}
	return nil
}

// Reset terminates old subscriptions and discards all configuration and frames.
// A new Scrcpy session must never inherit video from the previous session.
func (h *VideoHub) Reset() {
	h.mu.Lock()
	h.hidden = false
	h.resuming = false
	h.privacyEpoch++
	hadState := len(h.cache.sps) > 0 || len(h.cache.pps) > 0 || len(h.subscribers) > 0
	h.cache = videoCache{}
	h.signalLocked()
	old := h.subscribers
	h.subscribers = make(map[any]*videoSubscriber)
	for _, s := range old {
		close(s.done)
	}
	h.mu.Unlock()
	for _, s := range old {
		s.close()
	}
	if hadState {
		log.Printf("[video] stream cache cleared")
	}
}
