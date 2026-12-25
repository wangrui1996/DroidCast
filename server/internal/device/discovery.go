package device

import (
	"context"
	"log"
	"sync"
	"time"

	"remote-control/server/internal/adb"
)

const networkDiscoveryInterval = 60 * time.Second

type discoveryState struct {
	config    func() (string, int)
	mu        sync.Mutex
	running   bool
	requested bool
}

// SetNetworkDiscovery must be called before Start.
func (m *Manager) SetNetworkDiscovery(config func() (string, int)) { m.discovery.config = config }

// RequestNetworkDiscovery coalesces pending requests and ignores requests
// during a scan. The normal ADB monitor remains independent.
func (m *Manager) RequestNetworkDiscovery() {
	d := &m.discovery
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.running {
		d.requested = true
	}
}

func (m *Manager) runDiscovery(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var lastCIDR string
	var lastPort int
	var finished time.Time
	initialized := false
	for {
		if ctx.Err() != nil {
			return
		}
		cidr, port := m.discovery.config()
		if !initialized || cidr != lastCIDR || port != lastPort {
			if cidr == "" {
				log.Printf("[discovery] network discovery disabled: please configure scan CIDR")
			} else if !initialized {
				log.Printf("[discovery] initialized: cidr=%s, port=%d, interval=%s", cidr, port, networkDiscoveryInterval)
			} else {
				log.Printf("[discovery] configuration updated: cidr=%s, port=%d", cidr, port)
			}
			initialized = true
		}
		d := &m.discovery
		d.mu.Lock()
		due := cidr != "" && (d.requested || cidr != lastCIDR || port != lastPort || time.Since(finished) >= networkDiscoveryInterval)
		d.requested = false
		if due {
			d.running = true
		}
		d.mu.Unlock()
		if due {
			m.discoverNetwork(ctx, cidr, port)
			finished = time.Now()
			d.mu.Lock()
			d.running = false
			d.mu.Unlock()
		}
		lastCIDR, lastPort = cidr, port
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *Manager) discoverNetwork(ctx context.Context, cidr string, port int) {
	listCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	list, err := m.adb.Devices(listCtx)
	cancel()
	if err != nil {
		log.Printf("[discovery] ADB list failed: %v", err)
		return
	}
	skip := make(map[string]bool)
	for _, d := range list {
		if d.State != "offline" {
			skip[d.Serial] = true
		}
	}
	// Saved endpoints are owned by the existing reconnect mechanism.
	m.reconnectMu.Lock()
	for serial := range m.reconnectTargets {
		skip[serial] = true
	}
	m.reconnectMu.Unlock()
	log.Printf("[discovery] scanning %s port %d", cidr, port)
	endpoints, err := adb.DiscoverEndpoints(ctx, cidr, port, skip)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("[discovery] scan failed: %v", err)
		}
		return
	}
	for _, endpoint := range endpoints {
		if ctx.Err() != nil {
			return
		}
		// Stop using stale configuration after an administrator changes it.
		if current, p := m.discovery.config(); current != cidr || p != port {
			return
		}
		connectCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := m.adb.Connect(connectCtx, endpoint)
		cancel()
		if err != nil {
			log.Printf("[discovery] ADB connection failed (%s): %v", endpoint, err)
		}
	}
	// The existing monitor reads adb devices and verifies physical identity.
	log.Printf("[discovery] scan finished: %d TCP candidate(s)", len(endpoints))
}
