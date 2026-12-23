package device

import "remote-control/server/internal/adb"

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
	Status         State        `json:"status"`
	Connected      bool         `json:"connected"`
	Serial         string       `json:"serial,omitempty"`
	ConnectionType string       `json:"connectionType,omitempty"`
	ADBState       string       `json:"adbState,omitempty"`
	ScrcpyRunning  bool         `json:"scrcpyRunning"`
	Error          string       `json:"error,omitempty"`
	Devices        []adb.Device `json:"devices"`
}
