package device

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"remote-control/server/internal/adb"
	"remote-control/server/internal/deviceunlock"
	"remote-control/server/internal/videoquality"
)

type Scrcpy interface {
	Start(context.Context, string) error
	Stop() error
	Running() bool
}

type Manager struct {
	discovery       discoveryState
	adb             adb.Client
	scrcpy          Scrcpy
	unlocker        *deviceunlock.Executor
	preferredSerial string
	mode            string
	monitorInterval time.Duration

	// Display monitoring is scoped to the selected Scrcpy session. A single
	// wake attempt is made for each confirmed OFF period; observing ON rearms it.
	displayMu       sync.Mutex
	displaySerial   string
	displayOffCount int
	displayWakeSent bool

	// Serialize the full connect lifecycle so concurrent browser requests
	// cannot start multiple Scrcpy servers for the same device.
	connectMu        sync.Mutex
	mu               sync.RWMutex
	devices          []adb.Device
	selected         string // actual ADB serial used by Scrcpy
	selectedDeviceID string // stable physical-device ID used by API permissions
	status           State
	lastError        string
	cancel           context.CancelFunc
	started          bool

	reconnectMu       sync.Mutex
	reconnectTargets  map[string]WirelessTarget
	reconnectAttempts map[string]time.Time
	activeQuality     string
}

func NewManager(client adb.Client, scrcpy Scrcpy, preferredSerial, mode string, interval time.Duration) *Manager {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	if mode == "" {
		mode = "auto"
	}
	return &Manager{
		adb: client, scrcpy: scrcpy, preferredSerial: preferredSerial,
		mode: mode, monitorInterval: interval, status: StateDisconnected,
		reconnectTargets:  make(map[string]WirelessTarget),
		reconnectAttempts: make(map[string]time.Time),
	}
}

// SetAutoUnlockProvider wires the trusted account store into device automation.
// PIN values remain backend-only and are never exposed through device APIs.
func (m *Manager) SetAutoUnlockProvider(provider deviceunlock.PINProvider) {
	if provider == nil {
		m.unlocker = nil
		return
	}
	m.unlocker = deviceunlock.New(m.adb, provider)
}

func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return nil
	}
	m.started = true
	monitorCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	m.mu.Unlock()

	log.Printf("[device] initializing ADB (path=%q, mode=%s, preferred_serial=%q)",
		m.adbPath(), m.mode, m.preferredSerial)

	// Start the daemon explicitly. This is important in containers, where the
	// host's ADB server and the container's ADB server are separate instances.
	startCtx, startCancel := context.WithTimeout(ctx, 10*time.Second)
	err := m.adb.StartServer(startCtx)
	startCancel()
	if err != nil {
		cancel()
		m.mu.Lock()
		m.started = false
		m.cancel = nil
		m.status = StateError
		m.lastError = err.Error()
		m.mu.Unlock()
		return fmt.Errorf("start ADB server: %w", err)
	}
	log.Printf("[device] ADB server is ready")

	// Take an initial snapshot before the HTTP server starts accepting requests.
	scanCtx, scanCancel := context.WithTimeout(ctx, 10*time.Second)
	list, err := m.adb.Devices(scanCtx)
	scanCancel()
	if err != nil {
		cancel()
		m.mu.Lock()
		m.started = false
		m.cancel = nil
		m.status = StateError
		m.lastError = err.Error()
		m.mu.Unlock()
		return fmt.Errorf("initial ADB device scan: %w", err)
	}
	m.updateDevices(monitorCtx, list)
	m.reconnectWirelessDevices(monitorCtx, list)
	m.reconcileSelectedConnection(monitorCtx)
	log.Printf("[device] initial ADB scan completed: %d device(s)", len(list))
	if len(list) == 0 {
		log.Printf("[device] no Android devices detected; waiting for devices")
	}

	go m.monitor(monitorCtx)
	if m.discovery.config != nil && m.mode != "usb" {
		go m.runDiscovery(monitorCtx)
	}
	return nil
}

// adbPath is intentionally kept behind a small helper so manager startup logs
// do not need to know the concrete ADB client implementation.
func (m *Manager) adbPath() string {
	if client, ok := m.adb.(interface{ ExecutablePath() string }); ok {
		return client.ExecutablePath()
	}
	return "configured"
}

