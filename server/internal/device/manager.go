package device

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"remote-control/server/internal/adb"
)

type Scrcpy interface {
	Start(context.Context, string) error
	Stop() error
	Running() bool
}

type Manager struct {
	adb             adb.Client
	scrcpy          Scrcpy
	preferredSerial string
	mode            string
	monitorInterval time.Duration

	// Serialize the full connect lifecycle so concurrent browser requests
	// cannot start multiple Scrcpy servers for the same device.
	connectMu sync.Mutex
	mu        sync.RWMutex
	devices   []adb.Device
	selected  string
	status    State
	lastError string
	cancel    context.CancelFunc
	started   bool
}

func NewManager(client adb.Client, scrcpy Scrcpy, preferredSerial, mode string, interval time.Duration) *Manager {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	if mode == "" {
		mode = "auto"
	}
	return &Manager{
		adb: client, scrcpy: scrcpy, preferredSerial: preferredSerial,
		mode: mode, monitorInterval: interval, status: StateDisconnected,
	}
}

func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return nil
	}
	m.started = true
	monitorCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	m.mu.Unlock()

	log.Printf("[device] initializing ADB (path=%q, mode=%s, preferred_serial=%q)",
		m.adbPath(), m.mode, m.preferredSerial)

	// Start the daemon explicitly. This is important in containers, where the
	// host's ADB server and the container's ADB server are separate instances.
	startCtx, startCancel := context.WithTimeout(ctx, 10*time.Second)
	err := m.adb.StartServer(startCtx)
	startCancel()
	if err != nil {
		cancel()
		m.mu.Lock()
		m.started = false
		m.cancel = nil
		m.status = StateError
		m.lastError = err.Error()
		m.mu.Unlock()
		return fmt.Errorf("start ADB server: %w", err)
	}
	log.Printf("[device] ADB server is ready")

	// Take an initial snapshot before the HTTP server starts accepting requests.
	scanCtx, scanCancel := context.WithTimeout(ctx, 10*time.Second)
	list, err := m.adb.Devices(scanCtx)
	scanCancel()
	if err != nil {
		cancel()
		m.mu.Lock()
		m.started = false
		m.cancel = nil
		m.status = StateError
		m.lastError = err.Error()
		m.mu.Unlock()
		return fmt.Errorf("initial ADB device scan: %w", err)
	}
	m.updateDevices(list)
	log.Printf("[device] initial ADB scan completed: %d device(s)", len(list))
	if len(list) == 0 {
		log.Printf("[device] no Android devices detected; waiting for devices")
	}

	go m.monitor(monitorCtx)
	return nil
}

// adbPath is intentionally kept behind a small helper so manager startup logs
// do not need to know the concrete ADB client implementation.
func (m *Manager) adbPath() string {
	if client, ok := m.adb.(interface{ ExecutablePath() string }); ok {
		return client.ExecutablePath()
	}
	return "configured"
}

func (m *Manager) monitor(ctx context.Context) {
	ticker := time.NewTicker(m.monitorInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Printf("[device] ADB device monitor stopped")
			return
		case <-ticker.C:
			scanCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			list, err := m.adb.Devices(scanCtx)
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					m.mu.Lock()
					m.lastError = err.Error()
					m.mu.Unlock()
					log.Printf("[device] ADB device scan failed: %v", err)
				}
				continue
			}
			m.updateDevices(list)
		}
	}
}

