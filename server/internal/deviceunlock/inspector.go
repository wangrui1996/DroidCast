package deviceunlock

import (
	"context"
	"regexp"
	"strings"
	"time"
)

type ScreenDetector struct{ adb Shell }

type Shell interface {
	Shell(context.Context, string, ...string) ([]byte, error)
}
type Power uint8

const (
	Unknown Power = iota
	Awake
	Asleep
	Dozing
)

type lockState uint8

const (
	lockUnknown lockState = iota
	lockLocked
	lockUnlocked
)

type androidState struct {
	wake               Power
	lock               lockState
	secure, aod, clear bool
	surface            panel
	probeFailure       string
}

func (s androidState) interactive() bool {
	return s.wake == Awake && !s.aod && s.lock == lockLocked && s.secure && s.clear
}

var (
	wakeRE        = regexp.MustCompile(`(?im)^\s*mWakefulness\s*=\s*(Awake|Asleep|Dozing)\b`)
	displayRE     = regexp.MustCompile(`(?im)^\s*Display Power:\s*state=(ON|OFF)\b`)
	sectionRE     = regexp.MustCompile(`(?i)^Keyguard(?:ServiceDelegate|StateMonitor)\b`)
	policyFieldRE = regexp.MustCompile(`(?i)(?:^|[\s,{])((?:mIsShowing|isKeyguardShowing|mKeyguardShowing|mShowing|showing)|(?:secure|mIsSecure|mSecure|isSecure)|(?:occluded|mOccluded|mIsOccluded))\s*[:=]\s*(true|false)\b`)
	aodRE         = regexp.MustCompile(`(?im)^\s*(?:mDreamingLockscreen|mAodShowing|isAodShowing)\s*[:=]\s*(true|false)\b`)
)

func ParsePower(s string) Power {
	if match := wakeRE.FindStringSubmatch(s); match != nil {
		switch strings.ToLower(match[1]) {
		case "awake":
			return Awake
		case "asleep":
			return Asleep
		case "dozing":
			return Dozing
		}
	}
	if match := displayRE.FindStringSubmatch(s); match != nil && strings.EqualFold(match[1], "OFF") {
		return Asleep
	}
	// A lit panel alone is not proof that the device is interactive.
	return Unknown
}

// A missing field and contradictory observations both fail closed.
type flags uint8

func (f *flags) add(value string) {
	if strings.EqualFold(value, "true") {
		*f |= 1
	} else {
		*f |= 2
	}
}

func parsePolicy(policy string) androidState {
	var showing, secure, occluded flags
	indent := -1
	for _, line := range strings.Split(policy, "\n") {
		v := strings.TrimSpace(line)
		if v == "" {
			continue
		}
		depth := len(line) - len(strings.TrimLeft(line, " \t"))
		if sectionRE.MatchString(v) {
			if indent < 0 || depth < indent {
				indent = depth
			}
		} else if depth <= indent {
			indent = -1
		}
		if indent < 0 {
			continue
		}
		// OEM dumps may pack multiple fields on a single line.
		for _, m := range policyFieldRE.FindAllStringSubmatch(v, -1) {
			key := strings.ToLower(m[1])
			switch {
			case strings.HasSuffix(key, "showing"):
				showing.add(m[2])
			case strings.HasSuffix(key, "secure"):
				secure.add(m[2])
			default:
				occluded.add(m[2])
			}
		}
	}
	s := androidState{secure: secure == 1, clear: occluded == 2}
	if showing == 1 {
		s.lock = lockLocked
	} else if showing == 2 {
		s.lock = lockUnlocked
	}
	return s
}

func (e *ScreenDetector) shell(ctx context.Context, serial string, args ...string) (string, error) {
	limit := 2 * time.Second
	if len(args) == 1 && args[0] == panelProbe {
		limit = 3 * time.Second
	}
	c, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if err := c.Err(); err != nil {
		return "", err
	}
	b, err := e.adb.Shell(c, serial, args...)
	if c.Err() != nil {
		return "", c.Err()
	}
	return string(b), err
}

func waitContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Fixed commands only. Keep credential data out of shell arguments and logs.
// Filter large dumps on the device and read focus last.
const basicProbe = `dumpsys power | grep -E 'mWakefulness|Display Power:'; dumpsys window policy`

// Some builds expose mCurrentFocus only in the full window dump. A missing
// optional field must not turn an otherwise valid shell response into exit 1.
const panelProbe = basicProbe + `
echo __DC_UI__
dumpsys -t 1 activity service com.android.systemui/.SystemUIService | grep -iE 'SecurityMode|SecuritySelection|Bouncer|ShowingSoon|SimPin|LockedOut|KeyguardPINView[{]|PasswordTextViewForPIN[{]|Keyguard(Sim|Pattern|Password).*View[{]'
echo __DC_FOCUS__
dumpsys window windows | grep mCurrentFocus || dumpsys window | grep mCurrentFocus || :
`

func (e *ScreenDetector) sample(ctx context.Context, serial string, detail bool) androidState {
	cmd := basicProbe
	if detail {
		cmd = panelProbe
	}
	raw, err := e.shell(ctx, serial, cmd)
	if err == context.DeadlineExceeded || ctx.Err() == context.DeadlineExceeded {
		return androidState{probeFailure: "probe_timeout"}
	}
	if err != nil || ctx.Err() != nil {
		return androidState{probeFailure: "adb_probe_failed"}
	}
	policy, rest, hasUI := strings.Cut(raw, "__DC_UI__")
	s := parsePolicy(policy)
	s.wake = ParsePower(policy)
	var seen flags
	for _, m := range aodRE.FindAllStringSubmatch(policy, -1) {
		seen.add(m[1])
	}
	s.aod = seen&1 != 0
	switch {
	case s.wake == Unknown:
		s.probeFailure = "power_unknown"
	case s.lock == lockUnknown:
		s.probeFailure = "keyguard_unknown"
	case detail && s.interactive():
		ui, focus, ok := strings.Cut(rest, "__DC_FOCUS__")
		switch {
		case !hasUI || !ok:
			s.probeFailure = "probe_incomplete"
		case !focusRE.MatchString(focus):
			s.probeFailure = "focus_missing"
		default:
			s.surface = parsePanel(focus, ui)
			if s.surface == miuiPIN && !simClear(policy) {
				s.surface = uncertain
			}
		}
	}
	return s
}
