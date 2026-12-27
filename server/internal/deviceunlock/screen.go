package deviceunlock

import (
	"context"
	"time"
)

// Screen describes observation, independently of the administrator's policy.
type Screen struct {
	Power                string `json:"power"`
	Lock                 string `json:"lock"`
	Panel                string `json:"panel"`
	VideoHidden          bool   `json:"videoHidden"`
	Resuming             bool   `json:"resuming"`
	ManualInputAvailable bool   `json:"manualInputAvailable"`
	Ticket               string `json:"ticket,omitempty"`
}

func (e *Executor) Observe(ctx context.Context, serial string, power Power, miui, detail bool) Screen {
	out := Screen{Power: [...]string{"unknown", "awake", "asleep", "dozing"}[power], Lock: "unknown", Panel: "unknown"}
	if power == Asleep || power == Unknown {
		return out
	}
	s, err := e.inspect(ctx, serial, power, miui)
	if err != nil {
		if s.lock == lockLocked {
			out.Lock = "locked"
		}
		return out
	}
	switch s.lock {
	case lockUnlocked:
		out.Lock = "unlocked"
	case lockLocked:
		out.Lock = "locked"
		if detail && s.interactive() {
			p := s.surface
			if p == uncertain {
				p = e.readPanel(ctx, serial)
			}
			switch p {
			case ready:
				out.Panel = "pin"
			case closed:
				out.Panel = "lockscreen"
			case passwordPanel:
				out.Panel = "password"
			case patternPanel:
				out.Panel = "pattern"
			}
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

// Manual input never reads or changes the administrator's stored PIN.
func (e *Executor) Manual(ctx context.Context, t Target, pin string, miui bool, send func(int) error) Result {
	if !ValidPIN(pin) || t.Boot == "" || t.Valid == nil || !t.Valid(ctx) || e.panel(ctx, t, miui) != ready {
		return Result{Failed, "panel_changed"}
	}
	return e.enter(ctx, t, pin, miui, func() bool { return ctx.Err() == nil && t.Valid(ctx) }, send)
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
		if (i > 0 && (e.panel(ctx, t, miui) != ready || !current())) || send(7+int(d-'0')) != nil {
			return pending
		}
	}
	if t.Notify != nil {
		t.Notify(Result{Status: Verifying})
	}
	if e.panel(ctx, t, miui) == ready && current() && send(66) != nil {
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
