package webrtc

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	pion "github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"remote-control/server/internal/security"
	"remote-control/server/internal/transport"
)

type peerTracks struct {
	video        *pion.TrackLocalStaticSample
	audio        *pion.TrackLocalStaticSample
	audioEnabled bool
}

type Server struct {
	api          *pion.API
	originPolicy security.OriginPolicy
	onControl    transport.ControlHandler
	mu           sync.RWMutex
	peers        map[*pion.PeerConnection]*peerTracks
	lastAudioPTS time.Duration
	hub          *transport.VideoHub
	closed       bool
}

func New(originPolicy security.OriginPolicy, onControl transport.ControlHandler, hub *transport.VideoHub) *Server {
	return &Server{
		api:          pion.NewAPI(),
		originPolicy: originPolicy,
		onControl:    onControl,
		hub:          hub,
		peers:        make(map[*pion.PeerConnection]*peerTracks),
	}
}
func (s *Server) Mount(mux *http.ServeMux) { mux.HandleFunc("/api/webrtc/offer", s.offer) }

type offerRequest struct {
	SDP  string `json:"sdp"`
	Type string `json:"type"`
}

func (s *Server) offer(w http.ResponseWriter, r *http.Request) {
	enabled, allowed := s.originPolicy()
	if !security.CheckOrigin(r, enabled, allowed) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req offerRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid offer", 400)
		return
	}
	pc, err := s.api.NewPeerConnection(pion.Configuration{})
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	track, err := pion.NewTrackLocalStaticSample(pion.RTPCodecCapability{MimeType: pion.MimeTypeH264, ClockRate: 90000}, "screen", "remote")
	if err != nil {
		_ = pc.Close()
		http.Error(w, err.Error(), 500)
		return
	}
	if _, err = pc.AddTrack(track); err != nil {
		_ = pc.Close()
		http.Error(w, err.Error(), 500)
		return
	}
	audioTrack, err := pion.NewTrackLocalStaticSample(pion.RTPCodecCapability{
		MimeType: pion.MimeTypeOpus, ClockRate: 48000, Channels: 2,
		SDPFmtpLine: "minptime=10;useinbandfec=1",
	}, "audio", "remote")
	if err != nil {
		_ = pc.Close()
		http.Error(w, err.Error(), 500)
		return
	}
	if _, err = pc.AddTrack(audioTrack); err != nil {
		_ = pc.Close()
		http.Error(w, err.Error(), 500)
		return
	}
	// The HTTP offer completes before control messages arrive.
	controlBase := context.WithoutCancel(r.Context())
	pc.OnDataChannel(func(dc *pion.DataChannel) {
		controlCtx, stopControl := context.WithCancel(controlBase)
		dc.OnClose(stopControl)
		dc.OnMessage(func(msg pion.DataChannelMessage) {
			s.mu.RLock()
			active := s.peers[pc] != nil
			s.mu.RUnlock()
			if !active {
				return
			}
			var command struct {
				Type   string `json:"type"`
				Action string `json:"action"`
			}
			if json.Unmarshal(msg.Data, &command) == nil && command.Type == "audio" {
				s.mu.Lock()
				if peer := s.peers[pc]; peer != nil {
					peer.audioEnabled = command.Action == "subscribe"
				}
				s.mu.Unlock()
				return
			}
			var ev transport.ControlEvent
			if json.Unmarshal(msg.Data, &ev) == nil && s.onControl != nil {
				_ = s.onControl.Dispatch(controlCtx, ev)
			}
		})
	})
	pc.OnConnectionStateChange(func(st pion.PeerConnectionState) {
		switch st {
		case pion.PeerConnectionStateConnected:
			s.replayCachedVideo(pc)
		case pion.PeerConnectionStateFailed, pion.PeerConnectionStateClosed:
			s.removePeer(pc)
			_ = pc.Close()
		}
	})
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = pc.Close()
		http.Error(w, "transport closed", 503)
		return
	}
	s.peers[pc] = &peerTracks{video: track, audio: audioTrack}
	s.mu.Unlock()

	if err = pc.SetRemoteDescription(pion.SessionDescription{Type: pion.SDPTypeOffer, SDP: req.SDP}); err != nil {
		s.removePeer(pc)
		_ = pc.Close()
		http.Error(w, err.Error(), 400)
		return
	}
	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		s.removePeer(pc)
		_ = pc.Close()
		http.Error(w, err.Error(), 500)
		return
	}
	gather := pion.GatheringCompletePromise(pc)
	if err = pc.SetLocalDescription(answer); err != nil {
		s.removePeer(pc)
		_ = pc.Close()
		http.Error(w, err.Error(), 500)
		return
	}
	select {
	case <-gather:
	case <-r.Context().Done():
		s.removePeer(pc)
		_ = pc.Close()
		return
	case <-time.After(15 * time.Second):
		s.removePeer(pc)
		_ = pc.Close()
		http.Error(w, "ICE gathering timeout", 504)
		return
	}
	time.AfterFunc(30*time.Second, func() {
		if st := pc.ConnectionState(); st == pion.PeerConnectionStateNew || st == pion.PeerConnectionStateConnecting {
			s.removePeer(pc)
			_ = pc.Close()
		}
	})
	if pc.ConnectionState() == pion.PeerConnectionStateConnected {
		s.replayCachedVideo(pc)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"type": "answer", "sdp": pc.LocalDescription().SDP})
}

