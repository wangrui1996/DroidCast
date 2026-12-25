package websocket

import (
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

type clientState struct {
	conn    *ws.Conn
	writeMu sync.Mutex
	audio   bool // protected by Server.mu
}

type Server struct {
	upgrader  ws.Upgrader
	onControl transport.ControlHandler
	mu        sync.RWMutex
	clients   map[*ws.Conn]*clientState
	hub       *transport.VideoHub
	closed    bool
}

func New(originPolicy security.OriginPolicy, onControl transport.ControlHandler, hub *transport.VideoHub) *Server {
	return &Server{
		upgrader: ws.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin: func(r *http.Request) bool {
				enabled, allowed := originPolicy()
				return security.CheckOrigin(r, enabled, allowed)
			},
		},
		onControl: onControl,
		hub:       hub,
		clients:   make(map[*ws.Conn]*clientState),
	}
}

func (s *Server) Mount(mux *http.ServeMux) { mux.HandleFunc("/ws", s.handle) }

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	c, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = c.Close()
		return
	}
	client := &clientState{conn: c}
	s.clients[c] = client
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.clients, c)
		s.mu.Unlock()
		s.hub.Unsubscribe(c)
		_ = c.Close()
	}()
	active := func() bool { s.mu.RLock(); defer s.mu.RUnlock(); _, ok := s.clients[c]; return ok }
	count, err := s.hub.Subscribe(c, active, func(p transport.VideoPacket) error {
		return s.writePacket(client, p)
	}, func() { _ = c.Close() })
	if err != nil {
		log.Printf("[websocket] video subscription failed: %v", err)
		return
	}
	log.Printf("[websocket] video subscriber connected (replay_packets=%d)", count)

	c.SetReadLimit(1 << 20)
	_ = c.SetReadDeadline(time.Now().Add(90 * time.Second))
	c.SetPongHandler(func(string) error {
		return c.SetReadDeadline(time.Now().Add(90 * time.Second))
	})

	heartbeatDone := make(chan struct{})
	defer close(heartbeatDone)
	go func() {
		ticker := time.NewTicker(25 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatDone:
				return
			case <-ticker.C:
				if err := c.WriteControl(ws.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
					_ = c.Close()
					return
				}
			}
		}
	}()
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
			if current := s.clients[c]; current != nil {
				current.audio = command.Action == "subscribe"
			}
			s.mu.Unlock()
			continue
		}
		var event transport.ControlEvent
		if err := json.Unmarshal(data, &event); err != nil {
			log.Printf("[websocket] invalid control event: %v", err)
			continue
		}
		if active() && s.onControl != nil {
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

func (s *Server) PublishAudio(ctx context.Context, packet transport.AudioPacket) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if packet.Codec != "opus" || len(packet.Data) == 0 {
		return errors.New("unsupported or empty audio packet")
	}
	s.mu.RLock()
	clients := make([]*clientState, 0, len(s.clients))
	for _, client := range s.clients {
		if client.audio {
			clients = append(clients, client)
		}
	}
	s.mu.RUnlock()
	if len(clients) == 0 {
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

	for _, client := range clients {
		if err := s.writeFrame(client, frame); err != nil {
			_ = client.conn.Close()
		}
	}
	return nil
}

func (s *Server) writePacket(client *clientState, packet transport.VideoPacket) error {
	frame, err := transport.MarshalVideoPacket(packet)
	if err != nil {
		return err
	}
	return s.writeFrame(client, frame)
}

func (s *Server) writeFrame(client *clientState, frame []byte) error {
	client.writeMu.Lock()
	defer client.writeMu.Unlock()
	_ = client.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return client.conn.WriteMessage(ws.BinaryMessage, frame)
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
	old := s.clients
	s.clients = make(map[*ws.Conn]*clientState)
	s.mu.Unlock()
	for c := range old {
		_ = c.Close()
		s.hub.Unsubscribe(c)
	}
}