func (m *Manager) monitor(ctx context.Context) {
	deviceTicker := time.NewTicker(m.monitorInterval)
	defer deviceTicker.Stop()
	displayTicker := time.NewTicker(displayCheckInterval)
	defer displayTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Printf("[device] ADB device monitor stopped")
			return
		case <-deviceTicker.C:
			scanCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			list, err := m.adb.Devices(scanCtx)
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					m.mu.Lock()
					m.lastError = err.Error()
					m.mu.Unlock()
					log.Printf("[device] ADB device scan failed: %v", err)
				}
				continue
			}
			m.updateDevices(ctx, list)
			m.reconnectWirelessDevices(ctx, list)
			m.reconcileSelectedConnection(ctx)
		case <-displayTicker.C:
			m.mu.RLock()
			serial := m.selected
			ready := m.status == StateReady
			m.mu.RUnlock()
			if serial != "" && ready && m.scrcpy != nil && m.scrcpy.Running() {
				m.connectMu.Lock()
				m.checkDisplayAndWake(ctx, serial)
				m.connectMu.Unlock()
			}
		}
	}
}

func (m *Manager) updateDevices(ctx context.Context, raw []adb.Device) {
	list := m.aggregateDevices(ctx, raw)
	m.mu.Lock()
	previous := make(map[string]string, len(m.devices))
	for _, d := range m.devices {
		previous[d.Serial] = d.State
	}
	m.devices = append([]adb.Device{}, list...)
	selected := m.selected

	var found *adb.Device
	for i := range m.devices {
		d := m.devices[i]
		if d.ActiveSerial == selected || d.Serial == selected || d.USBSerial == selected || d.TCPSerial == selected {
			found = &d
			break
		}
	}

	if selected != "" && (found == nil || found.State != "device") {
		m.status = StateDisconnected
		if found != nil && found.State == "unauthorized" {
			m.lastError = "ADB device is unauthorized"
		} else if found != nil && strings.HasPrefix(found.State, "identity_") {
			m.lastError = "ADB device identity verification failed"
		} else {
			m.lastError = "ADB device disconnected"
		}
	} else if selected == "" && m.status != StateError && m.status != StateConnecting {
		hasReady, hasUnauthorized := false, false
		for _, d := range list {
			if d.State == "device" && m.allowedType(d) {
				hasReady = true
			}
			if d.State == "unauthorized" && m.allowedType(d) {
				hasUnauthorized = true
			}
		}
		switch {
		case hasReady:
			m.status = StateDetected
			m.lastError = ""
		case hasUnauthorized:
			m.status = StateUnauthorized
			m.lastError = "authorize this computer on the Android device"
		case len(list) > 0:
			m.status = StateDetected
		default:
			m.status = StateDisconnected
		}
	}

	var added, changed, removed []string
	current := make(map[string]bool, len(list))
	for _, d := range list {
		current[d.Serial] = true
		oldState, existed := previous[d.Serial]
		if !existed {
			added = append(added, fmt.Sprintf("%s(state=%s, model=%s, connection=%s)", d.Serial, d.State, d.Model, d.ConnectionType))
		} else if oldState != d.State {
			changed = append(changed, fmt.Sprintf("%s: %s -> %s", d.Serial, oldState, d.State))
		}
	}
	for serial := range previous {
		if !current[serial] {
			removed = append(removed, serial)
		}
	}
	identityInvalid := found != nil && strings.HasPrefix(found.State, "identity_")
	shouldStopScrcpy := selected != "" && (found == nil || found.State != "device")
	m.mu.Unlock()

	for _, item := range added {
		log.Printf("[device] ADB device discovered: %s", item)
	}
	for _, item := range changed {
		log.Printf("[device] ADB device state changed: %s", item)
	}
	for _, serial := range removed {
		log.Printf("[device] ADB device disappeared: %s", serial)
	}

	if shouldStopScrcpy && m.scrcpy != nil {
		// Serialize device-loss cleanup with Connect/Disconnect. The monitor
		// may have observed a stale scan while a new connection is starting.
		m.connectMu.Lock()
		m.mu.RLock()
		stillSelected := m.selected == selected
		m.mu.RUnlock()
		if stillSelected {
			log.Printf("[device] selected device %s disconnected; stopping scrcpy", selected)
			_ = m.scrcpy.Stop()
			m.mu.Lock()
			if m.selected == selected {
				m.selected = ""
				m.activeQuality = ""
				if identityInvalid {
					m.selectedDeviceID = ""
				}
			}
			m.mu.Unlock()
			m.resetDisplayWakeState("")
		}
		m.connectMu.Unlock()
	}
}

