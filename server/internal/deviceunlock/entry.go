package deviceunlock

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	sizeRE      = regexp.MustCompile(`(?m)^(Physical|Override) size:\s*(\d+)x(\d+)\s*$`)
	rotationRE  = regexp.MustCompile(`(?m)^\s*SurfaceOrientation:\s*([0-3])\b`)
	focusRE     = regexp.MustCompile(`(?m)^\s*mCurrentFocus[ \t]*=[ \t]*([^\r\n]+)`)
	systemFocus = regexp.MustCompile(`^Window\{[a-fA-F0-9]+ u0 (?:NotificationShade|StatusBar|Keyguard|com\.android\.systemui/(?:\.\w+\.)*Keyguard)\}$`)
	modeRE      = regexp.MustCompile(`(?im)^\s*(?:mCurrentSecurityMode|mSecurityMode|currentSecurityMode|mCurrentSecuritySelection|securityMode)\s*[:=]\s*(?:SecurityMode\.)?(\w+)`)
	bouncerRE   = regexp.MustCompile(`(?im)^\s*(?:mBouncer\.isShowing\(\)|mPrimaryBouncerIsShowing|mBouncerShowing|mIsBouncerShowing|mBouncerIsShowing|isBouncerShowing|isShowingBouncer)\s*[:=]\s*(true|false)\b`)
	blockedRE   = regexp.MustCompile(`(?im)^\s*(?:mIsSimPinSecure|mSimPinSecure|mIsLockedOut|mLockedOut|mIsBouncerAnimatingAway|mBouncerAnimatingAway|mShowingSoon)\s*[:=]\s*true\b`)
)

func geometry(size, input string) (int, int, bool) {
	r := rotationRE.FindStringSubmatch(input)
	if r == nil {
		return 0, 0, false
	}
	var w, h int
	for _, m := range sizeRE.FindAllStringSubmatch(size, -1) {
		w, _ = strconv.Atoi(m[2])
		h, _ = strconv.Atoi(m[3])
		if m[1] == "Override" {
			break
		}
	}
	if r[1] == "1" || r[1] == "3" {
		w, h = h, w
	}
	return w, h, w > 0 && h > 0 && w <= 32768 && h <= 32768
}

func (e *Executor) swipe(ctx context.Context, serial string) error {
	size, err := e.shell(ctx, serial, "wm", "size")
	if err != nil {
		return err
	}
	input, err := e.shell(ctx, serial, "dumpsys", "input")
	if err != nil {
		return err
	}
	w, h, ok := geometry(size, input)
	if !ok {
		return errors.New("unknown display geometry")
	}
	x := strconv.Itoa(w / 2)
	_, err = e.shell(ctx, serial, "input", "swipe", x, strconv.Itoa(h*4/5), x, strconv.Itoa(h/4), "300")
	return err
}

type panel uint8

const (
	uncertain panel = iota
	closed
	ready
	dismissed
	missingFields
	passwordPanel
	patternPanel
)

// Never infer PIN entry from Keyguard visibility alone. Unknown OEM layouts
// require manual handling. No UI dumps or raw command errors are logged.
func parsePanel(focus, ui string) panel {
	windows := focusRE.FindAllStringSubmatch(focus, -1)
	if len(windows) != 1 || !systemFocus.MatchString(strings.TrimSpace(windows[0][1])) || blockedRE.MatchString(ui) {
		return uncertain
	}
	var shown flags
	for _, m := range bouncerRE.FindAllStringSubmatch(ui, -1) {
		shown.add(m[1])
	}
	if shown == 2 {
		return closed
	}
	if shown == 3 {
		return uncertain
	}
	modes := modeRE.FindAllStringSubmatch(ui, -1)

	if len(modes) == 1 && shown == 1 {
		switch strings.ToLower(modes[0][1]) {
		case "pattern":
			return patternPanel
		case "password":
			return passwordPanel
		}
	}
	for _, m := range modes {
		if !strings.EqualFold(m[1], "pin") {
			return uncertain
		}
	}
	if shown == 0 || len(modes) == 0 {
		return missingFields
	}
	return ready
}

func (e *Executor) panel(ctx context.Context, t Target, miui bool) panel {
	state, err := e.inspect(ctx, t.Serial, Unknown, miui)
	if err != nil {
		return uncertain
	}
	if state.lock == lockUnlocked {
		return dismissed
	}
	if !state.interactive() {
		return uncertain
	}
	if state.surface != uncertain {
		return state.surface
	}
	return e.readPanel(ctx, t.Serial)
}

// Some versions put mCurrentFocus only in the full window dump.
func (e *Executor) focus(ctx context.Context, serial string) (string, error) {
	raw, err := e.shell(ctx, serial, "dumpsys", "window", "windows")
	if err != nil || !focusRE.MatchString(raw) {
		return e.shell(ctx, serial, "dumpsys", "window")
	}
	return raw, nil
}
func (e *Executor) readPanel(ctx context.Context, serial string) panel {
	ui, err := e.shell(ctx, serial, "dumpsys", "activity", "service", "com.android.systemui/.SystemUIService")
	if err != nil {
		return uncertain
	}
	focus, err := e.focus(ctx, serial)
	if err != nil {
		return uncertain
	}
	p := parsePanel(focus, ui)
	if p != missingFields {
		return p
	}
	raw, err := e.shell(ctx, serial, "uiautomator", "dump", "/dev/tty")
	if err != nil {
		return uncertain
	}
	p = hierarchyPanel(raw)
	if p == closed && bouncerRE.MatchString(ui) {
		return uncertain
	}
	// The dump can take a while. Require the same SystemUI window again.
	latest, err := e.focus(ctx, serial)
	if err != nil || parsePanel(latest, ui) != missingFields || focusRE.FindString(latest) != focusRE.FindString(focus) {
		return uncertain
	}
	return p
}

func (e *Executor) prepare(ctx context.Context, t Target, miui bool) panel {
	p := e.panel(ctx, t, miui)
	if p == uncertain && waitContext(ctx, 300*time.Millisecond) == nil {
		p = e.panel(ctx, t, miui)
	}
	if p != closed {
		return p
	}
	if !t.Valid(ctx) || e.swipe(ctx, t.Serial) != nil {
		return uncertain
	}
	c, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for waitContext(c, 200*time.Millisecond) == nil {
		p = e.panel(c, t, miui)
		if p == ready || p == dismissed || p == passwordPanel || p == patternPanel {
			return p
		}
	}
	return uncertain
}

func (e *Executor) keyevent(ctx context.Context, serial, code string) error {
	_, err := e.shell(ctx, serial, "input", "keyevent", code)
	return err
}
