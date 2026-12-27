package deviceunlock

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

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
func (e *Executor) shell(ctx context.Context, serial string, args ...string) (string, error) {
	c, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if err := c.Err(); err != nil {
		return "", err
	}
	b, err := e.adb.Shell(c, serial, args...)
	return string(b), err
}
func (e *Executor) inspect(ctx context.Context, serial string, power Power, miui bool) (androidState, error) {
	if power == Unknown {
		raw, err := e.shell(ctx, serial, "dumpsys", "power")
		if err != nil {
			return androidState{}, err
		}
		power = ParsePower(raw)
	}
	policy, err := e.shell(ctx, serial, "dumpsys", "window", "policy")
	if err != nil {
		return androidState{}, err
	}
	s := parsePolicy(policy)
	s.wake = power
	if s.lock != lockLocked {
		return s, nil
	}
	matches := aodRE.FindAllStringSubmatch(policy, -1)
	if len(matches) == 0 && miui {
		raw, err := e.shell(ctx, serial, "dumpsys", "window")
		if err != nil {
			return s, err
		}
		matches = aodRE.FindAllStringSubmatch(raw, -1)
	}
	var seen flags
	for _, m := range matches {
		seen.add(m[1])
	}
	// Older MIUI builds may omit AOD entirely. Only continue on an
	// awake, unobscured secure lock with a confirmed SystemUI surface.
	if miui && seen == 0 && s.interactive() {
		s.surface = e.readPanel(ctx, serial)
		switch s.surface {
		case ready, closed, passwordPanel, patternPanel:
			return s, nil
		}
	}
	if seen == 3 || (miui && seen == 0) {
		return s, errors.New("AOD unknown")
	}
	s.aod = seen == 1
	return s, nil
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
func (e *Executor) waitFor(ctx context.Context, serial string, miui bool, d time.Duration, accept func(androidState) bool) (androidState, error) {
	c, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for {
		s, err := e.inspect(c, serial, Unknown, miui)
		accepted := accept(s)
		if err == nil && accepted && c.Err() == nil {
			return s, nil
		}
		if err := waitContext(c, 250*time.Millisecond); err != nil {
			return androidState{}, err
		}
	}
}
