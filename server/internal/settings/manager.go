package settings

import (
	"context"
	"remote-control/server/internal/adb"
	"strings"
	"sync"
	"sync/atomic"
)

type Manager struct {
	updateMu sync.Mutex
	store    *Store
	current  atomic.Pointer[Settings]
}

func NewManager(store *Store, initial Settings) *Manager {
	m := &Manager{store: store}
	v := clone(initial)
	m.current.Store(&v)
	return m
}
func (m *Manager) Get() Settings {
	p := m.current.Load()
	if p == nil {
		return Default()
	}
	return clone(*p)
}
func (m *Manager) Update(ctx context.Context, next Settings) error {
	m.updateMu.Lock()
	defer m.updateMu.Unlock()
	next.NetworkScanCIDR = strings.TrimSpace(next.NetworkScanCIDR)
	if err := next.Validate(); err != nil {
		return err
	}
	if next.NetworkScanCIDR != "" {
		p, _ := adb.DiscoveryPrefix(next.NetworkScanCIDR)
		next.NetworkScanCIDR = p.String()
	}
	// Persist first: a failed write must never expose an unpersisted runtime state.
	if err := m.store.Save(ctx, next); err != nil {
		return err
	}
	v := clone(next)
	m.current.Store(&v)
	return nil
}
func clone(v Settings) Settings {
	v.AllowedOrigins = append([]string(nil), v.AllowedOrigins...)
	if v.AllowedOrigins == nil {
		v.AllowedOrigins = []string{}
	}
	return v
}
