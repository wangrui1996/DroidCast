package device

import (
	"context"
	"errors"
	"log"
	"strings"

	"remote-control/server/internal/adb"
	u "remote-control/server/internal/deviceunlock"
	"remote-control/server/internal/transport"
)

// The authenticated transport binds this check to its original device and
// login. No identity, PIN or permissions are accepted from control messages.
type unlockAccessKey struct{}

func WithUnlockAccess(ctx context.Context, allowed func(context.Context, string) bool) context.Context {
	return context.WithValue(ctx, unlockAccessKey{}, allowed)
}

type displaySession struct {
	id, serial string
	result     u.Result
	job        *displayJob
}
type displayJob struct {
	id, serial string
	ctx        context.Context
	cancel     context.CancelFunc
	allowed    func(context.Context, string) bool
	send       transport.ControlHandler
}

func (m *Manager) SetViewerCount(count func() int) { m.viewers = count }

func (m *Manager) startDisplay(serial, id string) {
	m.displayMu.Lock()
	defer m.displayMu.Unlock()
	if j := m.display.job; j != nil {
		j.cancel()
	}
	m.display = displaySession{id: id, serial: serial}
}

func (m *Manager) stopDisplay() { m.startDisplay("", "") }

func (m *Manager) UnlockChanged(id string) {
	m.displayMu.Lock()
	defer m.displayMu.Unlock()
	if m.display.id != id {
		return
	}
	if j := m.display.job; j != nil {
		j.cancel()
	}
	m.display.result = u.Result{}
}

func (m *Manager) displayStatus(id string) *u.Result {
	m.displayMu.Lock()
	defer m.displayMu.Unlock()
	d := &m.display
	if d.id != id || id == "" || d.result.Status == "" {
		return nil
	}
	r := d.result
	return &r
}

// Only an explicit unlock action starts a job. Holding displayMu across
// admission makes concurrent clicks from different viewers idempotent.
func (m *Manager) ForwardControl(ctx context.Context, ev transport.ControlEvent, send transport.ControlHandler) error {
	if ev.Type == "system" && ev.Action == "unlock" {
		return m.requestUnlock(ctx, send)
	}
	power := ev.Type == "system" && ev.Action == "power" || ev.Type == "key" && (ev.KeyCode == 26 || ev.KeyCode == 223)
	cancel := ev.Type == "system" && ev.Action == "cancel_unlock"
	m.displayMu.Lock()
	d := &m.display
	if power || cancel {
		if d.job != nil {
			d.job.cancel()
		}
		d.result = u.Result{}
	} else if d.job != nil {
		m.displayMu.Unlock()
		return nil
	} else if ev.Type == "text" || ev.Type == "pointer" && ev.Action == "down" && d.result.Status == u.Unlocked {
		d.result = u.Result{}
	}
	m.displayMu.Unlock()
	if cancel {
		return nil
	}
	return send(ctx, ev)
}

func (m *Manager) requestUnlock(ctx context.Context, send transport.ControlHandler) error {
	allowed, ok := ctx.Value(unlockAccessKey{}).(func(context.Context, string) bool)
	if !ok || allowed == nil || ctx.Err() != nil || m.unlocker == nil || send == nil {
		return errors.New("unlock unavailable")
	}
	m.displayMu.Lock()
	defer m.displayMu.Unlock()
	d := &m.display
	if d.job != nil {
		return nil
	}
	if d.id == "" || d.serial == "" {
		return errors.New("no active device")
	}
	c, cancel := context.WithTimeout(ctx, u.JobTimeout)
	j := &displayJob{id: d.id, serial: d.serial, ctx: c, cancel: cancel, allowed: allowed, send: send}
	d.job = j
	d.result = u.Result{Status: u.Preparing}
	go m.runDisplay(j)
	return nil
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
	if j.ctx.Err() == context.Canceled {
		d.result = u.Result{}
		return
	}
	if j.ctx.Err() == context.DeadlineExceeded && r.Status != u.Suspended && r.Status != u.Unlocked {
		r = u.Result{Status: u.Failed, Reason: "timeout"}
	}
	d.result = r
	if r.Status == u.Failed || r.Status == u.Suspended {
		log.Printf("[unlock] status=%s reason=%s", r.Status, r.Reason)
	}
}

func (m *Manager) live(j *displayJob) bool {
	return j.ctx.Err() == nil && m.viewers != nil && m.viewers() > 0 && m.scrcpy != nil && m.scrcpy.Running()
}

func (m *Manager) displayIdentity(c context.Context, j *displayJob) (identityInfo, bool) {
	if c.Err() != nil || !m.live(j) || !strings.HasPrefix(j.serial, "transport:") || !j.allowed(c, j.id) {
		return identityInfo{}, false
	}
	resolver := identityResolver{client: m.adb}
	info, err := resolver.read(c, adb.Device{State: "device", ActiveSerial: j.serial}, true)
	return info, err == nil && info.serial == j.id && info.bootID != "" && c.Err() == nil
}

func (m *Manager) unlockTarget(j *displayJob, boot string) u.Target {
	return u.Target{ID: j.id, Serial: j.serial, Boot: boot,
		SendKey: func(c context.Context, code int) error {
			if c.Err() != nil || !m.live(j) {
				return context.Canceled
			}
			return j.send(c, transport.ControlEvent{Type: "key", KeyCode: code})
		},
		Valid: func(c context.Context) bool {
			fresh, ok := m.displayIdentity(c, j)
			return ok && fresh.bootID == boot && m.live(j)
		},
		Notify: func(r u.Result) {
			m.displayMu.Lock()
			defer m.displayMu.Unlock()
			if m.display.job == j && j.ctx.Err() == nil {
				m.display.result = r
			}
		},
	}
}

func (m *Manager) checkDisplay(j *displayJob) u.Result {
	ctx := j.ctx
	if !m.live(j) || !j.allowed(ctx, j.id) {
		return u.Result{Status: u.Failed, Reason: "access_denied"}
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
	info, ok := m.displayIdentity(ctx, j)
	if !ok {
		return u.Result{Status: u.Failed, Reason: "identity_unknown"}
	}
	v, power := m.unlocker.Detector.Observe(ctx, j.serial)
	return m.unlocker.Check(ctx, m.unlockTarget(j, info.bootID), p, v, power)
}
