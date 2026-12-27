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
	// During wake a single snapshot may still describe the previous frame.
	// Retry observations only, before acquiring control or sending any keys.
	if err != nil || s.lock == lockUnknown || s.lock == lockUnlocked || !s.clear || !s.secure {
		if waitContext(ctx, 250*time.Millisecond) != nil {
			return Result{Failed, "timeout"}
		}
		s, err = e.inspect(ctx, t.Serial, Unknown, miui)
	}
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
	case passwordPanel, patternPanel:
		return Result{Failed, "unsupported_panel"}
	default:
		return Result{Failed, "panel_unconfirmed"}
	}
	// prepare already observed the current panel. Refresh after identity
	// validation, before the durable reservation. Leave time for verification.
	if !t.Valid(ctx) {
		return Result{Failed, "session_changed"}
	}
	switch e.panel(ctx, t, miui) {
	case dismissed:
		return Result{Status: Unlocked}
	case ready:
	default:
		return Result{Failed, "panel_changed"}
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 9*time.Second {
		return Result{Failed, "timeout"}
	}
	pin, err := e.Store.ClaimPIN(ctx, t.ID, p.Version, t.Boot)
	if err != nil {
		return Result{Failed, "claim_denied"}
	}
	if !ValidPIN(pin) {
		return Result{Suspended, "result_unknown"}
	}
	result := e.enter(ctx, t, pin, miui, func() bool { return e.current(ctx, t, p) }, func(code int) error {
		return e.keyevent(ctx, t.Serial, strconv.Itoa(code))
	})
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

func (e *Executor) current(ctx context.Context, t Target, p Policy) bool {
	if ctx.Err() != nil || !t.Valid(ctx) {
		return false
	}
	now, err := e.Store.UnlockPolicy(ctx, t.ID)
	return err == nil && now.Enabled && now.Version == p.Version && now.Boot == t.Boot && now.Block == "result_unknown"
}
