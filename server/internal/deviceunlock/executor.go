package deviceunlock

import (
	"context"
	"strconv"
	"time"
)

func (e *Executor) Check(ctx context.Context, t Target, p Policy, power Power) Result {
	if !p.Enabled {
		return Result{Status: Disabled}
	}
	if p.Block != "" {
		return Result{Suspended, p.Block}
	}
	if t.Boot == "" || t.Valid == nil || t.ID == "" || t.Serial == "" {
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
	strategy, ok := strategies.Get(p.Strategy)
	if !ok {
		return Result{Failed, "unknown_strategy"}
	}
	miui := p.Strategy == StrategyXiaomiMIUI
	s, err := e.inspect(ctx, t.Serial, power, miui)
	if err != nil || s.lock == lockUnknown {
		return Result{Failed, "state_unknown"}
	}
	if s.lock == lockUnlocked {
		return Result{Status: Unlocked}
	}
	if !s.secure || !s.clear {
		return Result{Failed, "unsafe_window"}
	}
	if !t.Valid(ctx) {
		return Result{Failed, "session_changed"}
	}
	if t.Begin != nil && !t.Begin() {
		return Result{}
	}
	if t.Notify != nil {
		t.Notify(Result{Status: Preparing})
	}
	s, err = strategy.ActivateLockscreen(ctx, e, t.Serial, s)
	if err != nil {
		return Result{Failed, "activation_failed"}
	}
	if s.lock == lockUnlocked {
		return Result{Status: Unlocked}
	}
	if !s.interactive() {
		return Result{Failed, "unsafe_window"}
	}
	switch e.prepare(ctx, t, miui) {
	case dismissed:
		return Result{Status: Unlocked}
	case ready:
	default:
		return Result{Failed, "panel_unconfirmed"}
	}
	// Recheck before storing the irreversible reservation.
	if e.panel(ctx, t, miui) != ready || !t.Valid(ctx) {
		return Result{Failed, "panel_changed"}
	}
	pin, err := e.Store.ClaimPIN(ctx, t.ID, p.Version, t.Boot)
	if err != nil {
		return Result{Failed, "claim_denied"}
	}
	pending := Result{Suspended, "result_unknown"}
	if len(pin) < 4 || len(pin) > 16 {
		return pending
	}
	for _, v := range pin {
		if v < '0' || v > '9' {
			return pending
		}
	}
	if t.Notify != nil {
		t.Notify(Result{Status: Entering})
	}
	for i, d := range pin {
		if (i > 0 && e.panel(ctx, t, miui) != ready) || !e.current(ctx, t, p) {
			return pending
		}
		if e.keyevent(ctx, t.Serial, strconv.Itoa(7+int(d-'0'))) != nil {
			return pending
		}
	}
	if t.Notify != nil {
		t.Notify(Result{Status: Verifying})
	}
	// Some devices auto-confirm. Never send Enter after the panel disappears.
	if e.panel(ctx, t, miui) == ready && e.current(ctx, t, p) {
		if e.keyevent(ctx, t.Serial, "66") != nil {
			return pending
		}
	}
	stable := 0
	_, err = e.waitFor(ctx, t.Serial, miui, 6*time.Second, func(s androidState) bool {
		if s.wake == Awake && s.lock == lockUnlocked {
			stable++
		} else {
			stable = 0
		}
		return stable >= 2
	})
	if err != nil || !e.current(ctx, t, p) || e.Store.CompleteUnlock(ctx, t.ID, p.Version, t.Boot) != nil {
		return pending
	}
	return Result{Status: Unlocked}
}

func (e *Executor) current(ctx context.Context, t Target, p Policy) bool {
	if ctx.Err() != nil || !t.Valid(ctx) {
		return false
	}
	now, err := e.Store.UnlockPolicy(ctx, t.ID)
	return err == nil && now.Enabled && now.Version == p.Version && now.Boot == t.Boot && now.Block == "result_unknown"
}
