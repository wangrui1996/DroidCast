package device

import (
	"context"
	"log"
	"remote-control/server/internal/deviceunlock"
	"time"
)

const (
	displayCheckInterval    = 3 * time.Second
	displayCheckTimeout     = 2 * time.Second
	displayOffConfirmations = 2
)

type wakeDevice interface{ WakeDevice(context.Context) error }

func (m *Manager) prepareDisplay(ctx context.Context, serial string) {
	wakeCtx, cancel := context.WithTimeout(ctx, displayCheckTimeout)
	_, err := m.adb.Shell(wakeCtx, serial, "input", "keyevent", "KEYCODE_WAKEUP")
	cancel()
	if err != nil {
		log.Printf("[device] initial wake failed: serial=%s error=%v", serial, err)
	}

}

func (m *Manager) sleepDisplay(ctx context.Context, serial string) error {
	if serial == "" {
		return nil
	}
	_, err := m.adb.Shell(ctx, serial, "input", "keyevent", "KEYCODE_SLEEP")
	return err
}

// One decision per confirmed OFF period. Unknown samples break consecutive
// confirmation. Failed wake requests are bounded until ON is observed.
type wakeDebounce struct {
	off, tries int
	sent       bool
}

func (w *wakeDebounce) observe(p deviceunlock.Power) bool {
	switch p {
	case deviceunlock.Awake, deviceunlock.Dozing:
		*w = wakeDebounce{}
	case deviceunlock.Asleep:
		w.off++
		if w.off >= displayOffConfirmations && !w.sent && w.tries < 2 {
			w.off = 0
			w.tries++
			return true
		}
	default:
		w.off = 0
	}
	return false
}