func (m *Manager) Status() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.status == StateReady && m.scrcpy != nil && !m.scrcpy.Running() {
		m.status = StateError
		m.lastError = "scrcpy video/control stream stopped"
		if source, ok := m.scrcpy.(interface{ LastError() error }); ok {
			if err := source.LastError(); err != nil {
				m.lastError = err.Error()
			}
		}
	}
	result := Snapshot{
		Status:        m.status,
		Connected:     m.selected != "",
		Serial:        m.selected,
		DeviceID:      m.selectedDeviceID,
		ScrcpyRunning: m.scrcpy != nil && m.scrcpy.Running(),
		Error:         m.lastError,
		Devices:       append([]adb.Device{}, m.devices...),
	}
	if audio, ok := m.scrcpy.(interface{ AudioAvailable() bool }); ok {
		result.AudioAvailable = audio.AudioAvailable()
	}
	for _, d := range m.devices {
		if d.ActiveSerial == m.selected || d.Serial == m.selected || d.USBSerial == m.selected || d.TCPSerial == m.selected {
			switch m.selected {
			case d.USBSerial:
				result.ConnectionType = "usb"
			case d.TCPSerial:
				result.ConnectionType = "tcp"
			default:
				result.ConnectionType = d.ConnectionType
			}
			result.ADBState = d.State
			break
		}
	}
	return result
}

func (m *Manager) Connect(ctx context.Context, deviceID string) error {
	return m.ConnectWithQuality(ctx, deviceID, videoquality.Default().ID)
}

func (m *Manager) ActiveQuality() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.activeQuality
}

func (m *Manager) ConnectWithQuality(ctx context.Context, deviceID, qualityID string) error {
	return m.ConnectWithQualityMode(ctx, deviceID, qualityID, false)
}

func (m *Manager) ConnectWithQualityMode(ctx context.Context, deviceID, qualityID string, allowReconfigure bool) error {
	profile, err := videoquality.Normalize(qualityID)
	if err != nil {
		return err
	}
	m.connectMu.Lock()
	defer m.connectMu.Unlock()

	log.Printf("[device] connect requested (device_id=%q, mode=%s)", deviceID, m.mode)
	m.mu.Lock()
	if deviceID == "" && m.selectedDeviceID != "" {
		deviceID = m.selectedDeviceID
	}
	if m.selectedDeviceID != "" && deviceID != m.selectedDeviceID {
		m.mu.Unlock()
		return errors.New("another Android device is already connected")
	}
	if m.selectedDeviceID != "" && m.status == StateReady && m.scrcpy != nil && m.scrcpy.Running() {
		if m.activeQuality == profile.ID || !allowReconfigure {
			m.mu.Unlock()
			return nil
		}
		// Reconfiguration is allowed only when the API has established that
		// this browser is the sole viewer of the current transport session.
		m.mu.Unlock()
		if err := m.scrcpy.Stop(); err != nil {
			return fmt.Errorf("stop previous Scrcpy stream before quality change: %w", err)
		}
		m.mu.Lock()
		m.selected, m.selectedDeviceID, m.activeQuality = "", "", ""
		m.status, m.lastError = StateDetected, ""
		m.mu.Unlock()
		m.mu.Lock()
	}
	if deviceID == "" {
		deviceID = m.preferredSerial
	}
	devices := append([]adb.Device{}, m.devices...)
	m.mu.Unlock()

	if deviceID == "" {
		candidates := make([]adb.Device, 0, len(devices))
		for _, d := range devices {
			if d.State == "device" && m.allowedType(d) {
				candidates = append(candidates, d)
			}
		}
		if len(candidates) == 0 {
			return errors.New("no authorized Android device found")
		}
		if len(candidates) > 1 {
			return errors.New("multiple Android devices found; specify device id")
		}
		deviceID = candidates[0].Serial
	}
	var selected *adb.Device
	for i := range devices {
		d := devices[i]
		if d.Serial == deviceID || d.ActiveSerial == deviceID || d.USBSerial == deviceID || d.TCPSerial == deviceID {
			selected = &d
			deviceID = d.Serial
			break
		}
	}
	if selected == nil && strings.Contains(deviceID, ":") && (m.mode == "auto" || m.mode == "tcp") {
		if err := m.adb.Connect(ctx, deviceID); err != nil {
			return err
		}
		d, err := adb.WaitForDevice(ctx, m.adb, deviceID, 10*time.Second)
		if err != nil {
			return err
		}
		d.Serial, d.ActiveSerial = deviceID, deviceID
		selected = &d
	}
	if selected == nil {
		return fmt.Errorf("ADB device %q was not found", deviceID)
	}
	actualSerial := selected.ActiveSerial
	if actualSerial == "" {
		actualSerial = selected.Serial
	}
	if !m.allowedType(*selected) {
		return fmt.Errorf("device %q is not allowed by DEVICE_MODE=%s", deviceID, m.mode)
	}
	if selected.State == "unauthorized" {
		m.mu.Lock()
		m.status = StateUnauthorized
		m.lastError = "authorize this computer on the Android device"
		m.mu.Unlock()
		return errors.New("ADB device is unauthorized; unlock the phone and accept the USB debugging prompt")
	}
	if selected.State != "device" {
		return fmt.Errorf("ADB device %q is not ready (state=%s)", deviceID, selected.State)
	}
	m.mu.Lock()
	m.status, m.lastError = StateConnecting, ""
	m.mu.Unlock()
	if m.scrcpy == nil {
		m.mu.Lock()
		m.status, m.selected, m.selectedDeviceID, m.lastError = StateConnected, actualSerial, deviceID, ""
		m.mu.Unlock()
		return nil
	}
	m.prepareDisplay(ctx, actualSerial, deviceID)
	log.Printf("[device] starting scrcpy-server: device_id=%s adb_serial=%s", deviceID, actualSerial)
	err = m.startCapture(ctx, actualSerial, profile)
	if err != nil {
		m.mu.Lock()
		m.selected, m.selectedDeviceID, m.activeQuality = "", "", ""
		m.status, m.lastError = StateError, err.Error()
		m.mu.Unlock()
		log.Printf("[device] scrcpy startup failed: %v", err)
		// Capture never became ready; no viewer owns the awakened device.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), displayCheckTimeout)
		if sleepErr := m.sleepDisplay(cleanupCtx, actualSerial); sleepErr != nil {
			log.Printf("[device] failed startup display cleanup: %v", sleepErr)
		}
		cancel()
		return err
	}
	m.mu.Lock()
	m.selected, m.selectedDeviceID, m.status, m.lastError = actualSerial, deviceID, StateReady, ""
	m.activeQuality = profile.ID
	m.mu.Unlock()
	m.resetDisplayWakeState(actualSerial)

	log.Printf("[device] device is ready: device_id=%s serial=%s", deviceID, actualSerial)
	return nil
}

