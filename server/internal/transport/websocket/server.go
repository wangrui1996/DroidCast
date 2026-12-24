package websocket

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"

	ws "github.com/gorilla/websocket"
	"remote-control/server/internal/security"
	"remote-control/server/internal/transport"
)

type Server struct {
	upgrader         ws.Upgrader
	onControl        transport.ControlHandler
	mu               sync.RWMutex
	writeMu          sync.Mutex
	clients          map[*ws.Conn]struct{}
	audioSubscribers map[*ws.Conn]bool
	// Keep the latest H.264 parameter sets and IDR frame so a newly opened
	// browser subscription can decode an already-running Scrcpy session.
	cachedSPS      []byte
	cachedPPS      []byte
	cachedKeyFrame *transport.VideoPacket
	closed         bool
}

func New(originPolicy security.OriginPolicy, onControl transport.ControlHandler) *Server {
	return &Server{
		upgrader: ws.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin: func(r *http.Request) bool {
				enabled, allowed := originPolicy()
				return security.CheckOrigin(r, enabled, allowed)
			},
		},
		onControl:        onControl,
		clients:          make(map[*ws.Conn]struct{}),
		audioSubscribers: make(map[*ws.Conn]bool),
	}
}

func (s *Server) Mount(mux *http.ServeMux) { mux.HandleFunc("/ws", s.handle) }

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	c, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	// Serialize subscription registration and replay with publication. This
	// guarantees cached SPS/PPS + IDR are written before any newer live frame.
	s.writeMu.Lock()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.writeMu.Unlock()
		_ = c.Close()
		return
	}
	s.clients[c] = struct{}{}
	config := s.cachedConfigLocked()
	keyFrame := clonePacket(s.cachedKeyFrame)
	s.mu.Unlock()
	log.Printf("[websocket] video subscriber connected (cached_config=%t, cached_keyframe=%t)",
		config != nil, keyFrame != nil)
	var replayErr error
	if config != nil {
		replayErr = s.writePacket(c, *config)
	}
	if replayErr == nil && keyFrame != nil {
		replayErr = s.writePacket(c, *keyFrame)
	}
	if replayErr != nil {
		s.mu.Lock()
		delete(s.clients, c)
		delete(s.audioSubscribers, c)
		s.mu.Unlock()
		s.writeMu.Unlock()
		_ = c.Close()
		log.Printf("[websocket] initial video replay failed: %v", replayErr)
		return
	}
	s.writeMu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.clients, c)
		delete(s.audioSubscribers, c)
		s.mu.Unlock()
		_ = c.Close()
	}()

	c.SetReadLimit(1 << 20)
	_ = c.SetReadDeadline(time.Now().Add(90 * time.Second))
	c.SetPongHandler(func(string) error {
		return c.SetReadDeadline(time.Now().Add(90 * time.Second))
	})

	for {
		_, data, err := c.ReadMessage()
		if err != nil {
			break
		}
		var command struct {
			Type   string `json:"type"`
			Action string `json:"action"`
		}
		if json.Unmarshal(data, &command) == nil && command.Type == "audio" {
			s.mu.Lock()
			if command.Action == "subscribe" {
				s.audioSubscribers[c] = true
			} else {
				delete(s.audioSubscribers, c)
			}
			s.mu.Unlock()
			continue
		}
		var event transport.ControlEvent
		if err := json.Unmarshal(data, &event); err != nil {
			log.Printf("[websocket] invalid control event: %v", err)
			continue
		}
		if s.onControl != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			if err := s.onControl(ctx, event); err != nil {
				log.Printf("[websocket] control event failed: %v", err)
			}
			cancel()
		}
	}
}

func (s *Server) ViewerCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.clients)
}

func (s *Server) PublishVideo(ctx context.Context, packet transport.VideoPacket) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	frame, err := transport.MarshalVideoPacket(packet)
	if err != nil {
		return err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return errors.New("websocket transport closed")
	}
	s.updateVideoCacheLocked(packet)
	clients := make([]*ws.Conn, 0, len(s.clients))
	for client := range s.clients {
		clients = append(clients, client)
	}
	s.mu.Unlock()

	for _, client := range clients {
		if err := s.writeFrame(client, frame); err != nil {
			s.mu.Lock()
			delete(s.clients, client)
			s.mu.Unlock()
			_ = client.Close()
		}
	}
	return nil
}

