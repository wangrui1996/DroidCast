package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Transport string

const (
	WebSocket Transport = "websocket"
	WebRTC    Transport = "webrtc"
)

type Config struct {
	Addr               string
	Transport          Transport
	AllowedOrigin      string
	OriginCheckEnabled bool

	ADBPath               string
	DeviceSerial          string
	DeviceMode            string
	DeviceMonitorInterval time.Duration

	ScrcpyPath       string
	ScrcpyServerPath string
}

func Load() (Config, error) {
	t := Transport(strings.ToLower(strings.TrimSpace(os.Getenv("VIDEO_TRANSPORT"))))
	if t == "" {
		t = WebSocket
	}
	if t != WebSocket && t != WebRTC {
		return Config{}, fmt.Errorf("unsupported VIDEO_TRANSPORT %q (supported: websocket, webrtc)", t)
	}

	addr := strings.TrimSpace(os.Getenv("LISTEN_ADDR"))
	if addr == "" {
		addr = ":8080"
	}

	originCheckEnabled := true
	if value := strings.TrimSpace(os.Getenv("ORIGIN_CHECK_ENABLED")); value != "" {
		parsed, err := strconv.ParseBool(value)
		if err != nil {
			return Config{}, fmt.Errorf("invalid ORIGIN_CHECK_ENABLED %q: %w", value, err)
		}
		originCheckEnabled = parsed
	}

	deviceMode := strings.ToLower(strings.TrimSpace(os.Getenv("DEVICE_MODE")))
	if deviceMode == "" {
		deviceMode = "auto"
	}
	if deviceMode != "auto" && deviceMode != "usb" && deviceMode != "tcp" {
		return Config{}, fmt.Errorf("invalid DEVICE_MODE %q (supported: auto, usb, tcp)", deviceMode)
	}

	monitorInterval := 2 * time.Second
	if value := strings.TrimSpace(os.Getenv("ADB_MONITOR_INTERVAL")); value != "" {
		parsed, err := time.ParseDuration(value)
		if err != nil || parsed < 500*time.Millisecond {
			return Config{}, fmt.Errorf("invalid ADB_MONITOR_INTERVAL %q (minimum 500ms)", value)
		}
		monitorInterval = parsed
	}

	adbPath := strings.TrimSpace(os.Getenv("ADB_PATH"))
	if adbPath == "" {
		adbPath = "adb"
	}

	scrcpyPath := strings.TrimSpace(os.Getenv("SCRCPY_PATH"))
	if scrcpyPath == "" {
		scrcpyPath = "scrcpy"
	}

	return Config{
		Addr:                  addr,
		Transport:             t,
		AllowedOrigin:         strings.TrimSpace(os.Getenv("ALLOWED_ORIGIN")),
		OriginCheckEnabled:    originCheckEnabled,
		ADBPath:               adbPath,
		DeviceSerial:          strings.TrimSpace(os.Getenv("ADB_SERIAL")),
		DeviceMode:            deviceMode,
		DeviceMonitorInterval: monitorInterval,
		ScrcpyPath:            scrcpyPath,
		ScrcpyServerPath:      strings.TrimSpace(os.Getenv("SCRCPY_SERVER_PATH")),
	}, nil
}
