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
	selected         string // pinned ADB transport selector used by Scrcpy
	selectedSerial   string // public ADB endpoint
	identity         identityResolver
	selectedDeviceID string // stable physical-device ID used by API permissions
	status           State
	lastError        string
	cancel           context.CancelFunc
	started          bool

	reconnectMu       sync.Mutex
	reconnectTargets  map[string]WirelessTarget
	reconnectAttempts map[string]time.Time
	activeQuality     string
	captureGeneration uint64
}

func NewManager(client adb.Client, scrcpy Scrcpy, preferredSerial, mode string, interval time.Duration) *Manager {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	if mode == "" {
		mode = "auto"
	}
	m := &Manager{
		adb: client, scrcpy: scrcpy, preferredSerial: preferredSerial,
		mode: mode, monitorInterval: interval, status: StateDisconnected,
		reconnectTargets:  make(map[string]WirelessTarget),
		reconnectAttempts: make(map[string]time.Time),
	}
	m.identity.client = client
	m.identity.reset()
	return m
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

	// Initial scan is shared with periodic and requested scans.
	if err := m.refresh(monitorCtx, true, true); err != nil {
		cancel()
		m.mu.Lock()
		m.started = false
		m.cancel = nil
		m.status = StateError
		m.lastError = err.Error()
		m.mu.Unlock()
		return fmt.Errorf("initial ADB device scan: %w", err)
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
			if err := m.refresh(ctx, false, true); err != nil && ctx.Err() == nil {
				log.Printf("[device] ADB device scan failed: %v", err)
			}
		case <-displayTicker.C:
			m.mu.RLock()
			serial := m.selected
			ready := m.status == StateReady
			m.mu.RUnlock()
			if serial != "" && ready && m.scrcpy != nil && m.scrcpy.Running() {
				m.connectMu.Lock()
				m.mu.RLock()
				id, stillSelected := m.selectedDeviceID, m.selected == serial
				m.mu.RUnlock()
				if !stillSelected {
					m.connectMu.Unlock()
					continue
				}
				if m.verifySelector(ctx, serial, id) {
					m.checkDisplayAndWake(ctx, serial)
				} else {
					m.clearCapture(StateDisconnected, "ADB device identity verification failed")
				}
				m.connectMu.Unlock()
			}
		}
	}
}

// refresh serializes discovery, snapshot publication and capture reconciliation.
func (m *Manager) refresh(ctx context.Context, fresh, reconnect bool) error {
	m.connectMu.Lock()
	defer m.connectMu.Unlock()
	return m.refreshLocked(ctx, fresh, reconnect)
}

func (m *Manager) refreshLocked(ctx context.Context, fresh, reconnect bool) error {
	scanCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	raw, err := m.adb.Devices(scanCtx)
	cancel()
	if err != nil {
		return err
	}
	m.updateDevices(ctx, raw, fresh)
	if reconnect {
		m.reconnectWirelessDevices(ctx, raw)
	}
	return nil
}

// updateDevices must hold connectMu. Select by verified physical ID, never
// by an endpoint that may have been reassigned to another device.
func (m *Manager) updateDevices(ctx context.Context, raw []adb.Device, fresh bool) {
	list := m.aggregate(ctx, raw, fresh)
	m.mu.Lock()
	previous := make(map[string]string, len(m.devices))
	for _, d := range m.devices {
		previous[d.Serial] = d.State
	}
	m.devices = list
	if m.selectedDeviceID == "" {
		m.status = StateDisconnected
		m.lastError = ""
		for _, d := range list {
			if d.IdentityVerified && d.State == "device" {
				m.status = StateDetected
				m.lastError = ""
				break
			}
			if d.State == "unauthorized" {
				m.status = StateUnauthorized
				m.lastError = "authorize this computer on the Android device"
			}
		}
	} else {
		target := findVerifiedDevice(list, m.selectedDeviceID)
		if target == nil || target.State != "device" || target.Selector() != m.selected {
			m.status = StateConnecting
		}
	}
	m.mu.Unlock()
	for _, d := range list {
		old, ok := previous[d.Serial]
		if !ok || old != d.State {
			log.Printf("[device] device %s state=%s connection=%s", d.Serial, d.State, d.ConnectionType)
		}
		delete(previous, d.Serial)
	}
	for id := range previous {
		log.Printf("[device] device disappeared: %s", id)
	}
	m.reconcileSelectedConnection(ctx)
}

