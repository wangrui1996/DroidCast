// Package deviceunlock implements guarded Android Keyguard automation.
package deviceunlock

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Shell interface {
	Shell(context.Context, string, ...string) ([]byte, error)
}

type PINProvider interface {
	DevicePIN(context.Context, string) (string, error)
}

type displayState uint8

const (
	displayUnknown displayState = iota
	displayOn
	displayOff
)

type lockState uint8

const (
	lockUnknown lockState = iota
	lockLocked
	lockUnlocked
)

type wakefulness uint8

const (
	wakeUnknown wakefulness = iota
	wakeAwake
	wakeDozing
	wakeAsleep
)

type aodState uint8

const (
	aodUnknown aodState = iota
	aodVisible
	aodHidden
)

type androidState struct {
	display displayState
	lock    lockState
	wake    wakefulness
	aod     aodState
	secure  bool
}

type Executor struct {
	adb       Shell
	pins      PINProvider
	mu        sync.Mutex
	attempted map[string]bool
}

func New(adb Shell, pins PINProvider) *Executor {
	return &Executor{adb: adb, pins: pins, attempted: make(map[string]bool)}
}

var (
	displayOnRE   = regexp.MustCompile(`(?im)^\s*Display Power:\s*state=ON\b`)
	displayOffRE  = regexp.MustCompile(`(?im)^\s*Display Power:\s*state=OFF\b`)
	wakeRE        = regexp.MustCompile(`(?im)^\s*mWakefulness\s*=\s*(Awake|Asleep|Dozing)\b`)
	monitorLockRE = regexp.MustCompile(`(?im)^\s*mIsShowing\s*=\s*(true|false)\b`)
	lockTrueRE    = regexp.MustCompile(`(?im)^\s*(?:isKeyguardShowing|mIsShowing|mShowingLockscreen|mKeyguardShowing|showingAndNotOccluded|showing)\s*=\s*true\b`)
	lockFalseRE   = regexp.MustCompile(`(?im)^\s*(?:isKeyguardShowing|mIsShowing|mShowingLockscreen|mKeyguardShowing|showingAndNotOccluded|showing)\s*=\s*false\b`)
	aodTrueRE     = regexp.MustCompile(`(?im)^\s*mDreamingLockscreen\s*=\s*true\b`)
	aodFalseRE    = regexp.MustCompile(`(?im)^\s*mDreamingLockscreen\s*=\s*false\b`)
	secureRE      = regexp.MustCompile(`(?im)^\s*secure\s*=\s*true\b`)
	sizeRE        = regexp.MustCompile(`(?m)(?:Physical|Override) size:\s*(\d+)x(\d+)`)
)

func parseWakefulness(s string) wakefulness {
	match := wakeRE.FindStringSubmatch(s)
	if len(match) != 2 {
		return wakeUnknown
	}
	switch strings.ToLower(match[1]) {
	case "awake":
		return wakeAwake
	case "dozing":
		return wakeDozing
	case "asleep":
		return wakeAsleep
	default:
		return wakeUnknown
	}
}

func parseDisplay(s string) displayState {
	switch parseWakefulness(s) {
	case wakeAwake, wakeDozing:
		return displayOn
	case wakeAsleep:
		return displayOff
	}
	switch {
	case displayOnRE.MatchString(s):
		return displayOn
	case displayOffRE.MatchString(s):
		return displayOff
	default:
		return displayUnknown
	}
}

func parseLockState(s string) lockState {
	// MIUI can keep showingAndNotOccluded=true after unlock. Prefer the
	// explicit KeyguardStateMonitor state over that derived field.
	if match := monitorLockRE.FindStringSubmatch(s); len(match) == 2 {
		if strings.EqualFold(match[1], "true") {
			return lockLocked
		}
		return lockUnlocked
	}
	if lockTrueRE.MatchString(s) {
		return lockLocked
	}
	if lockFalseRE.MatchString(s) {
		return lockUnlocked
	}
	return lockUnknown
}

func parseAODState(s string) aodState {
	// mDreamingLockscreen is the MIUI-specific signal distinguishing AOD /
	// lockscreen dream from the normal interactive lockscreen.
	if aodTrueRE.MatchString(s) {
		return aodVisible
	}
	if aodFalseRE.MatchString(s) {
		return aodHidden
	}
	return aodUnknown
}

func (e *Executor) shell(ctx context.Context, serial string, args ...string) (string, error) {
	out, err := e.adb.Shell(ctx, serial, args...)
	return string(out), err
}

