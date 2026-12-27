package adb

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const DefaultDiscoveryPort = 5555
const discoveryMaxAddresses = 1024
const discoveryWorkers = 32
const discoveryTimeout = 500 * time.Millisecond

// DiscoveryPrefix accepts only private IPv4 LANs, bounded to 1024 addresses.
func DiscoveryPrefix(cidr string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(strings.TrimSpace(cidr))
	if err != nil || !p.Addr().Is4() || p.Bits() < 22 || p.Bits() > 30 {
		return netip.Prefix{}, fmt.Errorf("networkScanCIDR must be a private IPv4 CIDR (/22 through /30)")
	}
	p = p.Masked()
	if !p.Addr().IsPrivate() {
		return netip.Prefix{}, fmt.Errorf("networkScanCIDR must be a private IPv4 network")
	}
	return p, nil
}

// DefaultDiscoveryCIDR uses the OS-selected IPv4 route. UDP Dial selects a
// local address without sending a packet. No suitable route means disabled.
func DefaultDiscoveryCIDR() string {
	c, err := net.DialTimeout("udp4", "1.1.1.1:53", time.Second)
	if err != nil {
		log.Printf("[discovery] default IPv4 route detection failed: %v", err)
		return ""
	}
	ip := c.LocalAddr().(*net.UDPAddr).IP
	c.Close()
	ifaces, err := net.Interfaces()
	if err != nil {
		log.Printf("[discovery] network interface enumeration failed: %v", err)
		return ""
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok || !n.IP.Equal(ip) {
				continue
			}
			network := n.String()
			log.Printf("[discovery] detected local network: %s", network)
			ones, bits := n.Mask.Size()
			if bits == 32 && (uint64(1)<<(bits-ones)) > discoveryMaxAddresses {
				log.Printf("[discovery] default network exceeds maximum scan size (%d addresses)", discoveryMaxAddresses)
				continue
			}
			p, err := DiscoveryPrefix(network)
			if err == nil {
				return p.String()
			}
			log.Printf("[discovery] default network rejected: %v", err)
		}
	}
	log.Printf("[discovery] no suitable default scan network found for local IP %s", ip)
	return ""
}

// DiscoverEndpoints probes only the configured port. A TCP listener is a
// candidate, not proof of ADB authorization or device identity.
func DiscoverEndpoints(ctx context.Context, cidr string, port int, skip map[string]bool) ([]string, error) {
	p, err := DiscoveryPrefix(cidr)
	if err != nil {
		return nil, err
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid discovery port")
	}
	jobs := make(chan string)
	var wg sync.WaitGroup
	var mu sync.Mutex
	result := []string{}
	for i := 0; i < discoveryWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := net.Dialer{Timeout: discoveryTimeout}
			for endpoint := range jobs {
				if ctx.Err() != nil {
					return
				}
				c, err := d.DialContext(ctx, "tcp4", endpoint)
				if err != nil {
					continue
				}
				c.Close()
				mu.Lock()
				result = append(result, endpoint)
				mu.Unlock()
			}
		}()
	}
loop:
	for ip := p.Addr().Next(); p.Contains(ip.Next()); ip = ip.Next() {
		endpoint := net.JoinHostPort(ip.String(), strconv.Itoa(port))
		if skip[endpoint] {
			continue
		}
		select {
		case jobs <- endpoint:
		case <-ctx.Done():
			break loop
		}
	}
	close(jobs)
	wg.Wait()
	return result, ctx.Err()
}
