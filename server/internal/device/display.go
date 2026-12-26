package device

import (
	"context"
	"log"
	"regexp"
	"strings"
	"time"
)

const (
	displayCheckInterval    = 3 * time.Second
	displayCheckTimeout     = 2 * time.Second
	displayOffConfirmations = 2
)

type displayState uint8

const (
	displayUnknown displayState = iota
	displayOn
	displayOff
)

var (
	displayPowerStatePattern = regexp.MustCompile(`(?im)^\s*Display Power:\s*state=(ON|OFF)\b`)
	wakefulnessPattern       = regexp.MustCompile(`(?im)^\s*mWakefulness\s*=\s*(Awake|Asleep|Dozing)\b`)
)

type wakeDevice interface {
	WakeDevice(context.Context) error
}

// parseDisplayState prefers Android's explicit wakefulness state because some
// MIUI builds print Display Power as an object reference instead of state=ON/OFF.
// Dozing is treated as active AOD: the unlock executor must handle the
// AOD-to-lockscreen transition rather than treating it as an unknown display.
func parseDisplayState(output string) displayState {
	if match := wakefulnessPattern.FindStringSubmatch(output); len(match) == 2 {
		switch strings.ToLower(match[1]) {
		case "awake", "dozing":
			return displayOn
		case "asleep":
			return displayOff
		}
	}
	match := displayPowerStatePattern.FindStringSubmatch(output)
	if len(match) != 2 {
		return displayUnknown
	}
	switch strings.ToUpper(match[1]) {
	case "ON":
		return displayOn
	case "OFF":
		return displayOff
	default:
		return displayUnknown
	}
}

func (m *Manager) resetDisplayWakeState(serial string) {
	m.displayMu.Lock()
	m.displaySerial = serial
	m.displayOffCount = 0
	m.displayWakeSent = false
	m.displayMu.Unlock()
}

// observeDisplayState updates the OFF-period debounce state. The caller must
// hold displayMu. It returns true exactly once for each confirmed OFF period.
func (m *Manager) observeDisplayState(serial string, state displayState) bool {
	if m.displaySerial != serial {
		m.displaySerial = serial
		m.displayOffCount = 0
		m.displayWakeSent = false
	}
	switch state {
	case displayOn:
		m.displayOffCount = 0
		m.displayWakeSent = false
		return false
	case displayOff:
		if m.displayWakeSent {
			return false
		}
		m.displayOffCount++
		if m.displayOffCount < displayOffConfirmations {
			return false
		}
		m.displayWakeSent = true
		return true
	default:
		m.displayOffCount = 0
		return false
	}
}

// prepareDisplay runs only when starting a new capture, never when an
// additional viewer joins an existing stream. AOD/PIN handling stays inside
// the configured unlock strategy. Devices without a configured PIN remain usable.
func (m *Manager) prepareDisplay(ctx context.Context, serial, deviceID string) {
	wakeCtx, cancel := context.WithTimeout(ctx, displayCheckTimeout)
	_, err := m.adb.Shell(wakeCtx, serial, "input", "keyevent", "KEYCODE_WAKEUP")
	cancel()
	if err != nil {
		log.Printf("[device] initial wake failed: serial=%s error=%v", serial, err)
	}
	m.tryAutoUnlock(ctx, serial, deviceID)
}

func (m *Manager) sleepDisplay(ctx context.Context, serial string) error {
	if serial == "" {
		return nil
	}
	_, err := m.adb.Shell(ctx, serial, "input", "keyevent", "KEYCODE_SLEEP")
	return err
}

func (m *Manager) tryAutoUnlock(ctx context.Context, serial, deviceID string) {
	if m.unlocker == nil || deviceID == "" {
		return
	}
	// Do not send a PIN to a transport whose identity has changed.
	if !m.verifySelector(ctx, serial, deviceID) {
		return
	}
	unlockCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := m.unlocker.CheckAndUnlock(unlockCtx, serial, deviceID); err != nil && ctx.Err() == nil {
		log.Printf("[device] automatic unlock failed: device_id=%s error=%v", deviceID, err)
	}
}

// checkDisplayAndWake monitors the selected Scrcpy session. The unlock
// executor handles Dozing/AOD itself, including the MIUI second POWER press.
func (m *Manager) checkDisplayAndWake(ctx context.Context, serial string) {
	if serial == "" || m.adb == nil || m.scrcpy == nil || !m.scrcpy.Running() {
		return
	}

	m.displayMu.Lock()
	defer m.displayMu.Unlock()

	m.mu.RLock()
	selected := m.selected
	deviceID := m.selectedDeviceID
	ready := m.status == StateReady || m.status == StateConnecting
	m.mu.RUnlock()
	if selected != serial || !ready || !m.scrcpy.Running() {
		return
	}

	checkCtx, cancel := context.WithTimeout(ctx, displayCheckTimeout)
	output, err := m.adb.Shell(checkCtx, serial, "dumpsys", "power")
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[device] display state check failed: serial=%s error=%v", serial, err)
		}
		m.displayOffCount = 0
		return
	}

	state := parseDisplayState(string(output))
	if state == displayOn {
		m.observeDisplayState(serial, state)
		m.tryAutoUnlock(ctx, serial, deviceID)
		return
	}
	if state != displayOff || !m.observeDisplayState(serial, state) {
		return
	}

	waker, ok := m.scrcpy.(wakeDevice)
	if !ok {
		log.Printf("[device] display is OFF but Scrcpy wake is unavailable: serial=%s", serial)
		return
	}

	wakeCtx, wakeCancel := context.WithTimeout(ctx, displayCheckTimeout)
	err = waker.WakeDevice(wakeCtx)
	wakeCancel()
	if err != nil {
		m.displayWakeSent = false
		m.displayOffCount = 0
		log.Printf("[device] automatic wake failed: serial=%s error=%v", serial, err)
		return
	}
	log.Printf("[device] automatic wake requested: serial=%s", serial)
}
