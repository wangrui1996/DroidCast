package api

import (
	"encoding/json"
	"net/http"

	"remote-control/server/internal/config"
	"remote-control/server/internal/device"
	"remote-control/server/internal/transport"
)

type Server struct {
	cfg           config.Config
	transport     transport.Server
	deviceManager device.HTTPManager
}

func New(cfg config.Config, t transport.Server, manager device.HTTPManager) *Server {
	return &Server{cfg: cfg, transport: t, deviceManager: manager}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"transport":      s.cfg.Transport,
			"videoCodec":     "h264",
			"controlEnabled": true,
			"deviceEnabled":  s.deviceManager != nil,
		})
	})
	if s.deviceManager != nil {
		device.MountHTTP(mux, s.deviceManager)
	}
	s.transport.Mount(mux)
	mux.Handle("/", http.FileServer(http.Dir("./web/dist")))
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}