func (m *Manager) startCapture(ctx context.Context, serial string, profile videoquality.Profile) error {
	if starter, ok := m.scrcpy.(interface {
		StartWithQuality(context.Context, string, videoquality.Profile) error
	}); ok {
		return starter.StartWithQuality(ctx, serial, profile)
	}
	return m.scrcpy.Start(ctx, serial)
}

func (m *Manager) allowedType(d adb.Device) bool {
	switch m.mode {
	case "usb":
		return d.ConnectionType == "usb"
	case "tcp":
		return d.ConnectionType == "tcp"
	default:
		return true
	}
}

func (m *Manager) Disconnect(ctx context.Context) error {
	m.connectMu.Lock()
	defer m.connectMu.Unlock()

	log.Printf("[device] disconnect requested")
	m.mu.Lock()
	serial := m.selected
	m.mu.Unlock()
	var stopErr error
	if m.scrcpy != nil {
		stopErr = m.scrcpy.Stop()
	}
	sleepErr := m.sleepDisplay(ctx, serial)
	m.mu.Lock()
	m.selected = ""
	m.selectedDeviceID = ""
	m.activeQuality = ""
	m.lastError = ""
	m.status = StateDisconnected
	for _, d := range m.devices {
		if d.State == "device" {
			m.status = StateDetected
			break
		}
	}
	m.mu.Unlock()
	if serial != "" {
		log.Printf("[device] projection stopped: serial=%s", serial)
	}
	m.resetDisplayWakeState("")
	return errors.Join(stopErr, sleepErr)
}

func (m *Manager) Close() error {
	m.mu.Lock()
	cancel := m.cancel
	m.cancel = nil
	m.started = false
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	ctx, done := context.WithTimeout(context.Background(), 10*time.Second)
	defer done()
	return m.Disconnect(ctx)
}

// Scan refreshes the in-memory ADB device snapshot immediately.
func (m *Manager) Scan(ctx context.Context) error {
	list, err := m.adb.Devices(ctx)
	if err != nil {
		return err
	}
	m.updateDevices(ctx, list)
	m.reconcileSelectedConnection(ctx)
	return nil
}

// EnableTCP enables TCP ADB for a currently authorized USB device, discovers
// its active Wi-Fi IPv4 address, and connects the resulting TCP endpoint.
func (m *Manager) EnableTCP(ctx context.Context, usbSerial string, port int) (WirelessConnection, error) {
	m.connectMu.Lock()
	result, err := m.enableTCP(ctx, usbSerial, port)
	m.connectMu.Unlock()
	if err != nil {
		return WirelessConnection{}, err
	}
	if err := m.Scan(ctx); err != nil {
		return WirelessConnection{}, fmt.Errorf("TCP ADB 已启用，但刷新设备列表失败: %w", err)
	}
	return result, nil
}

