package device

import (
	"context"
	"log"
	"strings"
	"time"

	"remote-control/server/internal/adb"
	u "remote-control/server/internal/deviceunlock"
	"remote-control/server/internal/transport"
)

// Only short bookkeeping uses displayMu. ADB I/O is isolated from discovery,
// connection changes, and the API's projection admission lock.
type displaySession struct {
	screen                              u.Screen
	uncertain                           bool
	id, serial                          string
	done, manual, exclusive, continuous bool
	next, quietUntil                    time.Time
	result                              u.Result
	wake                                wakeDebounce
	job                                 *displayJob
}
type displayJob struct {
	manual           bool
	id, serial       string
	ctx              context.Context
	cancel           context.CancelFunc
	done, continuous bool
	wake             wakeDebounce
}

func (m *Manager) SetViewerCount(count func() int) { m.viewers = count }

func (m *Manager) startDisplay(serial, id string, handoff bool) {
	m.displayMu.Lock()
	defer m.displayMu.Unlock()
	d := &m.display
	if d.job != nil {
		d.job.cancel()
	}
	if !handoff || d.id != id {
		*d = displaySession{id: id}
	} else if d.exclusive {
		d.result = u.Result{}
	}
	d.screen = u.Screen{}
	d.serial = serial
	d.job = nil
	d.exclusive = false
	d.wake = wakeDebounce{}
	d.next = time.Time{}
}
func (m *Manager) stopDisplay() { m.startDisplay("", "", false) }
func (m *Manager) cancelDisplay() {
	m.displayMu.Lock()
	defer m.displayMu.Unlock()
	if j := m.display.job; j != nil {
		j.cancel()
	}
	m.display.serial = ""
}

func (m *Manager) UnlockChanged(id string) {
	m.displayMu.Lock()
	defer m.displayMu.Unlock()
	d := &m.display
	if d.id != id {
		return
	}
	if d.job != nil {
		d.job.cancel()
	}
	if !d.exclusive {
		d.uncertain = false
	}
	d.manual = false
	d.done = false
	d.continuous = false
	d.result = u.Result{}
	d.next = time.Time{}
}
func (m *Manager) displayStatus(id string) (*u.Result, *u.Screen) {
	m.displayMu.Lock()
	defer m.displayMu.Unlock()
	d := &m.display
	if d.id != id || id == "" || d.serial == "" {
		return nil, nil
	}
	r, v := d.result, d.screen
	if r.Status == "" {
		return nil, &v
	}
	return &r, &v
}

// Both transports use the same gate. A deliberate power/sleep action
// suspends automatic wake and unlock until a new logical session.
func (m *Manager) ForwardControl(ctx context.Context, ev transport.ControlEvent, send transport.ControlHandler) error {
	m.displayMu.Lock()
	d := &m.display
	power := ev.Type == "system" && ev.Action == "power" || ev.Type == "key" && (ev.KeyCode == 26 || ev.KeyCode == 223)
	cancel := ev.Type == "system" && ev.Action == "cancel_unlock"
	if ev.Type == "manual_pin" || (cancel && d.manual && !d.exclusive) {
		m.displayMu.Unlock()
		return nil
	}
	// A real gesture on a locked screen takes priority over pending automation.
	takeover := !d.manual && !d.exclusive && (d.screen.Lock == "locked" || !d.done && d.screen.Lock != "unlocked") &&
		(ev.Type == "text" || ev.Type == "pointer" && ev.Action == "down")
	if power || cancel || takeover {
		d.manual = true
		if d.job != nil {
			d.job.cancel()
		}
		d.next = time.Time{}
		d.result = u.Result{Status: "manual"}
		if d.uncertain {
			d.result = u.Result{Status: u.Suspended, Reason: "result_unknown"}
		}
	} else if d.exclusive {
		m.displayMu.Unlock()
		return nil
	}
	d.quietUntil = time.Now().Add(2500 * time.Millisecond)
	m.displayMu.Unlock()
	if cancel {
		return nil
	}
	return send(ctx, ev)
}

