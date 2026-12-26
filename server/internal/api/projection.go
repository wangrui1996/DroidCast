package api

import (
	"context"
	"log"
	"net/http"
	"time"

	"remote-control/server/internal/device"
)

const projectionIdleGrace = 5 * time.Second
const projectionJoinTimeout = 30 * time.Second

func (s *Server) projectionViewers() int {
	if s.transport == nil {
		return 0
	}
	return s.transport.ViewerCount()
}

// Admission spans authorization and transport registration, preventing idle cleanup
// from racing a new subscriber. WebSocket handlers live until the socket closes.
func (s *Server) projectionTransport(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.projectionMu.Lock()
		snap := s.deviceManager.Status()
		if !snap.Connected || !snap.ScrcpyRunning || snap.Status != device.StateReady {
			s.projectionMu.Unlock()
			writeJSON(w, 409, map[string]string{"error": "no active projection"})
			return
		}
		s.projectionAdmissions++
		s.projectionMu.Unlock()
		defer func() {
			s.projectionMu.Lock()
			defer s.projectionMu.Unlock()
			s.projectionAdmissions--
			if s.projectionAdmissions == 0 && s.projectionViewers() == 0 {
				s.projectionDeadline = time.Now().Add(projectionIdleGrace)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) stopProjection(ctx context.Context) error {
	err := s.deviceManager.Disconnect(ctx)
	if s.transport != nil {
		s.transport.ResetVideoCache()
	}
	s.projectionDeadline = time.Time{}
	return err
}

// RunProjectionLifecycle shares one idle policy across both transports.
func (s *Server) RunProjectionLifecycle(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			s.checkProjectionIdle(now)
		}
	}
}
func (s *Server) checkProjectionIdle(now time.Time) {
	s.projectionMu.Lock()
	defer s.projectionMu.Unlock()
	snap := s.deviceManager.Status()
	if snap.Status == device.StateConnecting {
		s.projectionDeadline = now.Add(projectionJoinTimeout)
		return
	}
	if !snap.Connected {
		if s.projectionViewers() > 0 {
			s.transport.DropSubscribers()
		}
		s.projectionDeadline = time.Time{}
		return
	}
	// Reset the join grace after a capture restart (including USB/TCP
	// failover). Scrcpy resets video cache and may drop existing subscriptions.
	if snap.CaptureGeneration != s.projectionGeneration {
		s.projectionGeneration = snap.CaptureGeneration
		s.projectionDeadline = now.Add(projectionJoinTimeout)
	}
	if !snap.ScrcpyRunning && s.transport != nil {
		s.transport.DropSubscribers()
	}
	if s.projectionAdmissions > 0 || s.projectionViewers() > 0 {
		s.projectionDeadline = now.Add(projectionIdleGrace)
		return
	}
	if s.projectionDeadline.IsZero() {
		s.projectionDeadline = now.Add(projectionIdleGrace)
		return
	}
	if now.Before(s.projectionDeadline) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.stopProjection(ctx); err != nil {
		log.Printf("[projection] cleanup: %v", err)
	}
}
