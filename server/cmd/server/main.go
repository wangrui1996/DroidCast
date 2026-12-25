package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"remote-control/server/internal/accounts"
	"remote-control/server/internal/adb"
	"remote-control/server/internal/adbkeys"
	"remote-control/server/internal/api"
	"remote-control/server/internal/config"
	"remote-control/server/internal/device"
	"remote-control/server/internal/scrcpy"
	"remote-control/server/internal/settings"
	"remote-control/server/internal/transport"
	"remote-control/server/internal/transportmanager"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cfg.DatabasePath), 0750); err != nil {
		log.Fatalf("create database directory: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	store, err := settings.Open(ctx, cfg.DatabasePath, cfg.AdminToken)
	if err != nil {
		log.Fatalf("open settings database: %v", err)
	}
	defer store.Close()
	accountStore, err := accounts.Open(cfg.DatabasePath)
	if err != nil {
		log.Fatalf("open account database: %v", err)
	}
	defer accountStore.Close()
	initial, err := store.Load(ctx)
	if err != nil {
		log.Fatalf("load system settings: %v", err)
	}
	runtimeSettings := settings.NewManager(store, initial)
	var scrcpyAdapter *scrcpy.Adapter
	t := transportmanager.New(runtimeSettings, func(ctx context.Context, ev transport.ControlEvent) error {
		if scrcpyAdapter == nil {
			return errors.New("Scrcpy adapter is not initialized")
		}
		return scrcpyAdapter.SendControl(ctx, ev)
	})

	keys, err := adbkeys.Open(cfg.DatabasePath)
	if err != nil {
		log.Fatalf("open ADB key manager: %v", err)
	}
	defer keys.Close()
	adbClient := adb.New(cfg.ADBPath)
	adbClient.VendorKeyDir = keys.Dir()
	// Ensure an already-running local daemon also receives the managed key directory.
	adbCtx, adbCancel := context.WithTimeout(ctx, 15*time.Second)
	err = adbClient.RestartServer(adbCtx)
	adbCancel()
	if err != nil {
		log.Fatalf("initialize managed ADB server: %v", err)
	}
	scrcpyAdapter = scrcpy.New(adbClient, cfg.ScrcpyVersion, cfg.ScrcpyServerPath)
	scrcpyAdapter.SetVideoPublisher(t.PublishVideo)
	scrcpyAdapter.SetVideoLifecycle(t.ResetVideoCache, t.WaitVideoReady)
	scrcpyAdapter.SetAudioPublisher(t.PublishAudio)
	devices := device.NewManager(adbClient, scrcpyAdapter, cfg.DeviceSerial, cfg.DeviceMode, cfg.DeviceMonitorInterval)
	devices.SetAutoUnlockProvider(accountStore)
	devices.SetNetworkDiscovery(func() (string, int) { v := runtimeSettings.Get(); return v.NetworkScanCIDR, v.NetworkScanPort })
	wirelessDevices, err := accountStore.ListWirelessDevices(ctx)
	if err != nil {
		log.Fatalf("load saved wireless ADB devices: %v", err)
	}
	wirelessTargets := make([]device.WirelessTarget, 0, len(wirelessDevices))
	for _, wireless := range wirelessDevices {
		wirelessTargets = append(wirelessTargets, device.WirelessTarget{
			AndroidSerial: wireless.AndroidSerial,
			USBSerial:     wireless.USBSerial,
			TCPSerial:     wireless.TCPSerial,
			Port:          wireless.Port,
		})
	}
	devices.SetReconnectTargets(wirelessTargets)
	if err := devices.Start(ctx); err != nil {
		log.Fatalf("start device manager: %v", err)
	}
	// When a TCP-only endpoint exposes its Android serial, migrate any
	// previous grants/defaults keyed by the endpoint IP:port to that identity.
	deviceAliases := make(map[string]string)
	for _, d := range devices.Status().Devices {
		if !d.IdentityVerified || d.Serial == "" {
			continue
		}
		for _, alias := range []string{d.ActiveSerial, d.USBSerial, d.TCPSerial} {
			if alias != "" && alias != d.Serial {
				deviceAliases[alias] = d.Serial
			}
		}
	}
	if err := accountStore.MigrateDeviceIDs(ctx, deviceAliases); err != nil {
		log.Fatalf("migrate verified device identities: %v", err)
	}

	app := api.New(cfg, t, devices, runtimeSettings, accountStore)
	app.SetADBKeys(keys, devices.RestartADB)
	go app.RunProjectionLifecycle(ctx)
	srv := &http.Server{Addr: cfg.Addr, Handler: app.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
		_ = t.Close()
		_ = devices.Close()
	}()
	log.Printf("remote framework listening on %s (transport=%s, origin_check=%t, adb=%s)", cfg.Addr, initial.VideoTransport, initial.OriginCheckEnabled, cfg.ADBPath)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