func (m *Manager) enableTCP(ctx context.Context, usbSerial string, port int) (WirelessConnection, error) {
	usbSerial = strings.TrimSpace(usbSerial)
	if usbSerial == "" {
		return WirelessConnection{}, errors.New("USB serial is required")
	}
	if port == 0 {
		port = 5555
	}
	if port < 1 || port > 65535 {
		return WirelessConnection{}, errors.New("TCP ADB port must be between 1 and 65535")
	}

	list, err := m.adb.Devices(ctx)
	if err != nil {
		return WirelessConnection{}, fmt.Errorf("scan ADB devices: %w", err)
	}
	var usb *adb.Device
	for i := range list {
		if list[i].Serial == usbSerial {
			d := list[i]
			usb = &d
			break
		}
	}
	if usb == nil || usb.ConnectionType != "usb" {
		return WirelessConnection{}, errors.New("请先通过 USB 连接手机")
	}
	if usb.State != "device" {
		if usb.State == "unauthorized" {
			return WirelessConnection{}, errors.New("手机尚未授权，请解锁手机并允许 USB 调试")
		}
		return WirelessConnection{}, fmt.Errorf("USB ADB is not ready (state=%s)", usb.State)
	}

	ip, err := m.wifiIPv4(ctx, usbSerial)
	if err != nil {
		return WirelessConnection{}, err
	}
	tcpip, ok := m.adb.(interface {
		TCPIP(context.Context, string, int) error
	})
	if !ok {
		return WirelessConnection{}, errors.New("当前 ADB 客户端不支持 tcpip 模式")
	}
	if err := tcpip.TCPIP(ctx, usbSerial, port); err != nil {
		return WirelessConnection{}, fmt.Errorf("enable TCP ADB: %w", err)
	}

	tcpSerial := net.JoinHostPort(ip, strconv.Itoa(port))
	if err := m.adb.Connect(ctx, tcpSerial); err != nil {
		return WirelessConnection{}, fmt.Errorf("connect TCP ADB %s: %w", tcpSerial, err)
	}
	tcpDevice, err := adb.WaitForDevice(ctx, m.adb, tcpSerial, 12*time.Second)
	if err != nil {
		return WirelessConnection{}, fmt.Errorf("wait for TCP ADB device: %w", err)
	}
	androidSerial, err := m.verifySamePhysicalDevice(ctx, *usb, tcpDevice)
	if err != nil {
		_ = m.adb.Disconnect(context.Background(), tcpSerial)
		return WirelessConnection{}, fmt.Errorf("USB/TCP 设备身份验证失败，未建立映射：%w", err)
	}
	log.Printf("[device] TCP ADB enabled from USB %s: %s (android_serial=%s)", usbSerial, tcpSerial, androidSerial)
	return WirelessConnection{AndroidSerial: androidSerial, USBSerial: usbSerial, IPAddress: ip, Port: port, TCPSerial: tcpSerial}, nil
}

func (m *Manager) wifiIPv4(ctx context.Context, serial string) (string, error) {
	out, err := m.adb.Shell(ctx, serial, "ip", "route", "get", "1.1.1.1")
	if err == nil {
		fields := strings.Fields(string(out))
		wifiRoute := false
		sourceIP := ""
		for i := 0; i < len(fields)-1; i++ {
			switch fields[i] {
			case "dev":
				wifiRoute = strings.HasPrefix(fields[i+1], "wlan")
			case "src":
				sourceIP = fields[i+1]
			}
		}
		if wifiRoute {
			if ip := net.ParseIP(sourceIP); ip != nil && ip.To4() != nil {
				return ip.String(), nil
			}
		}
	}

	// Some Android builds do not expose the route query consistently. Fall
	// back to the conventional Wi-Fi interface address.
	out, err = m.adb.Shell(ctx, serial, "ip", "-o", "-4", "addr", "show", "wlan0")
	if err == nil {
		fields := strings.Fields(string(out))
		for i := 0; i < len(fields)-1; i++ {
			if fields[i] == "inet" {
				address := strings.SplitN(fields[i+1], "/", 2)[0]
				if ip := net.ParseIP(address); ip != nil && ip.To4() != nil {
					return ip.String(), nil
				}
			}
		}
	}
	return "", errors.New("未能获取手机 Wi-Fi IPv4 地址，请确认手机已连接 Wi-Fi")
}