func (m *Manager) monitorDisplay(ctx context.Context) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			m.cancelDisplay()
			return
		case now := <-ticker.C:
			live := m.viewers != nil && m.viewers() > 0 && m.scrcpy != nil && m.scrcpy.Running()
			m.displayMu.Lock()
			d := &m.display
			if !live || d.serial == "" {
				if d.job != nil {
					d.job.cancel()
				}
			} else if d.job == nil && !now.Before(d.next) && (d.manual || !now.Before(d.quietUntil)) {
				c, cancel := context.WithTimeout(ctx, 60*time.Second)
				j := &displayJob{id: d.id, serial: d.serial, ctx: c, cancel: cancel, manual: d.manual, done: d.done, continuous: d.continuous, wake: d.wake}
				d.job = j
				go m.runDisplay(j)
			}
			m.displayMu.Unlock()
		}
	}
}

func (m *Manager) runDisplay(j *displayJob) {
	defer j.cancel()
	r := m.checkDisplay(j)
	m.displayMu.Lock()
	defer m.displayMu.Unlock()
	d := &m.display
	if d.job != j {
		return
	}
	d.job = nil
	d.exclusive = false
	if j.ctx.Err() == context.Canceled {
		if d.uncertain {
			d.manual = true
			d.result = u.Result{Status: u.Suspended, Reason: "result_unknown"}
		} else if !d.manual {
			d.result = u.Result{}
		}
		return
	}
	delay := displayCheckInterval
	if d.screen.Lock == "locked" || d.screen.Lock == "unknown" {
		delay = time.Second
	}
	if r.Status == u.Failed || r.Status == u.Suspended {
		if d.screen.Lock == "unlocked" {
			d.screen = u.Screen{Power: "awake", Lock: "unknown"}
		}
		delay = 300 * time.Millisecond
	}
	d.next = time.Now().Add(delay)
	d.wake = j.wake
	d.continuous = j.continuous
	if j.ctx.Err() == context.DeadlineExceeded && r.Status != u.Suspended {
		r = u.Result{Status: u.Failed, Reason: "timeout"}
		if d.uncertain {
			r = u.Result{Status: u.Suspended, Reason: "result_unknown"}
		}
	}
	if r.Status == "" {
		return
	}
	if r.Status == u.Unlocked {
		d.screen = u.Screen{Power: "awake", Lock: "unlocked"}
		d.uncertain = false
	}
	if r != d.result && (r.Status == u.Failed || r.Status == u.Suspended) {
		log.Printf("[unlock] status=%s reason=%s", r.Status, r.Reason)
	}
	d.finish(r)
}

func (d *displaySession) finish(r u.Result) {
	d.result = r
	switch r.Status {
	case u.Failed, u.Suspended:
		// No automatic retry (including continuous mode) after a failed attempt.
		d.manual, d.done, d.continuous = true, true, false
	case u.Disabled, u.Unlocked:
		if r.Status != u.Unlocked {
			d.continuous = false
		}
		d.done = true
	}
}

// No shared resolver cache access from this worker.
func (m *Manager) displayIdentity(c context.Context, j *displayJob) (identityInfo, bool) {
	if c.Err() != nil || !strings.HasPrefix(j.serial, "transport:") || m.viewers() == 0 || !m.scrcpy.Running() {
		return identityInfo{}, false
	}
	resolver := identityResolver{client: m.adb}
	info, err := resolver.read(c, adb.Device{State: "device", ActiveSerial: j.serial}, true)
	return info, err == nil && info.serial == j.id
}
func (m *Manager) displayPower(ctx context.Context, j *displayJob) u.Power {
	c, cancel := context.WithTimeout(ctx, displayCheckTimeout)
	raw, err := m.adb.Shell(c, j.serial, "dumpsys", "power")
	cancel()
	if err != nil {
		j.wake.observe(u.Unknown)
		return u.Unknown
	}
	power := u.ParsePower(string(raw))
	if !j.manual && j.wake.observe(power) && ctx.Err() == nil && m.viewers() > 0 {
		if w, ok := m.scrcpy.(wakeDevice); ok {
			c, stop := context.WithTimeout(ctx, displayCheckTimeout)
			j.wake.sent = w.WakeDevice(c) == nil
			stop()
		}
	}
	return power
}

