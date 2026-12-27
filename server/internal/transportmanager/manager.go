package transportmanager

import (
	"context"
	"errors"
	"net/http"

	"remote-control/server/internal/settings"
	"remote-control/server/internal/transport"
	rtc "remote-control/server/internal/transport/webrtc"
	ws "remote-control/server/internal/transport/websocket"
)

type Manager struct {
	settings  *settings.Manager
	hub       *transport.VideoHub
	websocket *ws.Server
	webrtc    *rtc.Server
}

func New(cfg *settings.Manager, onControl transport.ControlHandler) *Manager {
	policy := func() (bool, []string) { v := cfg.Get(); return v.OriginCheckEnabled, v.AllowedOrigins }
	hub := transport.NewVideoHub()
	return &Manager{settings: cfg, hub: hub, websocket: ws.New(policy, onControl, hub), webrtc: rtc.New(policy, onControl, hub)}
}

func (m *Manager) Mount(mux *http.ServeMux) {
	wsMux := http.NewServeMux()
	m.websocket.Mount(wsMux)
	rtcMux := http.NewServeMux()
	m.webrtc.Mount(rtcMux)
	mux.Handle("/ws", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m.settings.Get().VideoTransport != settings.WebSocket {
			http.Error(w, "websocket transport is disabled", http.StatusServiceUnavailable)
			return
		}
		wsMux.ServeHTTP(w, r)
	}))
	mux.Handle("/api/webrtc/offer", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if m.settings.Get().VideoTransport != settings.WebRTC {
			http.Error(w, "webrtc transport is disabled", http.StatusServiceUnavailable)
			return
		}
		rtcMux.ServeHTTP(w, r)
	}))
}

func (m *Manager) ViewerCount() int {
	// Include viewers that connected before an administrator switched the
	// configured transport; those sessions continue receiving the old stream.
	return m.websocket.ViewerCount() + m.webrtc.ViewerCount()
}

func (m *Manager) PublishVideo(ctx context.Context, p transport.VideoPacket) error {
	return m.hub.Publish(ctx, p)
}
func (m *Manager) PublishAudio(ctx context.Context, p transport.AudioPacket) error {
	var errs []error
	if err := m.websocket.PublishAudio(ctx, p); err != nil {
		errs = append(errs, err)
	}
	if err := m.webrtc.PublishAudio(ctx, p); err != nil {
		errs = append(errs, err)
	}
	if len(errs) == 2 {
		return errors.Join(errs...)
	}
	return nil
}
func (m *Manager) WaitVideoReady(ctx context.Context) error { return m.hub.WaitReady(ctx) }
func (m *Manager) ResetVideoCache()                         { m.hub.Reset(); m.DropSubscribers() }
func (m *Manager) DropSubscribers()                         { m.websocket.DropSubscribers(); m.webrtc.DropSubscribers() }
func (m *Manager) Close() error {
	m.ResetVideoCache()
	return errors.Join(m.websocket.Close(), m.webrtc.Close())
}

var _ transport.Server = (*Manager)(nil)

func (m *Manager) Resuming() bool      { return m.hub.Resuming() }
func (m *Manager) HideInput(hide bool) { m.hub.HideInput(hide) }

func (m *Manager) ConnectedViewers() int {
	return m.websocket.ViewerCount() + m.webrtc.ConnectedViewers()
}
