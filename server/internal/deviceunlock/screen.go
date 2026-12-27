package deviceunlock

import (
	"context"
	"time"
)

// Screen describes observation, independently of the administrator's policy.
type Screen struct {
	Power string `json:"power"`
	Lock  string `json:"lock"`
}

// Passive monitoring needs neither a credential panel nor a UI hierarchy dump.
func (e *Executor) Observe(ctx context.Context, serial string, power Power) Screen {
	out := Screen{Power: [...]string{"unknown", "awake", "asleep", "dozing"}[power], Lock: "unknown"}
	if power != Awake {
		return out
	}
	if raw, err := e.shell(ctx, serial, "dumpsys", "window", "policy"); err == nil {
		switch parsePolicy(raw).lock {
		case lockLocked:
			out.Lock = "locked"
		case lockUnlocked:
			out.Lock = "unlocked"
		}
	}
	return out
}

func ValidPIN(pin string) bool {
	if len(pin) < 4 || len(pin) > 16 {
		return false
	}
	for _, v := range pin {
		if v < '0' || v > '9' {
			return false
		}
	}
	return true
}

func (e *Executor) enter(ctx context.Context, t Target, pin string, miui bool, current func() bool, send func(int) error) Result {
	if !current() {
		return Result{Failed, "session_changed"}
	}
	pending := Result{Suspended, "result_unknown"}
	if t.Notify != nil {
		t.Notify(Result{Status: Entering})
	}
	for i, d := range pin {
		if (i > 0 && (!current() || e.panel(ctx, t, miui) != ready)) || ctx.Err() != nil || send(7+int(d-'0')) != nil {
			return pending
		}
	}
	if t.Notify != nil {
		t.Notify(Result{Status: Verifying})
	}
	// Allow auto-confirming ROMs to dismiss the panel before considering Enter.
	if waitContext(ctx, 300*time.Millisecond) != nil {
		return pending
	}
	if current() && e.panel(ctx, t, miui) == ready && ctx.Err() == nil && send(66) != nil {
		return pending
	}
	stable := 0
	_, err := e.waitFor(ctx, t.Serial, miui, 6*time.Second, func(s androidState) bool {
		if s.wake == Awake && s.lock == lockUnlocked {
			stable++
		} else {
			stable = 0
		}
		return stable >= 2
	})
	if err != nil || !current() {
		return pending
	}
	return Result{Status: Unlocked}
}
