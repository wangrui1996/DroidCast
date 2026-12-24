package scrcpy

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"remote-control/server/internal/adb"
	"remote-control/server/internal/transport"
	"remote-control/server/internal/videoquality"
)

const remoteServerPath = "/data/local/tmp/scrcpy-server.jar"
const socketName = "scrcpy"
const maxVideoPacketSize = 64 << 20
const deviceNameSize = 64
const keyCodeWakeup = 224
const videoStreamMetadataSize = 12

var versionPattern = regexp.MustCompile(`(?m)^scrcpy\s+([0-9]+\.[0-9]+(?:\.[0-9]+)?)`)

type Adapter struct {
	adb        adb.Client
	scrcpyPath string
	serverPath string

	mu              sync.RWMutex
	serial          string
	localForward    string
	cancel          context.CancelFunc
	done            chan struct{}
	processErr      error
	videoConn       net.Conn
	audioConn       net.Conn
	controlConn     net.Conn
	streamDone      chan struct{}
	streamErr       error
	videoWidth      uint16
	videoHeight     uint16
	videoPublish    func(context.Context, transport.VideoPacket) error
	audioPublish    func(context.Context, transport.AudioPacket) error
	audioEnabled    bool
	audioCodec      string
	audioSampleRate uint32
	audioChannels   uint32
	audioStreamErr  error
	writeMu         sync.Mutex
	running         bool
}

func New(client adb.Client, scrcpyPath, serverPath string) *Adapter {
	if strings.TrimSpace(scrcpyPath) == "" {
		scrcpyPath = "scrcpy"
	}
	return &Adapter{
		adb:        client,
		scrcpyPath: strings.TrimSpace(scrcpyPath),
		serverPath: strings.TrimSpace(serverPath),
	}
}

// resolveRuntime discovers the client executable, obtains its version, and
// resolves the matching server artifact. It is deliberately lazy: ADB device
// discovery and server startup do not require Scrcpy to be installed.
func (a *Adapter) resolveRuntime(ctx context.Context) (string, string, string, error) {
	clientPath, err := exec.LookPath(a.scrcpyPath)
	if err != nil {
		return "", "", "", fmt.Errorf("scrcpy executable %q not found in PATH; install scrcpy or set SCRCPY_PATH: %w", a.scrcpyPath, err)
	}

	versionCmd := exec.CommandContext(ctx, clientPath, "--version")
	output, err := versionCmd.CombinedOutput()
	if err != nil {
		return "", "", "", fmt.Errorf("get scrcpy version using %q --version: %w: %s",
			clientPath, err, strings.TrimSpace(string(output)))
	}
	match := versionPattern.FindStringSubmatch(string(output))
	if len(match) != 2 {
		return "", "", "", fmt.Errorf("unable to parse scrcpy version from %q output: %s",
			clientPath, strings.TrimSpace(string(output)))
	}
	version := match[1]

	serverPath, err := ResolveServerPath(a.serverPath, clientPath)
	if err != nil {
		return "", "", "", err
	}
	if err := validateDebianServerVersion(ctx, serverPath, version); err != nil {
		return "", "", "", err
	}
	return clientPath, serverPath, version, nil
}

