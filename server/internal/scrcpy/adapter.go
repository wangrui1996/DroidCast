package scrcpy

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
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

const minAudioSDK = 30 // Android 11
const remoteServerPathPrefix = "/data/local/tmp/droidcast-scrcpy-"
const socketNamePrefix = "scrcpy_"
const maxVideoPacketSize = 64 << 20
const deviceNameSize = 64
const keyCodeWakeup = 224
const videoStreamMetadataSize = 12

var errAudioStartup = errors.New("Scrcpy audio startup failed")

var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+(?:\.[0-9]+)?$`)

type Adapter struct {
	adb        adb.Client
	version    string
	serverPath string

	lifecycleMu     sync.Mutex // serialize Start and Stop, including failed startup cleanup
	mu              sync.RWMutex
	serial          string
	localForward    string
	remotePath      string
	cancel          context.CancelFunc
	done            chan struct{}
	processErr      error
	videoConn       net.Conn
	audioConn       net.Conn
	controlConn     net.Conn
	streamDone      chan struct{}
	audioDone       chan struct{}
	streamErr       error
	videoWidth      uint16
	videoHeight     uint16
	videoPublish    func(context.Context, transport.VideoPacket) error
	videoReset      func()
	videoWait       func(context.Context) error
	audioPublish    func(context.Context, transport.AudioPacket) error
	audioEnabled    bool
	audioCodec      string
	audioSampleRate uint32
	audioChannels   uint32
	audioStreamErr  error
	writeMu         sync.Mutex
	running         bool
}

func New(client adb.Client, version, serverPath string) *Adapter {
	return &Adapter{
		adb:        client,
		version:    strings.TrimSpace(version),
		serverPath: strings.TrimSpace(serverPath),
	}
}

// resolveRuntime validates the explicitly configured server artifact and version.
func (a *Adapter) resolveRuntime() (string, string, error) {
	if !versionPattern.MatchString(a.version) {
		return "", "", fmt.Errorf("invalid SCRCPY_VERSION %q; expected a numeric release version", a.version)
	}
	if a.serverPath == "" {
		return "", "", errors.New("SCRCPY_SERVER_PATH is required")
	}
	serverPath, err := validateServerPath(a.serverPath)
	if err != nil {
		return "", "", fmt.Errorf("SCRCPY_SERVER_PATH %q is invalid: %w", a.serverPath, err)
	}
	return serverPath, a.version, nil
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

// SetVideoLifecycle wires stream reset and first-decodable-GOP readiness.
func (a *Adapter) SetVideoLifecycle(reset func(), wait func(context.Context) error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.videoReset, a.videoWait = reset, wait
}

func (a *Adapter) resetVideo() {
	a.mu.RLock()
	reset := a.videoReset
	a.mu.RUnlock()
	if reset != nil {
		reset()
	}
}

func (a *Adapter) waitVideo(ctx context.Context) error {
	a.mu.RLock()
	wait := a.videoWait
	done := a.streamDone
	a.mu.RUnlock()
	if wait == nil {
		return errors.New("video readiness handler is not configured")
	}
	if done == nil {
		return errors.New("Scrcpy video stream is not running")
	}
	readyCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	go func() {
		select {
		case <-done:
			cancel()
		case <-readyCtx.Done():
		}
	}()
	if err := wait(readyCtx); err != nil {
		return fmt.Errorf("wait for Scrcpy video configuration and keyframe: %w", err)
	}
	if !a.Running() {
		return errors.New("Scrcpy stream stopped during startup")
	}
	return nil
}

// Start starts a matching Scrcpy server, opens its video/control sockets and
// begins forwarding H.264 access units. This implementation targets Scrcpy 2.x+.
func (a *Adapter) Start(ctx context.Context, serial string) error {
	return a.StartWithQuality(ctx, serial, videoquality.Default())
}

func (a *Adapter) StartWithQuality(ctx context.Context, serial string, profile videoquality.Profile) error {
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()

	a.mu.Lock()
	if a.running && a.isProcessAliveLocked() && a.isStreamAliveLocked() {
		sameDevice := a.serial == serial
		a.mu.Unlock()
		if sameDevice {
			return nil
		}
		return errors.New("scrcpy is already running for another device")
	}
	a.mu.Unlock()

	if a.adb == nil {
		return errors.New("ADB client is not configured")
	}
	if err := a.stopSession(); err != nil {
		log.Printf("[scrcpy] previous session cleanup: %v", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	enableAudio := a.canCaptureAudio(ctx, serial)
	if err := ctx.Err(); err != nil {
		return err
	}
	err := a.startWithQuality(ctx, serial, profile, enableAudio)
	if enableAudio && errors.Is(err, errAudioStartup) && ctx.Err() == nil {
		log.Printf("[scrcpy] audio startup failed; retrying video-only: %v", err)
		if retryErr := a.startWithQuality(ctx, serial, profile, false); retryErr != nil {
			return fmt.Errorf("video-only retry failed: %w (initial audio failure: %v)", retryErr, err)
		}
		err = nil
	}
	if err != nil {
		return err
	}
	if err = a.waitVideo(ctx); err != nil {
		return errors.Join(err, a.stopSession())
	}
	log.Printf("[scrcpy] first decodable video GOP ready: serial=%s", serial)
	return nil
}

func (a *Adapter) canCaptureAudio(ctx context.Context, serial string) bool {
	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := a.adb.Shell(checkCtx, serial, "getprop", "ro.build.version.sdk")
	if err != nil {
		log.Printf("[scrcpy] cannot query Android SDK for %s; starting video-only: %v", serial, err)
		return false
	}
	sdk, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || sdk <= 0 {
		log.Printf("[scrcpy] invalid Android SDK for %s: %q; starting video-only", serial, strings.TrimSpace(string(out)))
		return false
	}
	if sdk < minAudioSDK {
		log.Printf("[scrcpy] Android SDK %d on %s does not support audio capture; starting video-only", sdk, serial)
		return false
	}
	return true
}

func (a *Adapter) startWithQuality(ctx context.Context, serial string, profile videoquality.Profile, enableAudio bool) error {
	a.mu.RLock()
	hasPublisher := a.videoPublish != nil
	a.mu.RUnlock()
	if !hasPublisher {
		return errors.New("video publisher is not configured")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	serverPath, version, err := a.resolveRuntime()
	if err != nil {
		return err
	}
	if !supportsModernProtocol(version) {
		return fmt.Errorf("Scrcpy %s is not supported by this transport adapter; use Scrcpy 2.0 or newer with its matching server", version)
	}
	// A different JAR and localabstract socket for each launch prevents the
	// previous server's asynchronous self-cleanup from deleting the next JAR
	// or a stale server from accepting the next session's connections.
	var randomID [4]byte
	if _, err := rand.Read(randomID[:]); err != nil {
		return fmt.Errorf("generate Scrcpy session ID: %w", err)
	}
	scid := fmt.Sprintf("%08x", binary.BigEndian.Uint32(randomID[:])&0x7fffffff)
	remotePath := remoteServerPathPrefix + scid + ".jar"
	var localForward string
	var cancel context.CancelFunc
	var processDone chan struct{}
	var videoConn, audioConn, controlConn net.Conn
	started := false
	defer func() {
		if !started {
			if cleanupErr := a.cleanupSession(serial, localForward, remotePath, cancel, processDone, videoConn, audioConn, controlConn); cleanupErr != nil {
				log.Printf("[scrcpy] failed startup cleanup: %v", cleanupErr)
			}
		}
	}()

	if err := a.adb.Push(ctx, serial, serverPath, remotePath); err != nil {
		return fmt.Errorf("push scrcpy-server (%s): %w", serverPath, err)
	}
	localPort, err := a.adb.Forward(ctx, serial, "localabstract:"+socketNamePrefix+scid)
	if err != nil {
		return fmt.Errorf("create scrcpy ADB forward: %w", err)
	}
	localForward = "tcp:" + strings.TrimSpace(localPort)
	port, err := strconv.Atoi(strings.TrimSpace(localPort))
	if err != nil || port < 1 || port > 65535 {
		localForward = ""
		return fmt.Errorf("ADB returned invalid forward port %q", localPort)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	cancel = runCancel
	processDone = make(chan struct{})
	processErr := make(chan error, 1)
	args := []string{
		"CLASSPATH=" + remotePath,
		"app_process", "/", "com.genymobile.scrcpy.Server", version,
		"scid=" + scid,
		"log_level=info", "audio=" + strconv.FormatBool(enableAudio), "video=true", "control=true",
		"tunnel_forward=true", "send_dummy_byte=true", "stay_awake=true",
		"video_codec_options=i-frame-interval=2",
	}
	if enableAudio {
		// Audio is optional: a capture failure must not terminate mirroring.
		args = append(args, "audio_codec=opus")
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
	var marker byte
	videoConn, marker, err = dialScrcpyVideoSocket(dialCtx, &dialer, port, processDone, processErr)
	if err != nil {
		return fmt.Errorf("connect Scrcpy video socket: %w", err)
	}
	// In forward mode the server accepts all enabled sockets (video, optional
	// audio, then control) before sending device metadata.
	if marker != 0 {
		return fmt.Errorf("unexpected Scrcpy dummy byte 0x%02x", marker)
	}
	if deadline, ok := dialCtx.Deadline(); ok {
		_ = videoConn.SetReadDeadline(deadline)
	}
	if enableAudio {
		audioConn, err = dialScrcpySocket(dialCtx, &dialer, port, processDone, processErr)
		if err != nil {
			return fmt.Errorf("%w: connect audio socket: %w", errAudioStartup, err)
		}
		if deadline, ok := dialCtx.Deadline(); ok {
			_ = audioConn.SetReadDeadline(deadline)
		}
	}
	controlConn, err = dialScrcpySocket(dialCtx, &dialer, port, processDone, processErr)
	if err != nil {
		return fmt.Errorf("connect Scrcpy control socket: %w", err)
	}

	// Device metadata is a fixed 64-byte UTF-8 device name. It is sent only
	// after DesktopConnection has accepted all enabled sockets.
	var deviceName [deviceNameSize]byte
	if _, err := io.ReadFull(videoConn, deviceName[:]); err != nil {
		return fmt.Errorf("read Scrcpy device metadata: %w", err)
	}
	var streamMeta [videoStreamMetadataSize]byte
	if _, err := io.ReadFull(videoConn, streamMeta[:]); err != nil {
		return fmt.Errorf("read Scrcpy video metadata: %w", err)
	}
	if string(streamMeta[:4]) != "h264" {
		return fmt.Errorf("unsupported Scrcpy video codec %q (expected h264)", string(streamMeta[:4]))
	}
	width := binary.BigEndian.Uint32(streamMeta[4:8])
	height := binary.BigEndian.Uint32(streamMeta[8:12])
	if width == 0 || height == 0 || width > 65535 || height > 65535 {
		return fmt.Errorf("invalid Scrcpy video dimensions %dx%d", width, height)
	}
	var audioCodec string
	var audioRate, audioChannels uint32
	if enableAudio {
		audioCodec, err = readAudioCodec(audioConn)
		if err != nil {
			return fmt.Errorf("%w: %w", errAudioStartup, err)
		}
		if audioCodec == "" {
			// 0x00000000 is the protocol's explicit non-fatal stream-disabled
			// marker, not a codec name. Keep the video/control sockets open.
			log.Printf("[scrcpy] device %s disabled audio capture; continuing video-only", serial)
			_ = audioConn.Close()
			audioConn = nil
			enableAudio = false
		} else {
			audioRate, audioChannels = 48000, 2
			_ = audioConn.SetReadDeadline(time.Time{})
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-processDone:
		if runErr := <-processErr; runErr != nil {
			return fmt.Errorf("Scrcpy server exited during startup: %w", runErr)
		}
		return errors.New("Scrcpy server exited during startup")
	default:
	}

	a.mu.Lock()
	a.serial = serial
	a.localForward = localForward
	a.remotePath = remotePath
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
	if enableAudio {
		a.audioDone = make(chan struct{})
	}
	a.streamErr = nil
	a.videoWidth = uint16(width)
	a.videoHeight = uint16(height)
	_ = videoConn.SetReadDeadline(time.Time{})
	a.running = true
	streamDone := a.streamDone
	audioDone := a.audioDone
	started = true
	a.mu.Unlock()

	go a.readVideo(runCtx, videoConn, streamDone)
	if enableAudio {
		go func() { defer close(audioDone); a.readAudio(runCtx, audioConn) }()
	}
	go func() {
		<-processDone
		a.mu.Lock()
		if a.done == processDone {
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

// readAudioCodec interprets the 4-byte Scrcpy audio stream header.
func readAudioCodec(r io.Reader) (string, error) {
	var meta [4]byte
	if _, err := io.ReadFull(r, meta[:]); err != nil {
		return "", fmt.Errorf("read audio codec metadata: %w", err)
	}
	switch binary.BigEndian.Uint32(meta[:]) {
	case 0:
		return "", nil
	case 1:
		return "", errors.New("device reported an audio stream configuration error")
	}
	if string(meta[:]) != "opus" {
		return "", fmt.Errorf("unsupported audio codec %q (expected opus)", string(meta[:]))
	}
	return "opus", nil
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
				a.setStreamError(conn, fmt.Errorf("read Scrcpy video frame header: %w", err))
			}
			return
		}
		ptsFlags := binary.BigEndian.Uint64(header[:8])
		packetSize := binary.BigEndian.Uint32(header[8:12])
		if packetSize == 0 || packetSize > maxVideoPacketSize {
			a.setStreamError(conn, fmt.Errorf("invalid Scrcpy video packet size %d", packetSize))
			return
		}
		data := make([]byte, packetSize)
		if _, err := io.ReadFull(conn, data); err != nil {
			if ctx.Err() == nil {
				a.setStreamError(conn, fmt.Errorf("read Scrcpy video payload: %w", err))
			}
			return
		}
		// Scrcpy reserves the two most significant PTS bits for config/key flags.
		isConfig := ptsFlags&(uint64(1)<<63) != 0
		keyFrame := ptsFlags&(uint64(1)<<62) != 0
		ptsMicros := ptsFlags & ((uint64(1) << 62) - 1)
		// Configuration packets are not video pictures; the shared GOP cache handles them separately.
		a.mu.RLock()
		publish := a.videoPublish
		current := a.videoConn == conn
		a.mu.RUnlock()
		if !current || ctx.Err() != nil {
			return
		}
		if publish != nil {
			if err := publish(ctx, transport.VideoPacket{Data: data, PTS: time.Duration(ptsMicros) * time.Microsecond, KeyFrame: keyFrame, Config: isConfig, Codec: "h264"}); err != nil && ctx.Err() == nil {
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
				a.setAudioStreamError(conn, fmt.Errorf("read Scrcpy audio frame header: %w", err))
			}
			return
		}
		ptsFlags := binary.BigEndian.Uint64(header[:8])
		isConfig := ptsFlags&(uint64(1)<<63) != 0
		size := binary.BigEndian.Uint32(header[8:12])
		if size == 0 || size > 1<<20 {
			a.setAudioStreamError(conn, fmt.Errorf("invalid Scrcpy audio packet size %d", size))
			return
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(conn, data); err != nil {
			if ctx.Err() == nil {
				a.setAudioStreamError(conn, fmt.Errorf("read Scrcpy audio payload: %w", err))
			}
			return
		}
		if isConfig {
			continue
		}
		pts := ptsFlags & ((uint64(1) << 62) - 1)
		a.mu.RLock()
		publish, codec, rate, channels := a.audioPublish, a.audioCodec, a.audioSampleRate, a.audioChannels
		current := a.audioConn == conn
		a.mu.RUnlock()
		if !current || ctx.Err() != nil {
			return
		}
		if publish != nil {
			if err := publish(ctx, transport.AudioPacket{Data: data, PTS: time.Duration(pts) * time.Microsecond, Codec: codec, SampleRate: rate, Channels: channels}); err != nil && ctx.Err() == nil {
				log.Printf("[scrcpy] publish audio packet: %v", err)
			}
		}
	}
}

func (a *Adapter) setAudioStreamError(conn net.Conn, err error) {
	a.mu.Lock()
	if a.audioConn != conn {
		a.mu.Unlock()
		return
	}
	a.audioStreamErr = err
	a.audioEnabled = false
	a.audioConn = nil
	a.mu.Unlock()
	_ = conn.Close()
	log.Printf("[scrcpy] audio stream stopped: %v", err)
}

func (a *Adapter) setStreamError(conn net.Conn, err error) {
	a.mu.Lock()
	if a.videoConn != conn {
		a.mu.Unlock()
		return
	}
	a.streamErr = err
	controlConn, audioConn := a.controlConn, a.audioConn
	a.mu.Unlock()
	log.Printf("[scrcpy] video stream stopped: %v", err)
	// Close the sockets first so the server can terminate normally.
	closeConnections(conn, audioConn, controlConn)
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
	a.lifecycleMu.Lock()
	defer a.lifecycleMu.Unlock()
	return a.stopSession()
}

func (a *Adapter) stopSession() error {
	a.mu.Lock()
	if !a.running && a.cancel == nil {
		a.mu.Unlock()
		a.resetVideo()
		return nil
	}
	serial, forward, remotePath, cancel, done := a.serial, a.localForward, a.remotePath, a.cancel, a.done
	videoConn, audioConn, controlConn := a.videoConn, a.audioConn, a.controlConn
	streamDone := a.streamDone
	audioDone := a.audioDone
	a.audioDone = nil
	a.running = false
	a.serial, a.localForward, a.remotePath, a.cancel, a.done = "", "", "", nil, nil
	a.videoConn, a.audioConn, a.controlConn, a.streamDone = nil, nil, nil, nil
	a.audioEnabled = false
	a.audioCodec, a.audioSampleRate, a.audioChannels = "", 0, 0
	a.mu.Unlock()
	err := a.cleanupSession(serial, forward, remotePath, cancel, done, videoConn, audioConn, controlConn)
	if streamDone != nil {
		<-streamDone
	}
	// Reset closes the old clients before waiting on any audio writer. No
	// new session starts until both readers have returned.
	a.resetVideo()
	if audioDone != nil {
		<-audioDone
	}
	return err
}

func closeConnections(conns ...net.Conn) {
	for _, conn := range conns {
		if conn != nil {
			_ = conn.Close()
		}
	}
}

func waitProcess(done <-chan struct{}, timeout time.Duration) bool {
	if done == nil {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// cleanupSession is used by both a failed startup and a normal Stop.
// Let the server handle its Android-side cleanup before cancelling adb shell.
// The per-launch path/socket isolate a later startup even if the device is
// disconnected or the previous Android process cannot be observed exiting.
func (a *Adapter) cleanupSession(serial, forward, remotePath string, cancel context.CancelFunc, done <-chan struct{}, conns ...net.Conn) error {
	closeConnections(conns...)
	if cancel != nil {
		waitProcess(done, time.Second)
		cancel()
		if !waitProcess(done, time.Second) {
			log.Printf("[scrcpy] timed out waiting for adb shell to exit: %s", serial)
		}
	}
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	var cleanupErr error
	if forward != "" {
		if err := a.adb.RemoveForward(ctx, serial, forward); err != nil {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove Scrcpy ADB forward: %w", err))
		}
	}
	if remotePath != "" {
		if _, err := a.adb.Shell(ctx, serial, "rm", "-f", remotePath); err != nil {
			cleanupErr = errors.Join(cleanupErr, fmt.Errorf("remove Scrcpy server file: %w", err))
		}
	}
	return cleanupErr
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