func (m *Manager) unlockTarget(j *displayJob, boot string) u.Target {
	ctx := j.ctx
	return u.Target{ID: j.id, Serial: j.serial, Boot: boot,
		Valid: func(c context.Context) bool {
			fresh, ok := m.displayIdentity(c, j)
			return ok && fresh.bootID == boot && c.Err() == nil && m.viewers() > 0
		},
		Begin: func() bool {
			m.displayMu.Lock()
			defer m.displayMu.Unlock()
			d := &m.display
			if d.job != j || ctx.Err() != nil || d.manual || d.uncertain || time.Now().Before(d.quietUntil) {
				return false
			}
			d.exclusive = true
			return true
		},
		Notify: func(r u.Result) {
			m.displayMu.Lock()
			defer m.displayMu.Unlock()
			if m.display.job == j && ctx.Err() == nil {
				if r.Status == u.Entering {
					m.display.uncertain = true
				}
				m.display.result = r
			}
		},
	}
}

func (m *Manager) checkDisplay(j *displayJob) u.Result {
	ctx := j.ctx
	passive := j.manual || (j.done && !j.continuous)
	info, ok := m.displayIdentity(ctx, j)
	if !ok {
		// A failed background sample is not proof of a device change. Keep
		// checking identity; a positive mismatch still triggers verification.
		if info.serial == "" {
			return u.Result{}
		}
		if ctx.Err() == nil && m.viewers() > 0 {
			m.connectMu.Lock()
			m.mu.RLock()
			current := m.selected == j.serial && m.selectedDeviceID == j.id
			m.mu.RUnlock()
			if current && ctx.Err() == nil && !m.verifySelector(ctx, j.serial, j.id) && ctx.Err() == nil {
				m.clearCapture(StateDisconnected, "ADB device identity verification failed")
			}
			m.connectMu.Unlock()
		}
		return u.Result{}
	}
	if m.unlocker == nil {
		return u.Result{}
	}
	if passive {
		m.observeDisplay(j, m.displayPower(ctx, j))
		return u.Result{}
	}
	p, err := m.unlocker.Store.UnlockPolicy(ctx, j.id)
	power := m.displayPower(ctx, j)
	observeOnly := err != nil || !p.Enabled || p.Block != ""
	if observeOnly || power == u.Asleep || power == u.Unknown {
		m.observeDisplay(j, power)
		if power == u.Asleep || power == u.Unknown {
			return u.Result{}
		}
		if err != nil {
			return u.Result{Status: u.Failed, Reason: "config_error"}
		}
		if !p.Enabled {
			return u.Result{Status: u.Disabled}
		}
		return u.Result{Status: u.Suspended, Reason: p.Block}
	}
	j.continuous = p.Mode == u.Continuous
	result := m.unlocker.Check(ctx, m.unlockTarget(j, info.bootID), p, power)
	if result.Status == u.Failed || result.Status == u.Suspended {
		m.displayMu.Lock()
		if m.display.job == j && ctx.Err() == nil {
			m.display.screen = u.Screen{Power: "awake", Lock: "unknown"}
		}
		m.displayMu.Unlock()
	}
	return result
}

func (m *Manager) observeDisplay(j *displayJob, power u.Power) {
	v := m.unlocker.Observe(j.ctx, j.serial, power)
	m.displayMu.Lock()
	defer m.displayMu.Unlock()
	d := &m.display
	if d.job != j || j.ctx.Err() != nil {
		return
	}
	d.screen = v
	if v.Lock == "unlocked" && (d.result.Status == u.Failed || d.result.Status == "manual" || d.result.Status == u.Suspended) {
		// UI observation cannot release a durable automatic PIN claim.
		d.result = u.Result{Status: u.Unlocked}
	}
}