// ResolveServerPath uses an explicit path when supplied. Otherwise it checks
// locations relative to the resolved Scrcpy executable, followed by common
// Linux package locations (including Ubuntu/Debian apt installations).
func ResolveServerPath(configured, clientPath string) (string, error) {
	if configured = strings.TrimSpace(configured); configured != "" {
		path, err := validateServerPath(configured)
		if err != nil {
			return "", fmt.Errorf("SCRCPY_SERVER_PATH %q is invalid: %w", configured, err)
		}
		return path, nil
	}

	candidates := make([]string, 0, 8)
	if clientPath != "" {
		resolvedClient, err := filepath.EvalSymlinks(clientPath)
		if err == nil {
			clientDir := filepath.Dir(resolvedClient)
			candidates = append(candidates,
				filepath.Join(clientDir, "scrcpy-server"),
				filepath.Join(clientDir, "scrcpy-server.jar"),
				filepath.Join(clientDir, "..", "share", "scrcpy", "scrcpy-server"),
				filepath.Join(clientDir, "..", "share", "scrcpy", "scrcpy-server.jar"),
			)
		}
	}

	candidates = append(candidates,
		"/usr/share/scrcpy/scrcpy-server",
		"/usr/local/share/scrcpy/scrcpy-server",
		"/usr/lib/scrcpy/scrcpy-server",
	)

	seen := make(map[string]struct{}, len(candidates))
	for _, candidate := range candidates {
		candidate = filepath.Clean(candidate)
		if _, ok := seen[candidate]; ok {
			continue
		}
		seen[candidate] = struct{}{}

		path, err := validateServerPath(candidate)
		if err == nil {
			return path, nil
		}
	}

	return "", fmt.Errorf(
		"scrcpy-server not found; searched locations relative to %q and standard Linux locations; set SCRCPY_SERVER_PATH explicitly",
		clientPath,
	)
}

func validateServerPath(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("file is not readable: %w", err)
	}
	_ = file.Close()
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return abs, nil
}

// Debian packages install scrcpy and scrcpy-server together. When dpkg metadata
// is available, compare the package's upstream version with the client version.
// For non-dpkg/manual installations, the colocated release artifacts are
// treated as a matched distribution; there is no portable JAR version query.
func validateDebianServerVersion(ctx context.Context, serverPath, clientVersion string) error {
	query := exec.CommandContext(ctx, "dpkg-query", "-S", serverPath)
	ownerOutput, err := query.Output()
	if err != nil {
		return nil // Not a dpkg-managed file (or dpkg is unavailable).
	}

	owner := strings.TrimSpace(string(ownerOutput))
	colon := strings.Index(owner, ": ")
	if colon < 0 {
		return nil
	}
	pkg := strings.TrimSpace(owner[:colon])
	pkg = strings.TrimSuffix(pkg, ":")
	if pkg == "" {
		return nil
	}

	versionQuery := exec.CommandContext(ctx, "dpkg-query", "-W", "-f=${Version}", pkg)
	versionOutput, err := versionQuery.Output()
	if err != nil {
		return fmt.Errorf("read installed %s package version: %w", pkg, err)
	}
	packageVersion := normalizePackageVersion(strings.TrimSpace(string(versionOutput)))
	if packageVersion != "" && packageVersion != clientVersion {
		return fmt.Errorf("scrcpy client/server version mismatch: client=%s, server package=%s (%s)",
			clientVersion, packageVersion, pkg)
	}
	return nil
}

func normalizePackageVersion(version string) string {
	if i := strings.IndexByte(version, ':'); i >= 0 {
		version = version[i+1:]
	}
	if i := strings.IndexAny(version, "-+"); i >= 0 {
		version = version[:i]
	}
	return version
}

// SetVideoPublisher connects the Scrcpy video source to the selected network transport.
func (a *Adapter) SetVideoPublisher(publish func(context.Context, transport.VideoPacket) error) {
	a.mu.Lock()
	a.videoPublish = publish
	a.mu.Unlock()
}

func (a *Adapter) SetAudioPublisher(publish func(context.Context, transport.AudioPacket) error) {
	a.mu.Lock()
	a.audioPublish = publish
	a.mu.Unlock()
}

// Start starts a matching Scrcpy server, opens its video/control sockets and
// begins forwarding H.264 access units. This implementation targets Scrcpy 2.x+.
func (a *Adapter) Start(ctx context.Context, serial string) error {
	return a.StartWithQuality(ctx, serial, videoquality.Default())
}

func (a *Adapter) StartWithQuality(ctx context.Context, serial string, profile videoquality.Profile) error {
	if err := a.startWithQuality(ctx, serial, profile, true); err == nil {
		return nil
	} else {
		log.Printf("[scrcpy] audio-enabled startup failed; retrying video-only: %v", err)
	}
	return a.startWithQuality(ctx, serial, profile, false)
}

