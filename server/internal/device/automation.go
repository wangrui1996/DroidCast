package device

import (
	"context"
	"strings"
	"time"

	"remote-control/server/internal/adb"
	u "remote-control/server/internal/deviceunlock"
	"remote-control/server/internal/transport"
)

// Only short bookkeeping uses displayMu. ADB I/O is isolated from discovery,
// connection changes, and the API's projection admission lock.
type displaySession struct {
	id, serial                          string
	done, manual, exclusive, continuous bool
	failures                            int
	next, quietUntil                    time.Time
	result                              u.Result
	wake                                wakeDebounce
	job                                 *displayJob
}
type displayJob struct {
	id, serial       string
	ctx              context.Context
	cancel           context.CancelFunc
	done, continuous bool
	wake             wakeDebounce
}

func (m *Manager) SetInputPrivacy(f func(bool)) { m.hideInput = f }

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
	d.done = false
	d.continuous = false
	d.failures = 0
	d.result = u.Result{}
	d.next = time.Time{}
}
func (m *Manager) unlockStatus(id string) *u.Result {
	m.displayMu.Lock()
	defer m.displayMu.Unlock()
	r := m.display.result
	if m.display.id != id || id == "" || r.Status == "" {
		return nil
	}
	return &r
}

// Both transports use the same gate. A deliberate power/sleep action
// suspends automatic wake and unlock until a new logical session.
func (m *Manager) ForwardControl(ctx context.Context, ev transport.ControlEvent, send transport.ControlHandler) error {
	m.displayMu.Lock()
	d := &m.display
	power := ev.Type == "system" && ev.Action == "power" || ev.Type == "key" && (ev.KeyCode == 26 || ev.KeyCode == 223)
	cancel := ev.Type == "system" && ev.Action == "cancel_unlock"
	if cancel && !d.exclusive {
		m.displayMu.Unlock()
		return nil
	}
	if power || cancel {
		d.manual = true
		if d.job != nil {
			d.job.cancel()
		}
		d.result = u.Result{Status: "manual"}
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
				c, cancel := context.WithTimeout(ctx, 28*time.Second)
				j := &displayJob{id: d.id, serial: d.serial, ctx: c, cancel: cancel, done: d.done, continuous: d.continuous, wake: d.wake}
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
	d.job = nil
	d.exclusive = false
	if j.ctx.Err() == context.Canceled {
		if !d.manual {
			d.result = u.Result{}
		}
		return
	}
	d.next = time.Now().Add(displayCheckInterval)
	d.wake = j.wake
	d.continuous = j.continuous
	if j.ctx.Err() == context.DeadlineExceeded && r.Status != u.Suspended {
		r = u.Result{Status: u.Failed, Reason: "timeout"}
	}
	if r.Status == "" {
		return
	}
	d.result = r
	switch r.Status {
	case u.Failed:
		d.failures++
		d.done = d.failures >= 2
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
	if j.wake.observe(power) && ctx.Err() == nil && m.viewers() > 0 {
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
			if d.job != j || ctx.Err() != nil || d.manual || time.Now().Before(d.quietUntil) {
				return false
			}
			d.exclusive = true
			return true
		},
		Notify: func(r u.Result) {
			m.displayMu.Lock()
			defer m.displayMu.Unlock()
			if m.display.job == j && ctx.Err() == nil {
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
		return u.Result{}
	}
	m.displayMu.Lock()
	manual := m.display.manual
	m.displayMu.Unlock()
	if manual {
		return u.Result{}
	}
	power := m.displayPower(ctx, j)
	if power == u.Asleep || power == u.Unknown || m.unlocker == nil {
		return u.Result{}
	}
	// Terminal results are cached until an administrator changes the
	// configuration or a new projection starts. No PIN is cached.
	if j.done && !j.continuous {
		return u.Result{}
	}
	p, err := m.unlocker.Store.UnlockPolicy(ctx, j.id)
	if err != nil {
		return u.Result{Status: u.Failed, Reason: "config_error"}
	}
	if !p.Enabled {
		return u.Result{Status: u.Disabled}
	}
	if p.Block != "" {
		return u.Result{Status: u.Suspended, Reason: p.Block}
	}
	j.continuous = p.Mode == u.Continuous

	return m.unlocker.Check(ctx, m.unlockTarget(j, info.bootID), p, power)
}
