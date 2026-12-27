package device

import (
	"remote-control/server/internal/adb"
	"remote-control/server/internal/deviceunlock"
)

type State string

const (
	StateDisconnected State = "disconnected"
	StateDetected     State = "detected"
	StateUnauthorized State = "unauthorized"
	StateConnecting   State = "connecting"
	StateConnected    State = "connected"
	StateReady        State = "ready"
	StateError        State = "error"
)

type Snapshot struct {
	Screen            *deviceunlock.Screen `json:"screen,omitempty"`
	Unlock            *deviceunlock.Result `json:"unlock,omitempty"`
	CaptureGeneration uint64               `json:"-"` // process-local capture lifecycle generation
	Status            State                `json:"status"`
	Connected         bool                 `json:"connected"`
	Serial            string               `json:"serial,omitempty"`
	DeviceID          string               `json:"deviceId,omitempty"`
	ConnectionType    string               `json:"connectionType,omitempty"`
	ADBState          string               `json:"adbState,omitempty"`
	ScrcpyRunning     bool                 `json:"scrcpyRunning"`
	AudioAvailable    bool                 `json:"audioAvailable"`
	Error             string               `json:"error,omitempty"`
	Devices           []adb.Device         `json:"devices"`
}

// WirelessConnection describes the TCP ADB endpoint enabled from USB.
type WirelessConnection struct {
	AndroidSerial string `json:"androidSerial"`
	USBSerial     string `json:"usbSerial"`
	IPAddress     string `json:"ipAddress"`
	Port          int    `json:"port"`
	TCPSerial     string `json:"tcpSerial"`
}

// WirelessTarget stores enough information to restore TCP ADB from USB after
// an Android device restart, when USB is still physically connected.
type WirelessTarget struct {
	AndroidSerial string
	USBSerial     string
	TCPSerial     string
	Port          int
}