func (a *Adapter) startWithQuality(ctx context.Context, serial string, profile videoquality.Profile, enableAudio bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.running && a.isProcessAliveLocked() && a.isStreamAliveLocked() {
		if a.serial == serial {
			return nil
		}
		return errors.New("scrcpy is already running for another device")
	}
	// A dead process or failed video stream must not poison the next Connect.
	if a.running {
		oldSerial, oldForward, oldCancel := a.serial, a.localForward, a.cancel
		videoConn, audioConn, controlConn := a.videoConn, a.audioConn, a.controlConn
		a.running = false
		a.serial, a.localForward, a.cancel, a.done = "", "", nil, nil
		a.videoConn, a.audioConn, a.controlConn, a.streamDone = nil, nil, nil, nil
		if videoConn != nil {
			_ = videoConn.Close()
		}
		if audioConn != nil {
			_ = audioConn.Close()
		}
		if controlConn != nil {
			_ = controlConn.Close()
		}
		if oldCancel != nil {
			oldCancel()
		}
		if oldForward != "" {
			_ = a.adb.RemoveForward(ctx, oldSerial, oldForward)
		}
	}
	if a.adb == nil {
		return errors.New("ADB client is not configured")
	}
	if a.videoPublish == nil {
		return errors.New("video publisher is not configured")
	}

	_, serverPath, version, err := a.resolveRuntime(ctx)
	if err != nil {
		return err
	}
	if !supportsModernProtocol(version) {
		return fmt.Errorf("Scrcpy %s is not supported by this transport adapter; use Scrcpy 2.0 or newer with its matching server", version)
	}
	if err := a.adb.Push(ctx, serial, serverPath, remoteServerPath); err != nil {
		return fmt.Errorf("push scrcpy-server (%s): %w", serverPath, err)
	}
	localPort, err := a.adb.Forward(ctx, serial, "localabstract:"+socketName)
	if err != nil {
		return fmt.Errorf("create scrcpy ADB forward: %w", err)
	}
	localForward := "tcp:" + strings.TrimSpace(localPort)
	port, err := strconv.Atoi(strings.TrimSpace(localPort))
	if err != nil || port < 1 || port > 65535 {
		_ = a.adb.RemoveForward(context.Background(), serial, localForward)
		return fmt.Errorf("ADB returned invalid forward port %q", localPort)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	processDone := make(chan struct{})
	processErr := make(chan error, 1)
	args := []string{
		"CLASSPATH=" + remoteServerPath,
		"app_process", "/", "com.genymobile.scrcpy.Server", version,
		"log_level=info", "audio=" + strconv.FormatBool(enableAudio), "video=true", "control=true",
		"tunnel_forward=true", "send_dummy_byte=true",
	}
	if enableAudio {
		args = append(args, "require_audio=true", "audio_codec=opus")
	}
	if profile.BitRate != "" {
		args = append(args, "video_bit_rate="+profile.BitRate)
	}
	if profile.MaxFPS > 0 {
		args = append(args, "max_fps="+strconv.Itoa(profile.MaxFPS))
	}
	if profile.MaxSize > 0 {
		args = append(args, "max_size="+strconv.Itoa(profile.MaxSize))
	}
	go func() {
		_, runErr := a.adb.Shell(runCtx, serial, args...)
		processErr <- runErr
		close(processDone)
	}()

	dialCtx, dialCancel := context.WithTimeout(ctx, 15*time.Second)
	defer dialCancel()
	dialer := net.Dialer{Timeout: 500 * time.Millisecond}
	videoConn, marker, err := dialScrcpyVideoSocket(dialCtx, &dialer, port, processDone, processErr)
	if err != nil {
		cancel()
		_ = a.adb.RemoveForward(context.Background(), serial, localForward)
		return fmt.Errorf("connect Scrcpy video socket: %w", err)
	}
	var audioConn, controlConn net.Conn
	cleanup := func() {
		_ = videoConn.Close()
		if audioConn != nil {
			_ = audioConn.Close()
		}
		if controlConn != nil {
			_ = controlConn.Close()
		}
		cancel()
		_ = a.adb.RemoveForward(context.Background(), serial, localForward)
	}
	// In forward mode, the server accepts every enabled socket before it
	// sends device metadata. Since video is the first socket, connect control
	// before reading metadata to avoid a client/server handshake deadlock.
	if marker != 0 {
		cleanup()
		return fmt.Errorf("unexpected Scrcpy dummy byte 0x%02x", marker)
	}
	if deadline, ok := dialCtx.Deadline(); ok {
		_ = videoConn.SetReadDeadline(deadline)
	}
	if enableAudio {
		audioConn, err = dialScrcpySocket(dialCtx, &dialer, port, processDone, processErr)
		if err != nil {
			cleanup()
			return fmt.Errorf("connect Scrcpy audio socket: %w", err)
		}
		if deadline, ok := dialCtx.Deadline(); ok {
			_ = audioConn.SetReadDeadline(deadline)
		}
	}
	controlConn, err = dialScrcpySocket(dialCtx, &dialer, port, processDone, processErr)
	if err != nil {
		cleanup()
		return fmt.Errorf("connect Scrcpy control socket: %w", err)
	}

	// Device metadata is a fixed 64-byte UTF-8 device name. It is sent only
	// after DesktopConnection has accepted all enabled sockets.
	var deviceName [deviceNameSize]byte
	if _, err := io.ReadFull(videoConn, deviceName[:]); err != nil {
		cleanup()
		return fmt.Errorf("read Scrcpy device metadata: %w", err)
	}
	var streamMeta [videoStreamMetadataSize]byte
	if _, err := io.ReadFull(videoConn, streamMeta[:]); err != nil {
		cleanup()
		return fmt.Errorf("read Scrcpy video metadata: %w", err)
	}
	if string(streamMeta[:4]) != "h264" {
		cleanup()
		return fmt.Errorf("unsupported Scrcpy video codec %q (expected h264)", string(streamMeta[:4]))
	}
	width := binary.BigEndian.Uint32(streamMeta[4:8])
	height := binary.BigEndian.Uint32(streamMeta[8:12])
	if width == 0 || height == 0 || width > 65535 || height > 65535 {
		cleanup()
		return fmt.Errorf("invalid Scrcpy video dimensions %dx%d", width, height)
	}
	var audioCodec string
	var audioRate, audioChannels uint32
	if enableAudio {
		var audioMeta [4]byte
		if _, err := io.ReadFull(audioConn, audioMeta[:]); err != nil {
			cleanup()
			return fmt.Errorf("read Scrcpy audio codec metadata: %w", err)
		}
		audioCodec = string(audioMeta[:])
		if audioCodec != "opus" {
			cleanup()
			return fmt.Errorf("unsupported Scrcpy audio codec %q (expected opus)", audioCodec)
		}
		// Scrcpy encodes audio as Opus. Opus decoding uses a 48 kHz clock;
		// Android playback capture is exposed as stereo by this server mode.
		audioRate, audioChannels = 48000, 2
		_ = audioConn.SetReadDeadline(time.Time{})
	}

	a.serial = serial
	a.localForward = localForward
	a.cancel = cancel
	a.done = processDone
	a.processErr = nil
	a.videoConn = videoConn
	a.audioConn = audioConn
	a.controlConn = controlConn
	a.audioEnabled = enableAudio
	a.audioCodec, a.audioSampleRate, a.audioChannels = audioCodec, audioRate, audioChannels
	a.audioStreamErr = nil
	a.streamDone = make(chan struct{})
	a.streamErr = nil
	a.videoWidth = uint16(width)
	a.videoHeight = uint16(height)
	_ = videoConn.SetReadDeadline(time.Time{})
	a.running = true
	go a.readVideo(runCtx, videoConn, a.streamDone)
	if enableAudio {
		go a.readAudio(runCtx, audioConn)
	}
	go func() {
		<-processDone
		a.mu.Lock()
		if a.serial == serial {
			select {
			case err := <-processErr:
				a.processErr = err
				if err != nil {
					log.Printf("[scrcpy] server process exited: %v", err)
				}
			default:
			}
		}
		a.mu.Unlock()
	}()
	return nil
}

func supportsModernProtocol(version string) bool {
	parts := strings.Split(version, ".")
	if len(parts) < 2 {
		return false
	}
	major, err := strconv.Atoi(parts[0])
	return err == nil && major >= 2
}

func dialScrcpyVideoSocket(ctx context.Context, dialer *net.Dialer, port int, processDone <-chan struct{}, processErr <-chan error) (net.Conn, byte, error) {
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		conn, err := dialer.DialContext(ctx, "tcp", address)
		if err == nil {
			_ = conn.SetReadDeadline(time.Now().Add(600 * time.Millisecond))
			var marker [1]byte
			if _, readErr := io.ReadFull(conn, marker[:]); readErr == nil {
				return conn, marker[0], nil
			}
			_ = conn.Close()
		}
		select {
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-processDone:
			select {
			case runErr := <-processErr:
				if runErr != nil {
					return nil, 0, fmt.Errorf("Scrcpy server exited: %w", runErr)
				}
			default:
			}
			return nil, 0, errors.New("Scrcpy server exited before video socket became ready")
		case <-ticker.C:
		}
	}
}