// aggregateDevices merges only explicitly persisted USB/TCP pairs.
func (m *Manager) aggregateDevices(ctx context.Context, raw []adb.Device) []adb.Device {
	bySerial := make(map[string]adb.Device, len(raw))
	for _, d := range raw {
		bySerial[d.Serial] = d
	}
	m.reconnectMu.Lock()
	targets := make([]WirelessTarget, 0, len(m.reconnectTargets))
	for _, target := range m.reconnectTargets {
		targets = append(targets, target)
	}
	m.reconnectMu.Unlock()

	consumed := make(map[string]bool)
	result := make([]adb.Device, 0, len(raw))
	for _, target := range targets {
		usb, hasUSB := bySerial[target.USBSerial]
		tcp, hasTCP := bySerial[target.TCPSerial]
		if !hasUSB && !hasTCP {
			continue
		}

		usbValid, tcpValid := false, false
		if hasUSB {
			state, valid := m.checkAndroidSerial(ctx, usb, target.AndroidSerial)
			usbValid = valid
			if !valid && usb.State == "device" {
				usb.State = state
				bySerial[target.USBSerial] = usb
			}
		}
		if hasTCP {
			state, valid := m.checkAndroidSerial(ctx, tcp, target.AndroidSerial)
			tcpValid = valid
			if !valid && tcp.State == "device" {
				tcp.State = state
				bySerial[target.TCPSerial] = tcp
			}
		}

		// Even if both endpoints report the saved Android serial, conflicting
		// product identity means they must remain separate.
		if usbValid && tcpValid && !sameADBProperties(usb, tcp) {
			tcpValid = false
			tcp.State = "identity_mismatch"
			bySerial[target.TCPSerial] = tcp
		}

		if !usbValid && !tcpValid {
			log.Printf("[device] saved USB/TCP mapping could not be verified: usb=%s tcp=%s", target.USBSerial, target.TCPSerial)
			continue
		}

		active := adb.Device{}
		activeSerial := ""
		switch {
		case usbValid && usb.State == "device":
			active, activeSerial = usb, usb.Serial
		case tcpValid && tcp.State == "device":
			active, activeSerial = tcp, tcp.Serial
		case usbValid:
			active, activeSerial = usb, usb.Serial
		default:
			active, activeSerial = tcp, tcp.Serial
		}

		active.Serial = target.AndroidSerial
		active.IdentityVerified = true
		active.ActiveSerial = activeSerial
		active.USBSerial, active.TCPSerial = target.USBSerial, target.TCPSerial
		if hasUSB {
			active.USBState = usb.State
		}
		if hasTCP {
			active.TCPState = tcp.State
		}
		if activeSerial == target.USBSerial {
			active.ConnectionType = "usb"
		} else {
			active.ConnectionType = "tcp"
		}
		if active.Model == "" {
			active.Model = otherModel(usb, usbValid, tcp, tcpValid)
		}
		if active.Product == "" {
			active.Product = otherProduct(usb, usbValid, tcp, tcpValid)
		}
		if active.Device == "" {
			active.Device = otherDevice(usb, usbValid, tcp, tcpValid)
		}
		result = append(result, active)

		// Consume only endpoints whose identity was verified. Any unverified
		// endpoint remains visible as a separate device and is never merged.
		if usbValid {
			consumed[target.USBSerial] = true
		}
		if tcpValid {
			consumed[target.TCPSerial] = true
		}
	}

	// Discover physical serials for unpaired endpoints without merging them.
	// If two unpaired transports report the same Android serial, keep them as
	// separate entries until an administrator explicitly creates a mapping.
	androidSerialByADB := make(map[string]string, len(raw))
	androidSerialCount := make(map[string]int, len(raw))
	for _, original := range raw {
		if consumed[original.Serial] || original.State != "device" {
			continue
		}
		if androidSerial, err := m.readAndroidSerial(ctx, original.Serial); err == nil {
			androidSerialByADB[original.Serial] = androidSerial
			androidSerialCount[androidSerial]++
		}
	}

	for _, original := range raw {
		d := bySerial[original.Serial]
		if consumed[original.Serial] {
			continue
		}

		// Keep the transport-specific ADB serial separate from the physical
		// device identity. An unpaired TCP endpoint is still a single device,
		// but its IP:port must never be presented as its physical device ID.
		transportSerial := original.Serial
		d.ActiveSerial = transportSerial
		if d.ConnectionType == "usb" {
			d.USBSerial, d.USBState = transportSerial, d.State
		} else if d.ConnectionType == "tcp" {
			d.TCPSerial, d.TCPState = transportSerial, d.State
		}

		if androidSerial := androidSerialByADB[transportSerial]; androidSerial != "" && androidSerialCount[androidSerial] == 1 {
			d.Serial = androidSerial
			d.IdentityVerified = true
		}
		result = append(result, d)
	}
	return result
}