func (e *Executor) inspect(ctx context.Context, serial string) (androidState, error) {
	power, err := e.shell(ctx, serial, "dumpsys", "power")
	if err != nil {
		return androidState{}, fmt.Errorf("read Android power state: %w", err)
	}
	policy, policyErr := e.shell(ctx, serial, "dumpsys", "window", "policy")
	if policyErr != nil {
		return androidState{display: parseDisplay(power), wake: parseWakefulness(power)}, fmt.Errorf("read Android WindowManager policy: %w", policyErr)
	}
	// MIUI versions do not always print mDreamingLockscreen in the policy
	// subsection. Read the full WindowManager dump as a fallback for the AOD
	// discriminator, while keeping policy as the primary Keyguard source.
	window := policy
	if parseAODState(window) == aodUnknown {
		if fullWindow, fullErr := e.shell(ctx, serial, "dumpsys", "window"); fullErr == nil {
			window += "\n" + fullWindow
		}
	}
	return androidState{
		display: parseDisplay(power),
		wake:    parseWakefulness(power),
		lock:    parseLockState(window),
		aod:     parseAODState(window),
		secure:  secureRE.MatchString(window),
	}, nil
}

func (e *Executor) keyevent(ctx context.Context, serial, code string) error {
	_, err := e.shell(ctx, serial, "input", "keyevent", code)
	return err
}

func waitContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (e *Executor) waitFor(ctx context.Context, serial string, timeout time.Duration, accept func(androidState) bool) (androidState, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		state, err := e.inspect(ctx, serial)
		if err == nil && accept(state) {
			return state, nil
		}
		select {
		case <-ctx.Done():
			return androidState{}, ctx.Err()
		case <-deadline.C:
			if err != nil {
				return androidState{}, err
			}
			return androidState{}, errors.New("timed out waiting for Android lockscreen state")
		case <-ticker.C:
		}
	}
}

func (e *Executor) resetAttempt(deviceID string) {
	e.mu.Lock()
	delete(e.attempted, deviceID)
	e.mu.Unlock()
}

func (e *Executor) reserveAttempt(deviceID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.attempted[deviceID] {
		return false
	}
	e.attempted[deviceID] = true
	return true
}

func validatePIN(pin string) error {
	if len(pin) < 4 || len(pin) > 16 {
		return errors.New("stored device PIN has an invalid length")
	}
	for _, r := range pin {
		if r < '0' || r > '9' {
			return errors.New("stored device PIN is not numeric")
		}
	}
	return nil
}

// activateMIUILockscreen follows the field-tested Xiaomi sequence:
// KEYCODE_WAKEUP exits sleep into AOD, then KEYCODE_POWER exits AOD into the
// normal interactive lockscreen. POWER is sent only when MIUI explicitly
// reports mDreamingLockscreen=true; it is never used as a blind toggle.
func (e *Executor) activateMIUILockscreen(ctx context.Context, serial string, state androidState) (androidState, error) {
	if state.wake == wakeAsleep || state.wake == wakeDozing {
		log.Printf("[deviceunlock] wakeup requested")
		if err := e.keyevent(ctx, serial, "224"); err != nil {
			return androidState{}, fmt.Errorf("send Android KEYCODE_WAKEUP: %w", err)
		}
		if err := waitContext(ctx, 700*time.Millisecond); err != nil {
			return androidState{}, err
		}
		state, err := e.inspect(ctx, serial)
		if err != nil {
			return androidState{}, err
		}
		log.Printf("[deviceunlock] after wakeup: wakefulness=%s aod=%s keyguard=%s",
			wakefulnessName(state.wake), aodName(state.aod), lockName(state.lock))
	}

	if state.aod == aodVisible {
		log.Printf("[deviceunlock] MIUI AOD detected; activating normal lockscreen")
		if err := e.keyevent(ctx, serial, "26"); err != nil {
			return androidState{}, fmt.Errorf("send Android KEYCODE_POWER for MIUI AOD: %w", err)
		}
		state, err := e.waitFor(ctx, serial, 5*time.Second, func(s androidState) bool {
			return s.lock == lockLocked && s.aod == aodHidden
		})
		if err != nil {
			return androidState{}, fmt.Errorf("wait for normal MIUI lockscreen after POWER: %w", err)
		}
		log.Printf("[deviceunlock] normal MIUI lockscreen is ready")
		return state, nil
	}

	if state.aod == aodUnknown && (state.wake == wakeDozing || state.wake == wakeAsleep) {
		return androidState{}, errors.New("MIUI AOD state is unknown; refusing to send POWER blindly")
	}
	if state.lock != lockLocked {
		return state, nil
	}
	return state, nil
}

func wakefulnessName(v wakefulness) string {
	switch v {
	case wakeAwake:
		return "AWAKE"
	case wakeDozing:
		return "DOZING"
	case wakeAsleep:
		return "ASLEEP"
	default:
		return "UNKNOWN"
	}
}

func aodName(v aodState) string {
	switch v {
	case aodVisible:
		return "VISIBLE"
	case aodHidden:
		return "HIDDEN"
	default:
		return "UNKNOWN"
	}
}

func lockName(v lockState) string {
	switch v {
	case lockLocked:
		return "LOCKED"
	case lockUnlocked:
		return "UNLOCKED"
	default:
		return "UNKNOWN"
	}
}