func dialScrcpySocket(ctx context.Context, dialer *net.Dialer, port int, processDone <-chan struct{}, processErr <-chan error) (net.Conn, error) {
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		conn, err := dialer.DialContext(ctx, "tcp", address)
		if err == nil {
			return conn, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-processDone:
			select {
			case runErr := <-processErr:
				if runErr != nil {
					return nil, fmt.Errorf("Scrcpy server exited: %w", runErr)
				}
			default:
			}
			return nil, errors.New("Scrcpy server exited before socket became available")
		case <-ticker.C:
		}
	}
}

func (a *Adapter) readVideo(ctx context.Context, conn net.Conn, done chan struct{}) {
	defer close(done)
	for {
		var header [12]byte
		if _, err := io.ReadFull(conn, header[:]); err != nil {
			if ctx.Err() == nil {
				a.setStreamError(fmt.Errorf("read Scrcpy video frame header: %w", err))
			}
			return
		}
		ptsFlags := binary.BigEndian.Uint64(header[:8])
		packetSize := binary.BigEndian.Uint32(header[8:12])
		if packetSize == 0 || packetSize > maxVideoPacketSize {
			a.setStreamError(fmt.Errorf("invalid Scrcpy video packet size %d", packetSize))
			return
		}
		data := make([]byte, packetSize)
		if _, err := io.ReadFull(conn, data); err != nil {
			if ctx.Err() == nil {
				a.setStreamError(fmt.Errorf("read Scrcpy video payload: %w", err))
			}
			return
		}
		// Scrcpy reserves the two most significant PTS bits for config/key flags.
		isConfig := ptsFlags&(uint64(1)<<63) != 0
		keyFrame := ptsFlags&(uint64(1)<<62) != 0
		ptsMicros := ptsFlags & ((uint64(1) << 62) - 1)
		_ = isConfig // Config NAL units are forwarded; the browser caches SPS/PPS.
		a.mu.RLock()
		publish := a.videoPublish
		a.mu.RUnlock()
		if publish != nil {
			if err := publish(ctx, transport.VideoPacket{Data: data, PTS: time.Duration(ptsMicros) * time.Microsecond, KeyFrame: keyFrame, Codec: "h264"}); err != nil && ctx.Err() == nil {
				log.Printf("[scrcpy] publish video packet: %v", err)
			}
		}
	}
}