func (s *Server) ViewerCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.peers)
}

func (s *Server) PublishAudio(ctx context.Context, p transport.AudioPacket) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.Codec != "opus" || len(p.Data) == 0 {
		return nil
	}
	s.mu.RLock()
	tracks := make([]*pion.TrackLocalStaticSample, 0, len(s.peers))
	for _, peer := range s.peers {
		if peer.audioEnabled {
			tracks = append(tracks, peer.audio)
		}
	}
	s.mu.RUnlock()
	if len(tracks) == 0 {
		return nil
	}
	duration := 20 * time.Millisecond
	s.mu.Lock()
	if p.PTS > s.lastAudioPTS && s.lastAudioPTS > 0 {
		delta := p.PTS - s.lastAudioPTS
		if delta > 0 && delta < 200*time.Millisecond {
			duration = delta
		}
	}
	if p.PTS > s.lastAudioPTS {
		s.lastAudioPTS = p.PTS
	}
	s.mu.Unlock()
	sample := media.Sample{Data: p.Data, Duration: duration}
	for _, track := range tracks {
		if err := ctx.Err(); err != nil {
			return err
		}
		_ = track.WriteSample(sample)
	}
	return nil
}

func (s *Server) replayCachedVideo(pc *pion.PeerConnection) {
	s.mu.RLock()
	track := s.peers[pc]
	s.mu.RUnlock()
	if track == nil {
		return
	}
	active := func() bool { s.mu.RLock(); defer s.mu.RUnlock(); return s.peers[pc] == track }
	var lastPTS time.Duration
	var config []byte
	count, err := s.hub.Subscribe(pc, active, func(p transport.VideoPacket) error {
		if pc.ConnectionState() != pion.PeerConnectionStateConnected {
			return errors.New("WebRTC peer not connected")
		}
		if p.Config {
			config = append([]byte(nil), p.Data...)
			return nil
		}
		data := p.Data
		if p.KeyFrame && len(config) > 0 {
			data = append(append([]byte(nil), config...), data...)
			config = nil
		}
		duration := time.Second / 30
		if delta := p.PTS - lastPTS; lastPTS > 0 && delta > 0 && delta < time.Second {
			duration = delta
		}
		lastPTS = p.PTS
		return track.video.WriteSample(media.Sample{Data: data, Duration: duration})
	}, func() { s.removePeer(pc); _ = pc.Close() })
	if err != nil {
		log.Printf("[webrtc] video subscription failed: %v", err)
		return
	}
	log.Printf("[webrtc] video subscriber connected (replay_packets=%d)", count)
}

func (s *Server) removePeer(pc *pion.PeerConnection) {
	s.mu.Lock()
	delete(s.peers, pc)
	s.mu.Unlock()
	s.hub.Unsubscribe(pc)
}

func (s *Server) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.DropSubscribers()
	return nil
}

func (s *Server) DropSubscribers() {
	s.mu.Lock()
	peers := make([]*pion.PeerConnection, 0, len(s.peers))
	for pc := range s.peers {
		peers = append(peers, pc)
		delete(s.peers, pc)
	}
	s.lastAudioPTS = 0
	s.mu.Unlock()
	for _, pc := range peers {
		s.hub.Unsubscribe(pc)
		_ = pc.Close()
	}
}

// ConnectedViewers excludes incomplete or disconnected WebRTC handshakes.
func (s *Server) ConnectedViewers() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for pc := range s.peers {
		if pc.ConnectionState() == pion.PeerConnectionStateConnected {
			n++
		}
	}
	return n
}
