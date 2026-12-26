package device

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"remote-control/server/internal/adb"
)

const identityTTL = 30 * time.Second

type identityInfo struct {
	serial, bootSerial, bootID string
}
type identityEntry struct {
	info  identityInfo
	until time.Time
}

// identityResolver is owned by Manager.connectMu. Cache only live transport
// instances; offline/disappeared endpoints are immediately evicted.
type identityResolver struct {
	client adb.Client
	cache  map[string]identityEntry
	pairs  map[[2]string]time.Time
}

func (r *identityResolver) reset() {
	r.cache = make(map[string]identityEntry)
	r.pairs = make(map[[2]string]time.Time)
}
func (r *identityResolver) prune(raw []adb.Device) {
	live := make(map[string]bool)
	for _, d := range raw {
		if d.State == "device" && d.TransportID != "" {
			live[identityKey(d)] = true
		}
	}
	for k, e := range r.cache {
		if !live[k] || time.Now().After(e.until) {
			delete(r.cache, k)
		}
	}
	for k, expiry := range r.pairs {
		if !live[k[0]] || !live[k[1]] || time.Now().After(expiry) {
			delete(r.pairs, k)
		}
	}
}
func (r *identityResolver) invalidate(key string) {
	delete(r.cache, key)
	for k := range r.pairs {
		if k[0] == key || k[1] == key {
			delete(r.pairs, k)
		}
	}
}
func identityKey(d adb.Device) string { return d.Serial + "|" + d.TransportID }

// Reject placeholder values and delimiters used by ADB endpoint/diagnostic IDs.
func validAndroidSerial(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	switch strings.ToLower(s) {
	case ".", "..", "unknown", "null", "none", "undefined", "0123456789abcdef", "1234567890":
		return false
	}
	onlyZero := true
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
		if c != '0' {
			onlyZero = false
		}
	}
	return !onlyZero
}
func validBootID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, c := range strings.ToLower(s) {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		if !(c >= 'a' && c <= 'f' || c >= '0' && c <= '9') {
			return false
		}
	}
	return s != "00000000-0000-0000-0000-000000000000"
}

func (r *identityResolver) read(ctx context.Context, d adb.Device, fresh bool) (identityInfo, error) {
	if d.State != "device" {
		return identityInfo{}, errors.New("ADB transport not authorized")
	}
	key := identityKey(d)
	if !fresh && d.TransportID != "" {
		if e, ok := r.cache[key]; ok && time.Now().Before(e.until) {
			return e.info, nil
		}
	}
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// One shell invocation, three fixed-order lines.
	out, err := r.client.Shell(check, d.Selector(), "getprop ro.serialno; getprop ro.boot.serialno; cat /proc/sys/kernel/random/boot_id 2>/dev/null || true")
	if err != nil {
		r.invalidate(key)
		return identityInfo{}, err
	}
	lines := strings.Split(strings.ReplaceAll(string(out), "\r", ""), "\n")
	info := identityInfo{serial: strings.TrimSpace(lines[0])}
	if !validAndroidSerial(info.serial) {
		r.invalidate(key)
		return identityInfo{}, errors.New("Android serial missing or invalid")
	}
	if len(lines) > 1 {
		info.bootSerial = strings.TrimSpace(lines[1])
		if !validAndroidSerial(info.bootSerial) {
			info.bootSerial = ""
		}
	}
	if len(lines) > 2 {
		info.bootID = strings.ToLower(strings.TrimSpace(lines[2]))
		if !validBootID(info.bootID) {
			info.bootID = ""
		}
	}
	if d.TransportID != "" {
		if old, ok := r.cache[key]; ok && old.info != info {
			r.invalidate(key)
		}
		r.cache[key] = identityEntry{info, time.Now().Add(identityTTL)}
	}
	return info, nil
}
func compatibleProperties(a, b adb.Device) bool {
	for _, p := range [][2]string{{a.Model, b.Model}, {a.Product, b.Product}, {a.Device, b.Device}} {
		if p[0] != "" && p[1] != "" && !strings.EqualFold(p[0], p[1]) {
			return false
		}
	}
	return true
}

type identifiedTransport struct {
	device adb.Device
	info   identityInfo
}