func (s *Server) PublishAudio(ctx context.Context, packet transport.AudioPacket) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if packet.Codec != "opus" || len(packet.Data) == 0 {
		return errors.New("unsupported or empty audio packet")
	}
	s.mu.RLock()
	subscribed := false
	for _, enabled := range s.audioSubscribers {
		if enabled {
			subscribed = true
			break
		}
	}
	s.mu.RUnlock()
	if !subscribed {
		return nil
	}
	frame := make([]byte, 24+len(packet.Data))
	copy(frame[:4], "RCA1")
	frame[4] = 1
	frame[5] = 1 // Opus
	frame[6] = byte(packet.Channels)
	binary.BigEndian.PutUint32(frame[8:12], packet.SampleRate)
	pts := packet.PTS.Microseconds()
	if pts < 0 {
		pts = 0
	}
	binary.BigEndian.PutUint64(frame[12:20], uint64(pts))
	binary.BigEndian.PutUint32(frame[20:24], uint32(len(packet.Data)))
	copy(frame[24:], packet.Data)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.RLock()
	clients := make([]*ws.Conn, 0, len(s.audioSubscribers))
	for client, enabled := range s.audioSubscribers {
		if enabled {
			clients = append(clients, client)
		}
	}
	s.mu.RUnlock()
	for _, client := range clients {
		if err := s.writeFrame(client, frame); err != nil {
			s.mu.Lock()
			delete(s.clients, client)
			delete(s.audioSubscribers, client)
			s.mu.Unlock()
			_ = client.Close()
		}
	}
	return nil
}

func (s *Server) writePacket(client *ws.Conn, packet transport.VideoPacket) error {
	frame, err := transport.MarshalVideoPacket(packet)
	if err != nil {
		return err
	}
	return s.writeFrame(client, frame)
}

func (s *Server) writeFrame(client *ws.Conn, frame []byte) error {
	_ = client.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return client.WriteMessage(ws.BinaryMessage, frame)
}

func (s *Server) updateVideoCacheLocked(packet transport.VideoPacket) {
	if sps, pps := transport.ExtractH264ParameterSets(packet.Data); len(sps) > 0 || len(pps) > 0 {
		changed := false
		if len(sps) > 0 && !bytes.Equal(s.cachedSPS, sps) {
			s.cachedSPS = append([]byte(nil), sps...)
			changed = true
		}
		if len(pps) > 0 && !bytes.Equal(s.cachedPPS, pps) {
			s.cachedPPS = append([]byte(nil), pps...)
			changed = true
		}
		// Never pair a keyframe from an old codec configuration with newly
		// observed parameter sets.
		if changed {
			s.cachedKeyFrame = nil
		}
	}
	if packet.KeyFrame {
		s.cachedKeyFrame = clonePacket(&packet)
	}
}

func (s *Server) cachedConfigLocked() *transport.VideoPacket {
	if len(s.cachedSPS) == 0 || len(s.cachedPPS) == 0 {
		return nil
	}
	data := make([]byte, 0, 8+len(s.cachedSPS)+len(s.cachedPPS))
	data = append(data, 0, 0, 0, 1)
	data = append(data, s.cachedSPS...)
	data = append(data, 0, 0, 0, 1)
	data = append(data, s.cachedPPS...)
	return &transport.VideoPacket{Data: data, Codec: "h264"}
}

func clonePacket(packet *transport.VideoPacket) *transport.VideoPacket {
	if packet == nil {
		return nil
	}
	clone := *packet
	clone.Data = append([]byte(nil), packet.Data...)
	return &clone
}

func (s *Server) Close() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for client := range s.clients {
		_ = client.Close()
		delete(s.clients, client)
		delete(s.audioSubscribers, client)
	}
	return nil
}
