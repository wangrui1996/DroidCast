package webrtc

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	pion "github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"remote-control/server/internal/security"
	"remote-control/server/internal/transport"
)

type Server struct {
	api                *pion.API
	originCheckEnabled bool
	allowedOrigin      string
	onControl          transport.ControlHandler
	mu                 sync.RWMutex
	peers              map[*pion.PeerConnection]*pion.TrackLocalStaticSample
	lastPTS            time.Duration
	writeMu            sync.Mutex
	cachedSPS          []byte
	cachedPPS          []byte
	cachedKeyFrame     []byte
}

func New(originCheckEnabled bool, allowedOrigin string, onControl transport.ControlHandler) *Server {
	return &Server{
		api:                pion.NewAPI(),
		originCheckEnabled: originCheckEnabled,
		allowedOrigin:      allowedOrigin,
		onControl:          onControl,
		peers:              make(map[*pion.PeerConnection]*pion.TrackLocalStaticSample),
	}
}
func (s *Server) Mount(mux *http.ServeMux) { mux.HandleFunc("/api/webrtc/offer", s.offer) }

type offerRequest struct {
	SDP  string `json:"sdp"`
	Type string `json:"type"`
}

func (s *Server) offer(w http.ResponseWriter, r *http.Request) {
	if !security.CheckOrigin(r, s.originCheckEnabled, s.allowedOrigin) {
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
	pc.OnDataChannel(func(dc *pion.DataChannel) {
		dc.OnMessage(func(msg pion.DataChannelMessage) {
			var ev transport.ControlEvent
			if json.Unmarshal(msg.Data, &ev) == nil && s.onControl != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				if err := s.onControl(ctx, ev); err != nil { /* control failures are isolated to this event */
				}
				cancel()
			}
		})
	})
	pc.OnConnectionStateChange(func(st pion.PeerConnectionState) {
		switch st {
		case pion.PeerConnectionStateConnected:
			s.replayCachedVideo(pc)
		case pion.PeerConnectionStateFailed, pion.PeerConnectionStateClosed:
			s.mu.Lock()
			delete(s.peers, pc)
			s.mu.Unlock()
			_ = pc.Close()
		}
	})
	s.mu.Lock()
	s.peers[pc] = track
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
	<-gather
	if pc.ConnectionState() == pion.PeerConnectionStateConnected {
		s.replayCachedVideo(pc)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"type": "answer", "sdp": pc.LocalDescription().SDP})
}
func (s *Server) PublishVideo(ctx context.Context, p transport.VideoPacket) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	if sps, pps := transport.ExtractH264ParameterSets(p.Data); len(sps) > 0 || len(pps) > 0 {
		if len(sps) > 0 {
			s.cachedSPS = append([]byte(nil), sps...)
		}
		if len(pps) > 0 {
			s.cachedPPS = append([]byte(nil), pps...)
		}
	}
	if p.KeyFrame {
		s.cachedKeyFrame = append([]byte(nil), p.Data...)
	}

	tracks := make([]*pion.TrackLocalStaticSample, 0, len(s.peers))
	for _, track := range s.peers {
		tracks = append(tracks, track)
	}
	duration := time.Second / 30
	if p.PTS > s.lastPTS && s.lastPTS > 0 {
		delta := p.PTS - s.lastPTS
		if delta > 0 && delta < time.Second {
			duration = delta
		}
	}
	if p.PTS > s.lastPTS {
		s.lastPTS = p.PTS
	}
	s.mu.Unlock()

	sample := media.Sample{Data: p.Data, Duration: duration}
	for _, track := range tracks {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := track.WriteSample(sample); err != nil {
			// A peer may still be negotiating. A later keyframe or the cached
			// replay on Connected will initialize the subscriber.
			continue
		}
	}
	return nil
}

func (s *Server) replayCachedVideo(pc *pion.PeerConnection) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.RLock()
	track := s.peers[pc]
	config := make([]byte, 0, 8+len(s.cachedSPS)+len(s.cachedPPS))
	if len(s.cachedSPS) > 0 && len(s.cachedPPS) > 0 {
		config = append(config, 0, 0, 0, 1)
		config = append(config, s.cachedSPS...)
		config = append(config, 0, 0, 0, 1)
		config = append(config, s.cachedPPS...)
	}
	keyFrame := append([]byte(nil), s.cachedKeyFrame...)
	s.mu.RUnlock()

	if track == nil {
		return
	}
	if len(config) > 0 {
		_ = track.WriteSample(media.Sample{Data: config, Duration: time.Second / 30})
	}
	if len(keyFrame) > 0 {
		_ = track.WriteSample(media.Sample{Data: keyFrame, Duration: time.Second / 30})
	}
}

func (s *Server) removePeer(pc *pion.PeerConnection) {
	s.mu.Lock()
	delete(s.peers, pc)
	s.mu.Unlock()
}

func (s *Server) Close() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	peers := make([]*pion.PeerConnection, 0, len(s.peers))
	for pc := range s.peers {
		peers = append(peers, pc)
		delete(s.peers, pc)
	}
	s.mu.Unlock()

	// Close outside mu: Pion may synchronously invoke the state callback,
	// which also updates the peer map.
	for _, pc := range peers {
		_ = pc.Close()
	}
	return nil
}
