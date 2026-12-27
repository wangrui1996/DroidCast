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
	bouncerRE   = regexp.MustCompile(`(?im)^\s*(?:mBouncer\.isShowing\(\)|mPrimaryBouncerIsShowing|mBouncerShowing|mIsBouncerShowing|mBouncerIsShowing|isBouncerShowing(?:\(\))?|isShowingBouncer|bouncerShowing)\s*[:=]\s*(true|false)\b`)
	blockedRE   = regexp.MustCompile(`(?im)^\s*(?:mIsSimPinSecure|mSimPinSecure|mIsLockedOut|mLockedOut|mIsBouncerAnimatingAway|mBouncerAnimatingAway|mShowingSoon)\s*[:=]\s*true\b`)
)

func geometry(size string) (int, int, bool) {
	// MIUI may omit SurfaceOrientation. In that case use wm size in
	// the device's natural orientation, including any override.
	r := rotationRE.FindStringSubmatch(size)
	var w, h int
	for _, m := range sizeRE.FindAllStringSubmatch(size, -1) {
		w, _ = strconv.Atoi(m[2])
		h, _ = strconv.Atoi(m[3])
		if m[1] == "Override" {
			break
		}
	}
	if r != nil && (r[1] == "1" || r[1] == "3") {
		w, h = h, w
	}
	return w, h, w > 0 && h > 0 && w <= 32768 && h <= 32768
}

// WakeDisplay uses the same non-toggling operation for connection and explicit unlock.
func WakeDisplay(ctx context.Context, adb Shell, serial string) error {
	d := ScreenDetector{adb: adb}
	_, err := d.shell(ctx, serial, "input", "keyevent", "KEYCODE_WAKEUP")
	return err
}

func activationReason(stage string, err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return stage + "_timeout"
	}
	return stage + "_failed"
}

// A missing orientation is optional. Never mask a failed wm size command.
const geometryProbe = "wm size && (dumpsys input | grep SurfaceOrientation || true)"

func (e *UnlockExecutor) swipe(ctx context.Context, serial string) string {
	// Bound the optional input dump. Retry only the read, never the gesture.
	c, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	raw, err := e.Detector.shell(c, serial, geometryProbe)
	cancel()
	if err != nil && ctx.Err() == nil {
		raw, err = e.Detector.shell(ctx, serial, "wm", "size")
	}
	if err != nil {
		return activationReason("geometry", err)
	}
	w, h, ok := geometry(raw)
	if !ok {
		return "geometry_unknown"
	}
	x := strconv.Itoa(w / 2)
	_, err = e.Detector.shell(ctx, serial, "input", "swipe", x, strconv.Itoa(h*4/5), x, strconv.Itoa(h/4), "300")
	if err != nil {
		return activationReason("swipe", err)
	}
	return ""
}

type panel uint8

const (
	uncertain panel = iota
	closed
	ready
	miuiPIN
	credentialUnknown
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
	if shown == 2 {
		return closed
	}
	if shown == 0 && len(modes) == 0 {
		return missingFields
	}
	if shown == 1 && len(modes) == 0 {
		if visibleMIUIPIN(ui) {
			return miuiPIN
		}
		return credentialUnknown
	}
	if shown == 0 {
		return uncertain
	}

	return ready
}

// A visible bouncer alone may be a password, pattern or SIM prompt.
// Match actual Android view rows, never animator references or view hashes.
var (
	miFullRE      = regexp.MustCompile(`(?m)^[ \t]*mBouncerFullyShown[ \t]*[:=][ \t]*(true|false)\b`)
	miContainerRE = regexp.MustCompile(`(?m)^[ \t]*android\.widget\.FrameLayout\{[0-9a-fA-F]+ V\.E[^\r\n]* app:id/keyguard_bouncer_container\}`)
	miPINRE       = regexp.MustCompile(`(?m)^[ \t]*com\.android\.keyguard\.KeyguardPINView\{[0-9a-fA-F]+ V\.E[^\r\n]* app:id/keyguard_pin_view\}`)
	miEntryRE     = regexp.MustCompile(`(?m)^[ \t]*com\.android\.keyguard\.PasswordTextViewForPIN\{[0-9a-fA-F]+ VFE\S* \.F[^\r\n]* app:id/pinEntry\}`)
	miOtherRE     = regexp.MustCompile(`(?im)^[ \t]*com\.android\.keyguard\.Keyguard(?:Sim\w*|Password|Pattern)View\{[0-9a-f]+ V`)
	simSecureRE   = regexp.MustCompile(`(?m)^[ \t]*mSimSecure[ \t]*[:=][ \t]*(true|false)\b`)
)

func simClear(policy string) bool {
	var sim flags
	for _, m := range simSecureRE.FindAllStringSubmatch(policy, -1) {
		sim.add(m[1])
	}
	return sim == 2
}

func visibleMIUIPIN(ui string) bool {
	var full flags
	for _, m := range miFullRE.FindAllStringSubmatch(ui, -1) {
		full.add(m[1])
	}
	return full == 1 && miContainerRE.MatchString(ui) && miPINRE.MatchString(ui) &&
		miEntryRE.MatchString(ui) && !miOtherRE.MatchString(ui)
}
