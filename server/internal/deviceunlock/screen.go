package deviceunlock

import "context"

// Screen describes observation, independently of the administrator's policy.
type Screen struct {
	Power string `json:"power"`
	Lock  string `json:"lock"`
}

func (e *ScreenDetector) Observe(ctx context.Context, serial string) (Screen, Power) {
	s := e.sample(ctx, serial, false)
	out := Screen{Power: [...]string{"unknown", "awake", "asleep", "dozing"}[s.wake], Lock: "unknown"}
	if s.wake == Awake {
		switch s.lock {
		case lockLocked:
			out.Lock = "locked"
		case lockUnlocked:
			out.Lock = "unlocked"
		}
	}
	return out, s.wake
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