func (a *Adapter) readAudio(ctx context.Context, conn net.Conn) {
	for {
		var header [12]byte
		if _, err := io.ReadFull(conn, header[:]); err != nil {
			if ctx.Err() == nil {
				a.setAudioStreamError(fmt.Errorf("read Scrcpy audio frame header: %w", err))
			}
			return
		}
		ptsFlags := binary.BigEndian.Uint64(header[:8])
		isConfig := ptsFlags&(uint64(1)<<63) != 0
		size := binary.BigEndian.Uint32(header[8:12])
		if size == 0 || size > 1<<20 {
			a.setAudioStreamError(fmt.Errorf("invalid Scrcpy audio packet size %d", size))
			return
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(conn, data); err != nil {
			if ctx.Err() == nil {
				a.setAudioStreamError(fmt.Errorf("read Scrcpy audio payload: %w", err))
			}
			return
		}
		if isConfig {
			continue
		}
		pts := ptsFlags & ((uint64(1) << 62) - 1)
		a.mu.RLock()
		publish, codec, rate, channels := a.audioPublish, a.audioCodec, a.audioSampleRate, a.audioChannels
		a.mu.RUnlock()
		if publish != nil {
			if err := publish(ctx, transport.AudioPacket{Data: data, PTS: time.Duration(pts) * time.Microsecond, Codec: codec, SampleRate: rate, Channels: channels}); err != nil && ctx.Err() == nil {
				log.Printf("[scrcpy] publish audio packet: %v", err)
			}
		}
	}
}

func (a *Adapter) setAudioStreamError(err error) {
	a.mu.Lock()
	a.audioStreamErr = err
	conn := a.audioConn
	a.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	log.Printf("[scrcpy] audio stream stopped: %v", err)
}

func (a *Adapter) setStreamError(err error) {
	a.mu.Lock()
	a.streamErr = err
	cancel := a.cancel
	controlConn := a.controlConn
	audioConn := a.audioConn
	a.mu.Unlock()
	log.Printf("[scrcpy] video stream stopped: %v", err)
	if audioConn != nil {
		_ = audioConn.Close()
	}
	if controlConn != nil {
		_ = controlConn.Close()
	}
	if cancel != nil {
		cancel()
	}
}

// SendControl serializes a browser event using Scrcpy's binary control protocol.
func (a *Adapter) SendControl(ctx context.Context, event transport.ControlEvent) error {
	a.mu.RLock()
	conn, width, height := a.controlConn, a.videoWidth, a.videoHeight
	a.mu.RUnlock()
	if conn == nil {
		return errors.New("Scrcpy control socket is not connected")
	}
	messages, err := encodeControl(event, width, height)
	if err != nil {
		return err
	}
	a.writeMu.Lock()
	defer a.writeMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
	for _, message := range messages {
		if err := ctx.Err(); err != nil {
			return err
		}
		for len(message) > 0 {
			n, err := conn.Write(message)
			if err != nil {
				return fmt.Errorf("write Scrcpy control message: %w", err)
			}
			if n == 0 {
				return io.ErrShortWrite
			}
			message = message[n:]
		}
	}
	return nil
}

// WakeDevice sends Android KEYCODE_WAKEUP through the existing Scrcpy
// control socket. Unlike KEYCODE_POWER, this is not a toggle operation.
func (a *Adapter) WakeDevice(ctx context.Context) error {
	return a.SendControl(ctx, transport.ControlEvent{
		Type:   "system",
		Action: "wakeup",
	})
}

func encodeControl(event transport.ControlEvent, width, height uint16) ([][]byte, error) {
	key := func(keyCode uint32) [][]byte { return [][]byte{encodeKey(0, keyCode), encodeKey(1, keyCode)} }
	switch event.Type {
	case "pointer":
		var action byte
		switch event.Action {
		case "down":
			action = 0
		case "up", "cancel":
			action = 1
		case "move":
			action = 2
		default:
			return nil, fmt.Errorf("unsupported pointer action %q", event.Action)
		}
		if width == 0 || height == 0 {
			return nil, errors.New("Scrcpy video dimensions are unavailable")
		}
		x := uint32(clamp01(event.X) * float64(width-1))
		y := uint32(clamp01(event.Y) * float64(height-1))
		// Scrcpy INJECT_TOUCH_EVENT is a fixed 32-byte message:
		// type, action, pointer_id, position, pressure, action_button, buttons.
		msg := make([]byte, 32)
		msg[0], msg[1] = 2, action
		binary.BigEndian.PutUint64(msg[2:10], uint64(event.PointerID))
		binary.BigEndian.PutUint32(msg[10:14], x)
		binary.BigEndian.PutUint32(msg[14:18], y)
		binary.BigEndian.PutUint16(msg[18:20], width)
		binary.BigEndian.PutUint16(msg[20:22], height)

		pressure := uint16(0xffff)
		if action == 1 { // ACTION_UP / ACTION_CANCEL
			pressure = 0
		}
		binary.BigEndian.PutUint16(msg[22:24], pressure)
		binary.BigEndian.PutUint32(msg[24:28], 0) // action_button
		binary.BigEndian.PutUint32(msg[28:32], 0) // buttons
		return [][]byte{msg}, nil
	case "text":
		if len(event.Text) > 1<<20 {
			return nil, errors.New("text input is too large")
		}
		msg := make([]byte, 5+len(event.Text))
		msg[0] = 1
		binary.BigEndian.PutUint32(msg[1:5], uint32(len(event.Text)))
		copy(msg[5:], event.Text)
		return [][]byte{msg}, nil
	case "key":
		if event.KeyCode < 0 {
			return nil, errors.New("invalid Android keycode")
		}
		return key(uint32(event.KeyCode)), nil
	case "system":
		switch event.Action {
		case "back":
			return key(4), nil
		case "home":
			return key(3), nil
		case "recent":
			return key(187), nil
		case "power":
			return key(26), nil
		case "wakeup":
			return key(keyCodeWakeup), nil
		case "volume_up":
			return key(24), nil
		case "volume_down":
			return key(25), nil
		default:
			return nil, fmt.Errorf("unsupported system action %q", event.Action)
		}
	default:
		return nil, fmt.Errorf("unsupported control event type %q", event.Type)
	}
}

func encodeKey(action byte, keyCode uint32) []byte {
	msg := make([]byte, 14)
	msg[0], msg[1] = 0, action
	binary.BigEndian.PutUint32(msg[2:6], keyCode)
	binary.BigEndian.PutUint32(msg[6:10], 0)  // repeat
	binary.BigEndian.PutUint32(msg[10:14], 0) // metastate
	return msg
}

func clamp01(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

// LastError returns the most recent process or video-stream failure, if any.
func (a *Adapter) LastError() error {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.streamErr != nil {
		return a.streamErr
	}
	return a.processErr
}

func (a *Adapter) Stop() error {
	a.mu.Lock()
	if !a.running && a.cancel == nil {
		a.mu.Unlock()
		return nil
	}
	serial, forward, cancel := a.serial, a.localForward, a.cancel
	videoConn, audioConn, controlConn := a.videoConn, a.audioConn, a.controlConn
	a.running = false
	a.serial, a.localForward, a.cancel, a.done = "", "", nil, nil
	a.videoConn, a.audioConn, a.controlConn = nil, nil, nil
	a.mu.Unlock()
	if videoConn != nil {
		_ = videoConn.Close()
	}
	if audioConn != nil {
		_ = audioConn.Close()
	}
	if controlConn != nil {
		_ = controlConn.Close()
	}
	if cancel != nil {
		cancel()
	}
	ctx, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	if forward != "" {
		if err := a.adb.RemoveForward(ctx, serial, forward); err != nil {
			return fmt.Errorf("remove scrcpy ADB forward: %w", err)
		}
	}
	return nil
}

func (a *Adapter) AudioAvailable() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.running && a.isProcessAliveLocked() && a.isStreamAliveLocked() && a.audioEnabled && a.audioConn != nil && a.audioStreamErr == nil
}

func (a *Adapter) Running() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.running && a.isProcessAliveLocked() && a.isStreamAliveLocked()
}

func (a *Adapter) isProcessAliveLocked() bool {
	if a.done == nil {
		return false
	}
	select {
	case <-a.done:
		return false
	default:
		return true
	}
}
func (a *Adapter) isStreamAliveLocked() bool {
	if a.streamDone == nil {
		return false
	}
	select {
	case <-a.streamDone:
		return false
	default:
		return true
	}
}