func (e *Executor) enterPIN(ctx context.Context, serial, pin string) error {
	size, sizeErr := e.shell(ctx, serial, "wm", "size")
	width, height := 1080, 1920
	if sizeErr == nil {
		if match := sizeRE.FindStringSubmatch(size); len(match) == 3 {
			if w, err := strconv.Atoi(match[1]); err == nil {
				if h, err := strconv.Atoi(match[2]); err == nil && w > 0 && h > 0 {
					width, height = w, h
				}
			}
		}
	}
	_, err := e.shell(ctx, serial, "input", "swipe",
		strconv.Itoa(width/2), strconv.Itoa(height*4/5),
		strconv.Itoa(width/2), strconv.Itoa(height/4), "300")
	if err != nil {
		return fmt.Errorf("show Android PIN entry: %w", err)
	}
	if err := waitContext(ctx, 650*time.Millisecond); err != nil {
		return err
	}

	// Send digits as Android key events rather than `input text`, keeping the
	// PIN out of process arguments and ADB error messages.
	keyCodes := map[rune]string{
		'0': "7", '1': "8", '2': "9", '3': "10", '4': "11",
		'5': "12", '6': "13", '7': "14", '8': "15", '9': "16",
	}
	for _, digit := range pin {
		if err := e.keyevent(ctx, serial, keyCodes[digit]); err != nil {
			return fmt.Errorf("send Android PIN digit key event: %w", err)
		}
		if err := waitContext(ctx, 90*time.Millisecond); err != nil {
			return err
		}
	}
	if err := e.keyevent(ctx, serial, "66"); err != nil {
		return fmt.Errorf("submit Android PIN: %w", err)
	}
	return nil
}

// CheckAndUnlock performs one guarded PIN attempt during a continuous locked
// period. It recognizes MIUI AOD separately from the normal lockscreen and
// never infers success from ADB command exit status.
func (e *Executor) CheckAndUnlock(ctx context.Context, serial, deviceID string) error {
	if e == nil || e.adb == nil || e.pins == nil || strings.TrimSpace(serial) == "" || strings.TrimSpace(deviceID) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 28*time.Second)
	defer cancel()

	state, err := e.inspect(ctx, serial)
	if err != nil {
		return err
	}
	if state.lock == lockUnlocked {
		e.resetAttempt(deviceID)
		return nil
	}
	if state.lock != lockLocked {
		log.Printf("[deviceunlock] keyguard state unknown; skipping automatic unlock")
		return nil
	}
	if !state.secure {
		log.Printf("[deviceunlock] keyguard is not reported secure; skipping PIN input")
		return nil
	}
	if e.isAttempted(deviceID) {
		return nil
	}

	pin, err := e.pins.DevicePIN(ctx, deviceID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("read device PIN configuration: %w", err)
	}
	if err := validatePIN(pin); err != nil {
		return err
	}
	if !e.reserveAttempt(deviceID) {
		return nil
	}

	log.Printf("[deviceunlock] locked secure device detected: device_id=%s wakefulness=%s aod=%s",
		deviceID, wakefulnessName(state.wake), aodName(state.aod))

	strategyID := StrategyAuto
	if provider, ok := e.pins.(StrategyProvider); ok {
		configuredID, configErr := provider.DeviceUnlockStrategy(ctx, deviceID)
		if configErr != nil {
			return fmt.Errorf("read device unlock strategy: %w", configErr)
		}
		if configuredID != "" {
			strategyID = configuredID
		}
	}
	strategy, ok := strategies.Get(strategyID)
	if !ok {
		return fmt.Errorf("unknown device unlock strategy %q", strategyID)
	}
	log.Printf("[deviceunlock] using strategy=%s device_id=%s", strategyID, deviceID)
	state, err = strategy.ActivateLockscreen(ctx, e, serial, state)
	if err != nil {
		return fmt.Errorf("strategy %s: %w", strategyID, err)
	}
	if state.lock == lockUnlocked {
		e.resetAttempt(deviceID)
		return nil
	}
	if state.lock != lockLocked || state.aod == aodVisible {
		return errors.New("normal PIN lockscreen is not ready; PIN was not submitted")
	}

	log.Printf("[deviceunlock] normal lockscreen ready; opening PIN entry")
	if err := e.enterPIN(ctx, serial, pin); err != nil {
		return err
	}
	log.Printf("[deviceunlock] PIN submission sent; verifying Keyguard state")

	_, err = e.waitFor(ctx, serial, 6*time.Second, func(s androidState) bool {
		return s.lock == lockUnlocked
	})
	if err != nil {
		return fmt.Errorf("verify Android unlock: %w", err)
	}
	e.resetAttempt(deviceID)
	log.Printf("[deviceunlock] Android device unlocked: device_id=%s", deviceID)
	return nil
}

func (e *Executor) isAttempted(deviceID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.attempted[deviceID]
}
