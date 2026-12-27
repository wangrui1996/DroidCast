package device

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	observed                            time.Time
	hidden, uncertain                   bool
	boot                                string
	id, serial                          string
	done, manual, exclusive, continuous bool
	failures                            int
	next, quietUntil                    time.Time
	result                              u.Result
	wake                                wakeDebounce
	job                                 *displayJob
}
type displayJob struct {
	manual           bool
	submit           func(u.Target, bool) u.Result
	boot             string
	id, serial       string
	ctx              context.Context
	cancel           context.CancelFunc
	done, continuous bool
	wake             wakeDebounce
}

func (m *Manager) SetInputPrivacy(f func(bool), resuming func() bool) {
	m.hideInput = f
	m.resuming = resuming
}

func (m *Manager) SetViewerCount(count func() int) { m.viewers = count }

func (m *Manager) startDisplay(serial, id string, handoff bool) {
	m.displayMu.Lock()
	defer m.displayMu.Unlock()
	d := &m.display
	if d.job != nil {
		d.job.cancel()
	}
	if d.exclusive && m.hideInput != nil {
		m.hideInput(false)
	}
	if !handoff || d.id != id {
		*d = displaySession{id: id}
	} else if d.exclusive {
		d.result = u.Result{}
	}
	d.screen = u.Screen{}
	d.hidden = false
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
	d.screen.Ticket = ""
	if d.result.Reason == "result_unknown" && !d.exclusive {
		d.uncertain = false
	}
	d.manual = false
	d.done = false
	d.continuous = false
	d.failures = 0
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
	v.VideoHidden = d.hidden
	v.Resuming = m.resuming != nil && m.resuming()
	v.ManualInputAvailable = d.canSubmit()
	if !v.ManualInputAvailable {
		v.Ticket = ""
	}
	if r.Status == "" {
		return nil, &v
	}
	return &r, &v
}

func (d *displaySession) canSubmit() bool {
	return d.manual && !d.exclusive && !d.uncertain && d.boot != "" && d.screen.Ticket != "" && d.screen.Panel == "pin" && time.Since(d.observed) < 10*time.Second
}

// Start a single bounded job. Transport callbacks have a two-second lifetime.
// Session replacement, viewer loss and manual cancellation cancel this job.
func (m *Manager) submitLocked(ev transport.ControlEvent, send transport.ControlHandler) {
	d := &m.display
	if !d.canSubmit() || ev.Action != d.screen.Ticket || !u.ValidPIN(ev.Text) || m.unlocker == nil {
		return
	}
	if d.job != nil {
		d.job.cancel()
	}
	c, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	j := &displayJob{id: d.id, serial: d.serial, ctx: c, cancel: cancel, manual: true, done: true, boot: d.boot}
	j.submit = func(t u.Target, miui bool) u.Result {
		return m.unlocker.Manual(c, t, ev.Text, miui, func(code int) error {
			return send(c, transport.ControlEvent{Type: "key", KeyCode: code})
		})
	}
	d.screen.Ticket = ""
	d.exclusive = true
	d.result = u.Result{Status: u.Preparing}
	d.job = j
	go m.runDisplay(j)
}

