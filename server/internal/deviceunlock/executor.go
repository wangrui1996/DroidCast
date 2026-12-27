package deviceunlock

import (
	"context"
	"time"
)

func (e *UnlockExecutor) Check(ctx context.Context, t Target, p Policy, screen Screen, power Power) Result {
	if !p.Enabled {
		return Result{Status: Disabled}
	}
	if p.Block != "" {
		return Result{Suspended, p.Block}
	}
	if t.Boot == "" || t.Valid == nil || t.SendKey == nil || t.ID == "" || t.Serial == "" {
		return Result{Failed, "identity_unknown"}
	}
	if p.Boot != t.Boot {
		if err := e.Store.BindBoot(ctx, t.ID, p.Version, t.Boot); err != nil {
			return Result{Failed, "configuration_changed"}
		}
		if p.Boot != "" {
			return Result{Suspended, "boot_changed"}
		}
	}
	strategy, ok := strategyFor(p.Strategy)
	if !ok {
		return Result{Failed, "unknown_strategy"}
	}
	if power == Awake && screen.Lock == "unlocked" {
		return Result{Status: Unlocked}
	}
	if !t.Valid(ctx) {
		return Result{Failed, "session_changed"}
	}
	t.notify(Preparing)
	if power == Asleep || power == Dozing {
		if err := WakeDisplay(ctx, e.Detector.adb, t.Serial); err != nil {
			return Result{Failed, activationReason("wake", err)}
		}
		if waitContext(ctx, 250*time.Millisecond) != nil {
			return Result{Failed, "timeout"}
		}
	}
	if r := e.prepare(ctx, t, strategy); r.Status != "" {
		return r
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 3*time.Second {
		return Result{Failed, "timeout"}
	}
	pin, err := e.Store.ClaimPIN(ctx, t.ID, p.Version, t.Boot)
	if err != nil {
		return Result{Failed, "claim_denied"}
	}
	if !ValidPIN(pin) {
		return Result{Suspended, "result_unknown"}
	}
	result := e.enter(ctx, t, p, pin, strategy)
	// enter returns Failed only before dispatch. Once a write is attempted
	// even a transport error is ambiguous and must keep the durable block.
	if result.Status == Failed {
		cleanup, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		if e.Store.ReleaseUnused(cleanup, t.ID, p.Version, t.Boot) != nil {
			return Result{Suspended, "result_unknown"}
		}
	}
	if result.Status == Unlocked && e.Store.CompleteUnlock(ctx, t.ID, p.Version, t.Boot) != nil {
		return Result{Suspended, "result_unknown"}
	}
	return result
}

func (e *UnlockExecutor) current(ctx context.Context, t Target, p Policy) bool {
	if ctx.Err() != nil || !t.Valid(ctx) {
		return false
	}
	now, err := e.Store.UnlockPolicy(ctx, t.ID)
	return err == nil && now.Enabled && now.Version == p.Version && now.Boot == t.Boot && now.Block == "result_unknown"
}

const JobTimeout = 12 * time.Second

func (t Target) notify(status string) {
	if t.Notify != nil {
		t.Notify(Result{Status: status})
	}
}

// Only a confirmed, focused PIN surface may proceed to the durable claim.
func (e *UnlockExecutor) prepare(ctx context.Context, t Target, strategy UnlockStrategy) Result {
	c, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	swiped := false
	reason := "probe_timeout"
	for i := 0; i < 6 && c.Err() == nil; i++ {
		s := e.Detector.sample(c, t.Serial, true)
		// A final sample cut short by the preparation deadline must not
		// overwrite a more specific failure from a completed observation.
		if c.Err() != nil {
			break
		}
		switch {
		case s.probeFailure != "":
			reason = s.probeFailure
		case s.wake == Awake && s.lock == lockUnlocked:
			return Result{Status: Unlocked}
		case !s.interactive():
			reason = "unsafe_window"
		case strategy.acceptsPIN(s):
			return Result{}
		case s.surface == credentialUnknown:
			reason = "credential_type_unknown"
		case s.surface == passwordPanel || s.surface == patternPanel:
			return Result{Failed, "unsupported_panel"}
		case !swiped && strategy.canSwipe(s):
			if !t.Valid(c) {
				return Result{Failed, "session_changed"}
			}
			if failure := e.swipe(c, t.Serial); failure != "" {
				return Result{Failed, failure}
			}
			swiped = true
			reason = "panel_unconfirmed"
		default:
			reason = "panel_unconfirmed"
		}
		if i < 5 && waitContext(c, 200*time.Millisecond) != nil {
			break
		}
	}
	return Result{Failed, reason}
}

func (e *UnlockExecutor) enter(ctx context.Context, t Target, p Policy, pin string, strategy UnlockStrategy) Result {
	if !e.current(ctx, t, p) {
		return Result{Failed, "session_changed"}
	}
	// Re-sample after claim and identity check. No PIN is put on an adb command line.
	panel := e.Detector.sample(ctx, t.Serial, true)
	if panel.probeFailure != "" {
		return Result{Failed, panel.probeFailure}
	}
	if !strategy.acceptsPIN(panel) || ctx.Err() != nil {
		return Result{Failed, "panel_changed"}
	}
	pending := Result{Suspended, "result_unknown"}
	t.notify(Entering)
	for _, digit := range pin {
		if ctx.Err() != nil || t.SendKey(ctx, 7+int(digit-'0')) != nil {
			return pending
		}
	}
	t.notify(Verifying)
	c, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	if waitContext(c, 300*time.Millisecond) != nil || !e.current(c, t, p) {
		return pending
	}
	s := e.Detector.sample(c, t.Serial, true)
	if c.Err() != nil || (strategy.acceptsPIN(s) && t.SendKey(c, 66) != nil) {
		return pending
	}
	stable := 0
	for c.Err() == nil {
		if s.wake == Awake && s.lock == lockUnlocked {
			stable++
		} else {
			stable = 0
		}
		if stable == 2 {
			if e.current(ctx, t, p) {
				return Result{Status: Unlocked}
			}
			return pending
		}
		if waitContext(c, 200*time.Millisecond) != nil {
			break
		}
		s = e.Detector.sample(c, t.Serial, false)
	}
	return pending
}