func (m *Manager) updateDevices(list []adb.Device) {
	m.mu.Lock()
	previous := make(map[string]string, len(m.devices))
	for _, d := range m.devices {
		previous[d.Serial] = d.State
	}
	m.devices = append([]adb.Device(nil), list...)
	selected := m.selected

	var found *adb.Device
	for i := range m.devices {
		if m.devices[i].Serial == selected {
			d := m.devices[i]
			found = &d
			break
		}
	}

	if selected != "" && found == nil {
		m.status = StateDisconnected
		m.lastError = "ADB device disconnected"
	} else if selected == "" && m.status != StateError {
		hasReady, hasUnauthorized := false, false
		for _, d := range list {
			if d.State == "device" && m.allowedType(d) {
				hasReady = true
			}
			if d.State == "unauthorized" && m.allowedType(d) {
				hasUnauthorized = true
			}
		}
		switch {
		case hasReady:
			m.status = StateDetected
			m.lastError = ""
		case hasUnauthorized:
			m.status = StateUnauthorized
			m.lastError = "authorize this computer on the Android device"
		case len(list) > 0:
			m.status = StateDetected
		default:
			m.status = StateDisconnected
		}
	}

	var added, changed, removed []string
	current := make(map[string]bool, len(list))
	for _, d := range list {
		current[d.Serial] = true
		oldState, existed := previous[d.Serial]
		if !existed {
			added = append(added, fmt.Sprintf("%s(state=%s, model=%s, connection=%s)", d.Serial, d.State, d.Model, d.ConnectionType))
		} else if oldState != d.State {
			changed = append(changed, fmt.Sprintf("%s: %s -> %s", d.Serial, oldState, d.State))
		}
	}
	for serial := range previous {
		if !current[serial] {
			removed = append(removed, serial)
		}
	}
	shouldStopScrcpy := selected != "" && found == nil
	m.mu.Unlock()

	for _, item := range added {
		log.Printf("[device] ADB device discovered: %s", item)
	}
	for _, item := range changed {
		log.Printf("[device] ADB device state changed: %s", item)
	}
	for _, serial := range removed {
		log.Printf("[device] ADB device disappeared: %s", serial)
	}

	if shouldStopScrcpy && m.scrcpy != nil {
		// Serialize device-loss cleanup with Connect/Disconnect. The monitor
		// may have observed a stale scan while a new connection is starting.
		m.connectMu.Lock()
		m.mu.RLock()
		stillSelected := m.selected == selected
		m.mu.RUnlock()
		if stillSelected {
			log.Printf("[device] selected device %s disconnected; stopping scrcpy", selected)
			_ = m.scrcpy.Stop()
			m.mu.Lock()
			if m.selected == selected {
				m.selected = ""
			}
			m.mu.Unlock()
		}
		m.connectMu.Unlock()
	}
}

func (m *Manager) Status() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status == StateReady && m.scrcpy != nil && !m.scrcpy.Running() {
		m.status = StateError
		m.lastError = "scrcpy video/control stream stopped"
		if source, ok := m.scrcpy.(interface{ LastError() error }); ok {
			if err := source.LastError(); err != nil {
				m.lastError = err.Error()
			}
		}
	}
	result := Snapshot{
		Status:        m.status,
		Connected:     m.selected != "",
		Serial:        m.selected,
		ScrcpyRunning: m.scrcpy != nil && m.scrcpy.Running(),
		Error:         m.lastError,
		Devices:       append([]adb.Device(nil), m.devices...),
	}
	for _, d := range m.devices {
		if d.Serial == m.selected {
			result.ConnectionType = d.ConnectionType
			result.ADBState = d.State
			break
		}
	}
	return result
}