// Both transports use the same gate. A deliberate power/sleep action
// suspends automatic wake and unlock until a new logical session.
func (m *Manager) ForwardControl(ctx context.Context, ev transport.ControlEvent, send transport.ControlHandler) error {
	m.displayMu.Lock()
	d := &m.display
	power := ev.Type == "system" && ev.Action == "power" || ev.Type == "key" && (ev.KeyCode == 26 || ev.KeyCode == 223)
	cancel := ev.Type == "system" && ev.Action == "cancel_unlock"
	if ev.Type == "manual_pin" {
		m.submitLocked(ev, send)
		m.displayMu.Unlock()
		return nil
	}
	if cancel && d.manual && !d.exclusive {
		m.displayMu.Unlock()
		return nil
	}
	if power || cancel {
		d.manual = true
		if d.job != nil {
			d.job.cancel()
		}
		d.screen.Ticket = ""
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
			} else if d.job == nil && !now.Before(d.next) {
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
	if d.exclusive && m.hideInput != nil {
		m.hideInput(false)
	}
	d.hidden = false
	d.job = nil
	d.exclusive = false
	if j.ctx.Err() == context.Canceled {
		if d.uncertain {
			d.result = u.Result{Status: u.Suspended, Reason: "result_unknown"}
		} else if !d.manual || j.submit != nil && d.result.Status == u.Preparing {
			d.result = u.Result{}
		}
		return
	}
	delay := displayCheckInterval
	if d.screen.Lock == "locked" || d.screen.Lock == "unknown" {
		delay = time.Second
	}
	if d.manual && d.screen.Panel == "pin" {
		delay = 500 * time.Millisecond
	}
	if r.Status == u.Failed || r.Status == u.Suspended {
		if d.screen.Lock == "unlocked" {
			d.screen = u.Screen{Power: "awake", Lock: "unknown", Panel: "unknown"}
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
		d.screen = u.Screen{Power: "awake", Lock: "unlocked", Panel: "unknown"}
		d.uncertain = false
	}
	if r != d.result && (r.Status == u.Failed || r.Status == u.Suspended) {
		log.Printf("[unlock] status=%s reason=%s", r.Status, r.Reason)
	}
	d.result = r
	switch r.Status {
	case u.Failed:
		d.failures++
		d.done = d.failures >= 2 || r.Reason == "unsupported_panel" || r.Reason == "panel_changed" || r.Reason == "claim_denied"
		if d.done {
			d.continuous = false
		}
	case u.Suspended, u.Disabled, u.Unlocked:
		if r.Status != u.Unlocked {
			d.continuous = false
		}
		d.done = true
		d.failures = 0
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
					m.display.hidden = true
				}
				if r.Status == u.Entering && m.hideInput != nil {
					m.hideInput(true)
				}
				m.display.result = r
			}
		},
	}
}

func (m *Manager) checkDisplay(j *displayJob) u.Result {
	ctx := j.ctx
	info, ok := m.displayIdentity(ctx, j)
	if !ok {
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
		if j.submit != nil {
			return u.Result{Status: u.Failed, Reason: "identity_unknown"}
		}
		return u.Result{}
	}
	if m.unlocker == nil {
		return u.Result{}
	}
	p, err := m.unlocker.Store.UnlockPolicy(ctx, j.id)
	miui := p.Strategy == u.StrategyXiaomiMIUI
	if j.submit != nil {
		if err != nil || info.bootID != j.boot || p.Block == "result_unknown" {
			return u.Result{Status: u.Failed, Reason: "session_changed"}
		}
		return j.submit(m.unlockTarget(j, j.boot), miui)
	}
	power := m.displayPower(ctx, j)
	observeOnly := j.manual || (j.done && !j.continuous) || err != nil || !p.Enabled || p.Block != ""
	if observeOnly || power == u.Asleep || power == u.Unknown {
		v := m.unlocker.Observe(ctx, j.serial, power, miui, true)
		m.displayMu.Lock()
		d := &m.display
		if d.job != j || ctx.Err() != nil {
			m.displayMu.Unlock()
			return u.Result{}
		}
		if v.Lock == "unlocked" {
			d.uncertain = false
			if d.result.Status == u.Failed || d.result.Status == "manual" || (d.result.Status == u.Suspended && p.Block == "") {
				d.result = u.Result{Status: u.Unlocked}
			}
		}
		if p.Block == "result_unknown" {
			d.uncertain = true
			d.result = u.Result{Status: u.Suspended, Reason: "result_unknown"}
		}
		if j.manual && v.Panel == "pin" && !d.uncertain && err == nil {
			if d.boot == info.bootID {
				v.Ticket = d.screen.Ticket
			}
			if v.Ticket == "" {
				var token [16]byte
				if _, err := rand.Read(token[:]); err == nil {
					v.Ticket = hex.EncodeToString(token[:])
				}
			}
		}
		d.screen, d.observed, d.boot = v, time.Now(), info.bootID
		m.displayMu.Unlock()
		if j.manual || (j.done && !j.continuous) || power == u.Asleep || power == u.Unknown {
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
			m.display.screen = u.Screen{Power: "awake", Lock: "unknown", Panel: "unknown"}
		}
		m.displayMu.Unlock()
	}
	return result
}