// The boot UUID is per running Android kernel. If inaccessible, verify access
// to the same temporary shell-owned random file instead. Never merge solely
// because two endpoints have the same model or a cloned ro.serialno.
func (r *identityResolver) same(ctx context.Context, a, b identifiedTransport, fresh bool) bool {
	if a.info.serial != b.info.serial || !compatibleProperties(a.device, b.device) {
		return false
	}
	if a.info.bootSerial != "" && b.info.bootSerial != "" && a.info.bootSerial != b.info.bootSerial {
		return false
	}
	if a.info.bootID != "" && b.info.bootID != "" {
		return a.info.bootID == b.info.bootID
	}
	keys := []string{identityKey(a.device), identityKey(b.device)}
	sort.Strings(keys)
	key := [2]string{keys[0], keys[1]}
	cacheable := a.device.TransportID != "" && b.device.TransportID != ""
	if !fresh && cacheable && time.Now().Before(r.pairs[key]) {
		return true
	}
	delete(r.pairs, key)
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return false
	}
	value := hex.EncodeToString(nonce[:])
	path := "/data/local/tmp/droidcast-identity-" + value
	check, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	defer func() {
		cleanup, done := context.WithTimeout(context.Background(), time.Second)
		defer done()
		_, _ = r.client.Shell(cleanup, a.device.Selector(), "rm", "-f", path)
	}()
	if _, err := r.client.Shell(check, a.device.Selector(), fmt.Sprintf("umask 077; printf %%s %s > %s", value, path)); err != nil {
		return false
	}
	out, err := r.client.Shell(check, b.device.Selector(), "cat", path)
	if err != nil || strings.TrimSpace(string(out)) != value {
		return false
	}
	if cacheable {
		r.pairs[key] = time.Now().Add(identityTTL)
	}
	return true
}

func diagnostic(d adb.Device, state string) adb.Device {
	// Separate namespace: not eligible for authorization or PIN storage.
	raw := d.Serial
	d.Serial = "unverified:" + raw
	d.ActiveSerial = raw
	d.IdentityVerified = false
	d.State = state
	if d.ConnectionType == "usb" {
		d.USBState = state
	} else {
		d.TCPState = state
	}
	return d
}

func (m *Manager) aggregate(ctx context.Context, raw []adb.Device, fresh bool) []adb.Device {
	r := &m.identity
	r.prune(raw)
	m.mu.RLock()
	selected := m.selected
	selectedID := m.selectedDeviceID
	m.mu.RUnlock()
	groups := make(map[string][]identifiedTransport)
	result := make([]adb.Device, 0, len(raw))
	for _, d := range raw {
		if d.State != "device" {
			result = append(result, diagnostic(d, d.State))
			continue
		}
		if d.TransportID == "" {
			result = append(result, diagnostic(d, "identity_unverified"))
			continue
		}
		info, err := r.read(ctx, d, fresh)
		if err != nil {
			result = append(result, diagnostic(d, "identity_unverified"))
			continue
		}
		groups[info.serial] = append(groups[info.serial], identifiedTransport{d, info})
	}
	for id, group := range groups {
		sort.Slice(group, func(i, j int) bool { return group[i].device.Serial < group[j].device.Serial })
		valid := true
		for i := 1; i < len(group) && valid; i++ {
			for j := 0; j < i; j++ {
				if !r.same(ctx, group[j], group[i], fresh) {
					valid = false
					break
				}
			}
		}
		if !valid {
			for _, t := range group {
				result = append(result, diagnostic(t.device, "identity_mismatch"))
			}
			continue
		}
		// Keep existing healthy selection, otherwise choose USB first in auto mode.
		var usb, tcp, active *adb.Device
		for i := range group {
			d := &group[i].device
			if d.ConnectionType == "usb" && (usb == nil || d.Selector() == selected && id == selectedID) {
				usb = d
			}
			if d.ConnectionType == "tcp" && (tcp == nil || d.Selector() == selected && id == selectedID) {
				tcp = d
			}
			if id == selectedID && d.Selector() == selected && m.allowedType(*d) {
				active = d
			}
		}
		if active == nil {
			if usb != nil && m.allowedType(*usb) {
				active = usb
			} else if tcp != nil && m.allowedType(*tcp) {
				active = tcp
			}
		}
		usable := active != nil
		if !usable {
			active = &group[0].device
		}
		d := *active
		d.Serial = id
		d.IdentityVerified = true
		d.ActiveSerial = active.Serial
		d.USBSerial, d.TCPSerial = "", ""
		d.USBState, d.TCPState = "disconnected", "disconnected"
		if usb != nil {
			d.USBSerial, d.USBState = usb.Serial, "device"
		}
		if tcp != nil {
			d.TCPSerial, d.TCPState = tcp.Serial, "device"
		}
		if !usable {
			d.State = "disabled"
			d.ActiveSerial = ""
			d.TransportID = ""
		}
		result = append(result, d)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Serial < result[j].Serial })
	return result
}