func findVerifiedDevice(devices []adb.Device, id string) *adb.Device {
	for i := range devices {
		if devices[i].Serial == id && devices[i].IdentityVerified {
			d := devices[i]
			return &d
		}
	}
	return nil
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
		CaptureGeneration: m.captureGeneration,
		Status:            m.status,
		Connected:         m.selected != "",
		Serial:            m.selectedSerial,
		DeviceID:          m.selectedDeviceID,
		ScrcpyRunning:     m.scrcpy != nil && m.scrcpy.Running(),
		Error:             m.lastError,
		Devices:           append([]adb.Device{}, m.devices...),
	}
	if audio, ok := m.scrcpy.(interface{ AudioAvailable() bool }); ok {
		result.AudioAvailable = audio.AudioAvailable()
	}
	if d := findVerifiedDevice(m.devices, m.selectedDeviceID); d != nil && d.Selector() == m.selected {
		result.ConnectionType = d.ConnectionType
		result.ADBState = d.State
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

	if err := m.refreshLocked(ctx, true, false); err != nil {
		return err
	}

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
		m.selected, m.selectedSerial, m.selectedDeviceID, m.activeQuality = "", "", "", ""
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
			if d.IdentityVerified && d.State == "device" && m.allowedType(d) {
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
	selected := findVerifiedDevice(devices, deviceID)
	if selected == nil {
		return fmt.Errorf("verified Android device %q was not found", deviceID)
	}
	actualSerial := selected.Selector()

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
	if !m.verifySelector(ctx, actualSerial, deviceID) {
		return errors.New("ADB device identity verification failed")
	}
	m.mu.Lock()
	m.status, m.lastError = StateConnecting, ""
	m.mu.Unlock()
	if m.scrcpy == nil {
		m.mu.Lock()
		m.status, m.selected, m.selectedSerial, m.selectedDeviceID, m.lastError = StateConnected, actualSerial, selected.ActiveSerial, deviceID, ""
		m.mu.Unlock()
		return nil
	}
	m.prepareDisplay(ctx, actualSerial, deviceID)
	log.Printf("[device] starting scrcpy-server: device_id=%s adb_serial=%s", deviceID, actualSerial)
	err = m.startCapture(ctx, actualSerial, profile)
	if err != nil {
		m.mu.Lock()
		m.selected, m.selectedSerial, m.selectedDeviceID, m.activeQuality = "", "", "", ""
		m.status, m.lastError = StateError, err.Error()
		m.mu.Unlock()
		log.Printf("[device] scrcpy startup failed: %v", err)
		// Capture never became ready; no viewer owns the awakened device.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), displayCheckTimeout)
		if m.verifySelector(cleanupCtx, actualSerial, deviceID) {
			if sleepErr := m.sleepDisplay(cleanupCtx, actualSerial); sleepErr != nil {
				log.Printf("[device] failed startup display cleanup: %v", sleepErr)
			}
		}
		cancel()
		return err
	}
	m.mu.Lock()
	m.selected, m.selectedSerial, m.selectedDeviceID, m.status, m.lastError = actualSerial, selected.ActiveSerial, deviceID, StateReady, ""
	m.activeQuality = profile.ID
	m.captureGeneration++
	m.mu.Unlock()
	m.resetDisplayWakeState(actualSerial)

	log.Printf("[device] device is ready: device_id=%s serial=%s", deviceID, actualSerial)
	return nil
}

func (m *Manager) verifySelector(ctx context.Context, selector, deviceID string) bool {
	if !strings.HasPrefix(selector, "transport:") || deviceID == "" {
		return false
	}
	info, err := m.identity.read(ctx, adb.Device{State: "device", ActiveSerial: selector}, true)
	return err == nil && info.serial == deviceID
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
	serial, deviceID := m.selected, m.selectedDeviceID
	m.mu.Unlock()
	var stopErr error
	if m.scrcpy != nil {
		stopErr = m.scrcpy.Stop()
	}
	var sleepErr error
	if m.verifySelector(ctx, serial, deviceID) {
		sleepErr = m.sleepDisplay(ctx, serial)
	}
	m.mu.Lock()
	m.selected = ""
	m.selectedSerial = ""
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
func (m *Manager) Scan(ctx context.Context) error { return m.refresh(ctx, true, false) }

// EnableTCP enables TCP ADB for a currently authorized USB device, discovers
// its active Wi-Fi IPv4 address, and connects the resulting TCP endpoint.
func (m *Manager) EnableTCP(ctx context.Context, usbSerial string, port int) (WirelessConnection, error) {
	m.connectMu.Lock()
	defer m.connectMu.Unlock()
	result, err := m.enableTCP(ctx, usbSerial, port)
	if err != nil {
		return WirelessConnection{}, err
	}
	if err := m.refreshLocked(ctx, true, false); err != nil {
		return WirelessConnection{}, fmt.Errorf("TCP ADB 已启用，但刷新设备列表失败: %w", err)
	}
	return result, nil
}

func (m *Manager) enableTCP(ctx context.Context, usbSerial string, port int) (WirelessConnection, error) {
	if m.mode == "usb" {
		return WirelessConnection{}, errors.New("TCP ADB is disabled by DEVICE_MODE")
	}
	m.mu.RLock()
	busy := m.selectedDeviceID != ""
	m.mu.RUnlock()
	if busy {
		return WirelessConnection{}, ErrADBInUse
	}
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

	if usb.TransportID == "" {
		return WirelessConnection{}, errors.New("ADB transport ID is unavailable")
	}
	usbIdentity, err := m.identity.read(ctx, *usb, true)
	if err != nil {
		return WirelessConnection{}, fmt.Errorf("USB identity: %w", err)
	}
	ip, err := m.wifiIPv4(ctx, usb.Selector())
	if err != nil {
		return WirelessConnection{}, err
	}
	tcpip, ok := m.adb.(interface {
		TCPIP(context.Context, string, int) error
	})
	if !ok {
		return WirelessConnection{}, errors.New("当前 ADB 客户端不支持 tcpip 模式")
	}
	if err := tcpip.TCPIP(ctx, usb.Selector(), port); err != nil {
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
	// tcpip can restart adbd; resolve the USB transport again instead of
	// using its old transport ID.
	usbNow, err := adb.WaitForDevice(ctx, m.adb, usbSerial, 12*time.Second)
	if err != nil {
		return WirelessConnection{}, fmt.Errorf("refresh USB transport: %w", err)
	}
	u, err := m.identity.read(ctx, usbNow, true)
	if err != nil || usbNow.TransportID == "" || u.serial != usbIdentity.serial {
		return WirelessConnection{}, errors.New("USB identity changed")
	}
	t, err := m.identity.read(ctx, tcpDevice, true)
	if err != nil || tcpDevice.TransportID == "" || !m.identity.same(ctx, identifiedTransport{usbNow, u}, identifiedTransport{tcpDevice, t}, true) {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = m.adb.Disconnect(cleanup, tcpSerial)
		return WirelessConnection{}, errors.New("USB/TCP 设备身份验证失败，未建立映射")
	}
	androidSerial := u.serial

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

// reconcileSelectedConnection runs under connectMu after publishing a scan.
// Preserve quality and the physical ID during a transport switch. A losing
// endpoint is never targeted again (including display sleep/PIN operations).
func (m *Manager) reconcileSelectedConnection(ctx context.Context) {
	m.mu.RLock()
	id, current, quality := m.selectedDeviceID, m.selected, m.activeQuality
	target := findVerifiedDevice(m.devices, id)
	m.mu.RUnlock()
	if id == "" {
		return
	}
	if target != nil && target.State == "device" && target.Selector() == current {
		return
	}
	if target == nil || target.State != "device" {
		m.clearCapture(StateDisconnected, "ADB device disconnected or identity unavailable")
		return
	}
	// Freshly read the candidate before handing it to the capture/unlock layer.
	if !m.verifySelector(ctx, target.Selector(), id) {
		m.clearCapture(StateDisconnected, "ADB device identity verification failed")
		return
	}

	profile, err := videoquality.Normalize(quality)
	if err != nil {
		profile = videoquality.Default()
	}
	next := target.Selector()
	log.Printf("[device] switching ADB transport for %s: %s -> %s", id, current, next)
	m.mu.Lock()
	m.status = StateConnecting
	m.mu.Unlock()
	if m.scrcpy != nil {
		if err := m.scrcpy.Stop(); err != nil {
			log.Printf("[device] stop capture: %v", err)
		}
		m.prepareDisplay(ctx, next, id)
		if err := m.startCapture(ctx, next, profile); err != nil {
			m.clearCapture(StateError, err.Error())
			return
		}
	}
	m.mu.Lock()
	m.selected, m.selectedSerial, m.status, m.lastError = next, target.ActiveSerial, StateReady, ""
	if m.scrcpy == nil {
		m.status = StateConnected
	}
	m.activeQuality = profile.ID
	m.captureGeneration++
	m.mu.Unlock()
	m.resetDisplayWakeState(next)
}

func (m *Manager) clearCapture(state State, message string) {
	if m.scrcpy != nil {
		_ = m.scrcpy.Stop()
	}
	m.mu.Lock()
	m.selected, m.selectedSerial, m.selectedDeviceID, m.activeQuality = "", "", "", ""
	m.status, m.lastError = state, message
	m.mu.Unlock()
	m.resetDisplayWakeState("")
}

// SetReconnectTargets installs persisted TCP ADB endpoints loaded at startup.
func (m *Manager) SetReconnectTargets(targets []WirelessTarget) {
	m.reconnectMu.Lock()
	defer m.reconnectMu.Unlock()
	m.reconnectTargets = make(map[string]WirelessTarget)
	m.reconnectAttempts = make(map[string]time.Time)
	for _, target := range targets {
		m.setReconnectTargetLocked(target)
	}
}

func (m *Manager) setReconnectTargetLocked(target WirelessTarget) {
	target.AndroidSerial = strings.TrimSpace(target.AndroidSerial)
	target.USBSerial = strings.TrimSpace(target.USBSerial)
	target.TCPSerial = strings.TrimSpace(target.TCPSerial)
	if !validAndroidSerial(target.AndroidSerial) || target.TCPSerial == "" || target.USBSerial == "" {
		return
	}
	if target.Port == 0 {
		target.Port = 5555
	}
	if target.Port < 1 || target.Port > 65535 {
		return
	}
	for endpoint, existing := range m.reconnectTargets {
		if existing.AndroidSerial == target.AndroidSerial || endpoint == target.TCPSerial {
			delete(m.reconnectTargets, endpoint)
			delete(m.reconnectAttempts, endpoint)
		}
	}
	m.reconnectTargets[target.TCPSerial] = target
}

// AddReconnectTarget affects recovery only, never a device ID or permission.
func (m *Manager) AddReconnectTarget(connection WirelessConnection) {
	m.reconnectMu.Lock()
	defer m.reconnectMu.Unlock()
	m.setReconnectTargetLocked(WirelessTarget{AndroidSerial: connection.AndroidSerial, USBSerial: connection.USBSerial, TCPSerial: connection.TCPSerial, Port: connection.Port})
}

func (m *Manager) reconnectWirelessDevices(ctx context.Context, current []adb.Device) {
	if m.mode == "usb" {
		return
	}
	m.mu.RLock()
	busy := m.selectedDeviceID != ""
	m.mu.RUnlock()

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
		m.mu.RLock()
		d := findVerifiedDevice(m.devices, target.AndroidSerial)
		m.mu.RUnlock()
		if d != nil && d.TCPState == "device" {
			continue
		}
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
		if usb, ok := present[target.USBSerial]; !busy && ok && usb.State == "device" && usb.TransportID != "" {
			info, e := m.identity.read(connectCtx, usb, true)
			if e != nil || info.serial != target.AndroidSerial {
				cancel()
				continue
			}

			if ip, e := m.wifiIPv4(connectCtx, usb.Selector()); e == nil {
				target.TCPSerial = net.JoinHostPort(ip, strconv.Itoa(target.Port))
			}
			portOut, _ := m.adb.Shell(connectCtx, usb.Selector(), "getprop", "service.adb.tcp.port")
			if tcpip, supported := m.adb.(interface {
				TCPIP(context.Context, string, int) error
			}); supported && strings.TrimSpace(string(portOut)) != strconv.Itoa(target.Port) {
				if err := tcpip.TCPIP(connectCtx, usb.Selector(), target.Port); err != nil {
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
	m.identity.reset()
	if err = client.RestartServer(ctx); err != nil {
		return err
	}
	for _, d := range list {
		if d.ConnectionType == "tcp" && m.mode != "usb" {
			if e := m.adb.Connect(ctx, d.Serial); e != nil {
				log.Printf("[device] reconnect after ADB restart failed: %v", e)
			}
		}
	}
	current, err := m.adb.Devices(ctx)
	if err != nil {
		return err
	}
	m.updateDevices(ctx, current, true)
	m.RequestNetworkDiscovery()
	return nil
}
