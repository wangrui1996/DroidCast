package device

import (
	"context"
	"log"
	"time"

	"remote-control/server/internal/deviceunlock"
)

const displayCheckTimeout = 2 * time.Second

func (m *Manager) prepareDisplay(ctx context.Context, serial string) {
	if err := deviceunlock.WakeDisplay(ctx, m.adb, serial); err != nil {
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
