package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"remote-control/server/internal/adb"
	"remote-control/server/internal/api"
	"remote-control/server/internal/config"
	"remote-control/server/internal/device"
	"remote-control/server/internal/scrcpy"
	"remote-control/server/internal/transport"
	rtc "remote-control/server/internal/transport/webrtc"
	ws "remote-control/server/internal/transport/websocket"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}

	var scrcpyAdapter *scrcpy.Adapter
	onControl := func(ctx context.Context, ev transport.ControlEvent) error {
		if scrcpyAdapter == nil {
			return errors.New("Scrcpy adapter is not initialized")
		}
		return scrcpyAdapter.SendControl(ctx, ev)
	}

	var t transport.Server
	switch cfg.Transport {
	case config.WebSocket:
		t = ws.New(cfg.OriginCheckEnabled, cfg.AllowedOrigin, onControl)
	case config.WebRTC:
		t = rtc.New(cfg.OriginCheckEnabled, cfg.AllowedOrigin, onControl)
	default:
		log.Fatal("unsupported transport")
	}

	adbClient := adb.New(cfg.ADBPath)
	scrcpyAdapter = scrcpy.New(adbClient, cfg.ScrcpyPath, cfg.ScrcpyServerPath)
	scrcpyAdapter.SetVideoPublisher(t.PublishVideo)
	devices := device.NewManager(adbClient, scrcpyAdapter, cfg.DeviceSerial, cfg.DeviceMode, cfg.DeviceMonitorInterval)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := devices.Start(ctx); err != nil {
		log.Fatalf("start device manager: %v", err)
	}

	app := api.New(cfg, t, devices)
	srv := &http.Server{Addr: cfg.Addr, Handler: app.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
		_ = devices.Close()
		_ = t.Close()
	}()

	log.Printf("remote framework listening on %s (transport=%s, origin_check=%t, adb=%s, device_mode=%s)",
		cfg.Addr, cfg.Transport, cfg.OriginCheckEnabled, cfg.ADBPath, cfg.DeviceMode)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