func (m *Manager) readAndroidSerial(ctx context.Context, adbSerial string) (string, error) {
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := m.adb.Shell(checkCtx, adbSerial, "getprop", "ro.serialno")
	if err != nil {
		return "", err
	}
	serial := strings.TrimSpace(string(out))
	if serial == "" || strings.EqualFold(serial, "unknown") {
		return "", errors.New("Android serial is unavailable")
	}
	return serial, nil
}

func (m *Manager) checkAndroidSerial(ctx context.Context, device adb.Device, expected string) (string, bool) {
	if strings.TrimSpace(expected) == "" {
		return "identity_unverified", false
	}
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	serial, err := m.adb.Shell(checkCtx, device.Serial, "getprop", "ro.serialno")
	if err != nil || strings.TrimSpace(string(serial)) == "" {
		return "identity_unverified", false
	}
	if !strings.EqualFold(strings.TrimSpace(string(serial)), expected) {
		return "identity_mismatch", false
	}
	return "", true
}

func sameADBProperties(a, b adb.Device) bool {
	compared := 0
	for _, pair := range [][2]string{{a.Model, b.Model}, {a.Product, b.Product}, {a.Device, b.Device}} {
		x, y := strings.TrimSpace(pair[0]), strings.TrimSpace(pair[1])
		if x != "" && y != "" {
			compared++
			if !strings.EqualFold(x, y) {
				return false
			}
		}
	}
	return compared > 0
}

func otherModel(a adb.Device, hasA bool, b adb.Device, hasB bool) string {
	if hasA && a.Model != "" {
		return a.Model
	}
	if hasB {
		return b.Model
	}
	return ""
}
func otherProduct(a adb.Device, hasA bool, b adb.Device, hasB bool) string {
	if hasA && a.Product != "" {
		return a.Product
	}
	if hasB {
		return b.Product
	}
	return ""
}
func otherDevice(a adb.Device, hasA bool, b adb.Device, hasB bool) string {
	if hasA && a.Device != "" {
		return a.Device
	}
	if hasB {
		return b.Device
	}
	return ""
}

func (m *Manager) verifySamePhysicalDevice(ctx context.Context, usb, tcp adb.Device) (string, error) {
	usbID, usbErr := m.adb.Shell(ctx, usb.Serial, "getprop", "ro.serialno")
	tcpID, tcpErr := m.adb.Shell(ctx, tcp.Serial, "getprop", "ro.serialno")
	if usbErr != nil || tcpErr != nil {
		return "", errors.New("无法读取 USB/TCP 设备序列号")
	}
	u, t := strings.TrimSpace(string(usbID)), strings.TrimSpace(string(tcpID))
	if u == "" || t == "" || !strings.EqualFold(u, t) {
		return "", errors.New("USB 与 TCP 返回的 Android 序列号不一致或为空")
	}
	if !sameADBProperties(usb, tcp) {
		return "", errors.New("USB 与 TCP 的设备型号或产品信息不一致")
	}
	return u, nil
}

func (m *Manager) reconcileSelectedConnection(ctx context.Context) {
	m.mu.RLock()
	deviceID, current := m.selectedDeviceID, m.selected
	quality := m.activeQuality
	devices := append([]adb.Device(nil), m.devices...)
	m.mu.RUnlock()
	if deviceID == "" {
		return
	}
	var target *adb.Device
	for i := range devices {
		if devices[i].Serial == deviceID {
			d := devices[i]
			target = &d
			break
		}
	}
	if target == nil || target.USBSerial == "" || target.TCPSerial == "" {
		return
	}
	next := target.ActiveSerial
	if next == "" || next == current || target.State != "device" {
		return
	}
	m.connectMu.Lock()
	defer m.connectMu.Unlock()
	m.mu.RLock()
	stillCurrent := m.selectedDeviceID == deviceID && m.selected == current
	m.mu.RUnlock()
	if !stillCurrent {
		return
	}
	log.Printf("[device] switching ADB transport for %s: %s -> %s", deviceID, current, next)
	profile, err := videoquality.Normalize(quality)
	if err != nil {
		profile = videoquality.Default()
	}
	if m.scrcpy != nil {
		m.mu.Lock()
		m.status = StateConnecting
		m.mu.Unlock()
		if err := m.scrcpy.Stop(); err != nil {
			log.Printf("[device] stop scrcpy before transport switch: %v", err)
		}
		m.prepareDisplay(ctx, next, deviceID)
		if err := m.startCapture(ctx, next, profile); err != nil {
			m.mu.Lock()
			m.status, m.lastError = StateError, err.Error()
			m.mu.Unlock()
			return
		}
	}
	m.mu.Lock()
	m.selected, m.status, m.lastError = next, StateReady, ""
	m.activeQuality = profile.ID
	m.mu.Unlock()
	m.resetDisplayWakeState(next)
	m.checkDisplayAndWake(ctx, next)
}