func (m *Manager) Connect(ctx context.Context, serial string) error {
	m.connectMu.Lock()
	defer m.connectMu.Unlock()

	log.Printf("[device] connect requested (serial=%q, mode=%s)", serial, m.mode)

	m.mu.Lock()
	// Prefer the currently selected device when the caller omits serial.
	if serial == "" && m.selected != "" {
		serial = m.selected
	}
	if m.selected != "" && serial != m.selected {
		m.mu.Unlock()
		return errors.New("another Android device is already connected")
	}
	if m.selected != "" && m.status == StateReady && m.scrcpy != nil && m.scrcpy.Running() {
		m.mu.Unlock()
		log.Printf("[device] reusing existing scrcpy session: serial=%s", serial)
		return nil
	}
	if serial == "" {
		serial = m.preferredSerial
	}
	devices := append([]adb.Device(nil), m.devices...)
	m.mu.Unlock()

	if serial == "" {
		candidates := make([]adb.Device, 0, len(devices))
		for _, d := range devices {
			if d.State == "device" && m.allowedType(d) {
				candidates = append(candidates, d)
			}
		}
		if len(candidates) == 0 {
			return errors.New("no authorized Android device found")
		}
		if len(candidates) > 1 {
			return errors.New("multiple Android devices found; specify serial")
		}
		serial = candidates[0].Serial
	}

	var selected *adb.Device
	for i := range devices {
		if devices[i].Serial == serial {
			d := devices[i]
			selected = &d
			break
		}
	}
	if selected == nil && strings.Contains(serial, ":") && (m.mode == "auto" || m.mode == "tcp") {
		if err := m.adb.Connect(ctx, serial); err != nil {
			return err
		}
		d, err := adb.WaitForDevice(ctx, m.adb, serial, 10*time.Second)
		if err != nil {
			return err
		}
		selected = &d
	}
	if selected == nil {
		return fmt.Errorf("ADB device %q was not found", serial)
	}
	if !m.allowedType(*selected) {
		return fmt.Errorf("device %q is not allowed by DEVICE_MODE=%s", serial, m.mode)
	}
	if selected.State == "unauthorized" {
		m.mu.Lock()
		m.status = StateUnauthorized
		m.lastError = "authorize this computer on the Android device"
		m.mu.Unlock()
		return errors.New("ADB device is unauthorized; unlock the phone and accept the USB debugging prompt")
	}
	if selected.State != "device" {
		return fmt.Errorf("ADB device %q is not ready (state=%s)", serial, selected.State)
	}

	m.mu.Lock()
	m.status, m.lastError = StateConnecting, ""
	m.mu.Unlock()

	if m.scrcpy == nil {
		m.mu.Lock()
		m.status, m.selected, m.lastError = StateConnected, serial, ""
		m.mu.Unlock()
		log.Printf("[device] Android device connected: serial=%s", serial)
		return nil
	}

	log.Printf("[device] starting scrcpy-server: serial=%s", serial)
	if err := m.scrcpy.Start(ctx, serial); err != nil {
		log.Printf("[device] scrcpy-server startup failed: serial=%s error=%v", serial, err)
		m.mu.Lock()
		m.selected = ""
		m.status, m.lastError = StateError, err.Error()
		m.mu.Unlock()
		return err
	}

	m.mu.Lock()
	m.selected, m.status, m.lastError = serial, StateReady, ""
	m.mu.Unlock()
	log.Printf("[device] device is ready: serial=%s", serial)
	return nil
}

func (m *Manager) allowedType(d adb.Device) bool {
	switch m.mode {
	case "usb":
		return d.ConnectionType == "usb"
	case "tcp":
		return d.ConnectionType == "tcp"
	default:
		return true
	}
}

func (m *Manager) Disconnect(ctx context.Context) error {
	m.connectMu.Lock()
	defer m.connectMu.Unlock()

	log.Printf("[device] disconnect requested")
	m.mu.Lock()
	serial := m.selected
	m.mu.Unlock()
	if m.scrcpy != nil {
		if err := m.scrcpy.Stop(); err != nil {
			return err
		}
	}
	if serial != "" && strings.Contains(serial, ":") {
		if err := m.adb.Disconnect(ctx, serial); err != nil {
			return err
		}
	}
	m.mu.Lock()
	m.selected = ""
	m.lastError = ""
	m.status = StateDisconnected
	for _, d := range m.devices {
		if d.State == "device" {
			m.status = StateDetected
			break
		}
	}
	m.mu.Unlock()
	if serial != "" {
		log.Printf("[device] device disconnected: serial=%s", serial)
	}
	return nil
}

func (m *Manager) Close() error {
	m.connectMu.Lock()
	defer m.connectMu.Unlock()

	m.mu.Lock()
	cancel := m.cancel
	m.cancel = nil
	m.started = false
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if m.scrcpy != nil {
		return m.scrcpy.Stop()
	}
	return nil
}