// SetReconnectTargets installs persisted TCP ADB endpoints loaded at startup.
func (m *Manager) SetReconnectTargets(targets []WirelessTarget) {
	m.reconnectMu.Lock()
	defer m.reconnectMu.Unlock()
	for _, target := range targets {
		target.AndroidSerial = strings.TrimSpace(target.AndroidSerial)
		target.USBSerial = strings.TrimSpace(target.USBSerial)
		target.TCPSerial = strings.TrimSpace(target.TCPSerial)
		if target.TCPSerial != "" {
			if target.Port == 0 {
				target.Port = 5555
			}
			m.reconnectTargets[target.TCPSerial] = target
		}
	}
}

// AddReconnectTarget adds a newly configured TCP endpoint to background recovery.
func (m *Manager) AddReconnectTarget(connection WirelessConnection) {
	target := WirelessTarget{
		AndroidSerial: strings.TrimSpace(connection.AndroidSerial),
		USBSerial:     strings.TrimSpace(connection.USBSerial),
		TCPSerial:     strings.TrimSpace(connection.TCPSerial),
		Port:          connection.Port,
	}
	if target.TCPSerial == "" {
		return
	}
	if target.Port == 0 {
		target.Port = 5555
	}
	m.reconnectMu.Lock()
	m.reconnectTargets[target.TCPSerial] = target
	m.reconnectMu.Unlock()

	// The canonical ID changes from the original USB serial to the persisted
	// TCP serial when the explicit pair is registered. Keep an active session
	// attached to the same physical phone and permission identity.
	m.mu.Lock()
	if m.selectedDeviceID == target.USBSerial {
		m.selectedDeviceID = target.AndroidSerial
	}
	m.mu.Unlock()
}

func (m *Manager) reconnectWirelessDevices(ctx context.Context, current []adb.Device) {
	present := make(map[string]adb.Device, len(current))
	for _, d := range current {
		present[d.Serial] = d
	}

	now := time.Now()
	var targets []WirelessTarget
	m.reconnectMu.Lock()
	for serial, lastAttempt := range m.reconnectAttempts {
		if now.Sub(lastAttempt) > time.Minute {
			delete(m.reconnectAttempts, serial)
		}
	}
	for serial, target := range m.reconnectTargets {
		if d, ok := present[serial]; ok && d.State == "device" {
			continue
		}
		if last, ok := m.reconnectAttempts[serial]; ok && now.Sub(last) < 10*time.Second {
			continue
		}
		m.reconnectAttempts[serial] = now
		targets = append(targets, target)
	}
	m.reconnectMu.Unlock()

	for _, target := range targets {
		connectCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		if usb, ok := present[target.USBSerial]; ok && usb.State == "device" {
			if tcpip, supported := m.adb.(interface {
				TCPIP(context.Context, string, int) error
			}); supported {
				if err := tcpip.TCPIP(connectCtx, target.USBSerial, target.Port); err != nil {
					log.Printf("[device] restore TCP ADB mode failed (USB=%s): %v", target.USBSerial, err)
					cancel()
					continue
				}
			}
		}
		err := m.adb.Connect(connectCtx, target.TCPSerial)
		cancel()
		if err != nil {
			log.Printf("[device] TCP ADB reconnect failed (%s): %v", target.TCPSerial, err)
			continue
		}
		log.Printf("[device] TCP ADB reconnect requested: %s", target.TCPSerial)
	}
}

// RestartADB refuses to interrupt a selected Scrcpy session and restores TCP endpoints.
var ErrADBInUse = errors.New("设备正在使用，不能重启 ADB")

func (m *Manager) RestartADB(ctx context.Context) error {
	m.connectMu.Lock()
	defer m.connectMu.Unlock()
	m.mu.RLock()
	busy := m.selectedDeviceID != ""
	m.mu.RUnlock()
	if busy || (m.scrcpy != nil && m.scrcpy.Running()) {
		return ErrADBInUse
	}
	client, ok := m.adb.(interface{ RestartServer(context.Context) error })
	if !ok {
		return errors.New("ADB restart unavailable")
	}
	list, err := m.adb.Devices(ctx)
	if err != nil {
		return err
	}
	if err = client.RestartServer(ctx); err != nil {
		return err
	}
	for _, d := range list {
		if d.ConnectionType == "tcp" {
			if e := m.adb.Connect(ctx, d.Serial); e != nil {
				log.Printf("[device] reconnect after ADB restart failed: %v", e)
			}
		}
	}
	current, err := m.adb.Devices(ctx)
	if err != nil {
		return err
	}
	m.updateDevices(ctx, current)
	m.RequestNetworkDiscovery()
	return nil
}
