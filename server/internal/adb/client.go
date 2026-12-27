package adb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Device struct {
	// Serial is the raw ADB endpoint in scan results, and the stable physical
	// device ID after device-layer aggregation.
	Serial           string `json:"serial"`
	TransportID      string `json:"-"` // ADB transport instance; never a public device ID.
	IdentityVerified bool   `json:"identityVerified"`
	ActiveSerial     string `json:"activeSerial,omitempty"`
	USBSerial        string `json:"usbSerial,omitempty"`
	TCPSerial        string `json:"tcpSerial,omitempty"`
	USBState         string `json:"usbState,omitempty"`
	TCPState         string `json:"tcpState,omitempty"`
	State            string `json:"state"`
	Product          string `json:"product,omitempty"`
	Model            string `json:"model,omitempty"`
	Device           string `json:"device,omitempty"`
	ConnectionType   string `json:"connectionType"`
}

// Selector pins commands to the current ADB transport instance, not a reusable IP.
func (d Device) Selector() string {
	if d.TransportID != "" {
		return "transport:" + d.TransportID
	}
	if d.ActiveSerial != "" {
		return d.ActiveSerial
	}
	return d.Serial
}

func selectorArgs(serial string) []string {
	if strings.HasPrefix(serial, "transport:") {
		return []string{"-t", strings.TrimPrefix(serial, "transport:")}
	}
	return []string{"-s", serial}
}

type Client interface {
	StartServer(context.Context) error
	Devices(context.Context) ([]Device, error)
	Connect(context.Context, string) error
	Disconnect(context.Context, string) error
	Shell(context.Context, string, ...string) ([]byte, error)
	Push(context.Context, string, string, string) error
	Forward(context.Context, string, string) (string, error)
	RemoveForward(context.Context, string, string) error
}

type ExecClient struct {
	Path         string
	VendorKeyDir string
	lifecycle    sync.RWMutex
}

func New(path string) *ExecClient { return &ExecClient{Path: path} }

// ExecutablePath returns the configured adb executable for diagnostics.
func (c *ExecClient) ExecutablePath() string { return c.Path }

func (c *ExecClient) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.Path, args...)
	if c.VendorKeyDir != "" {
		cmd.Env = append(os.Environ(), "ADB_VENDOR_KEYS="+c.VendorKeyDir)
	}
	return cmd
}

func (c *ExecClient) run(ctx context.Context, args ...string) ([]byte, error) {
	c.lifecycle.RLock()
	defer c.lifecycle.RUnlock()
	return c.runUnlocked(ctx, args...)
}
func (c *ExecClient) runUnlocked(ctx context.Context, args ...string) ([]byte, error) {
	cmd := c.command(ctx, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("adb %s: %w: %s", strings.Join(redactSensitiveArgs(args), " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// redactSensitiveArgs prevents credentials passed to `adb shell input text`
// from appearing in error logs. Android PINs are numeric, but redact the
// argument unconditionally rather than relying on its format.
func redactSensitiveArgs(args []string) []string {
	redacted := append([]string(nil), args...)
	for i := 0; i+3 < len(redacted); i++ {
		if redacted[i] == "shell" && redacted[i+1] == "input" && redacted[i+2] == "text" {
			redacted[i+3] = "[REDACTED]"
		}
	}
	return redacted
}

// StartServer ensures the ADB daemon used by this process is running.
func (c *ExecClient) StartServer(ctx context.Context) error {
	_, err := c.run(ctx, "start-server")
	return err
}

func (c *ExecClient) Devices(ctx context.Context) ([]Device, error) {
	out, err := c.run(ctx, "devices", "-l")
	if err != nil {
		return nil, err
	}
	return parseDevices(string(out)), nil
}

func parseDevices(output string) []Device {
	devices := []Device{}
	scanner := bufio.NewScanner(strings.NewReader(output))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "List of devices") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		d := Device{Serial: fields[0], ActiveSerial: fields[0], State: fields[1], ConnectionType: "usb"}
		if strings.Contains(d.Serial, ":") || strings.HasSuffix(strings.TrimSuffix(d.Serial, "."), "._adb-tls-connect._tcp") {
			d.ConnectionType = "tcp"
			d.TCPSerial = d.Serial
		} else {
			d.USBSerial = d.Serial
		}
		for _, field := range fields[2:] {
			kv := strings.SplitN(field, ":", 2)
			if len(kv) != 2 {
				continue
			}
			switch kv[0] {
			case "transport_id":
				if id, err := strconv.ParseUint(kv[1], 10, 64); err == nil && id > 0 {
					d.TransportID = kv[1]
				}
			case "product":
				d.Product = kv[1]
			case "model":
				d.Model = strings.ReplaceAll(kv[1], "_", " ")
			case "device":
				d.Device = kv[1]
			}
		}
		devices = append(devices, d)
	}
	return devices
}

func (c *ExecClient) Connect(ctx context.Context, serial string) error {
	if strings.TrimSpace(serial) == "" {
		return errors.New("ADB serial is required")
	}
	_, err := c.run(ctx, "connect", serial)
	return err
}

// TCPIP switches an already-authorized USB ADB connection to TCP mode.
func (c *ExecClient) TCPIP(ctx context.Context, serial string, port int) error {
	if strings.TrimSpace(serial) == "" {
		return errors.New("ADB serial is required")
	}
	if port < 1 || port > 65535 {
		return errors.New("invalid TCP ADB port")
	}
	_, err := c.run(ctx, append(selectorArgs(serial), "tcpip", fmt.Sprint(port))...)
	return err
}

func (c *ExecClient) Disconnect(ctx context.Context, serial string) error {
	if strings.TrimSpace(serial) == "" {
		return errors.New("ADB serial is required")
	}
	_, err := c.run(ctx, "disconnect", serial)
	return err
}

func (c *ExecClient) Shell(ctx context.Context, serial string, args ...string) ([]byte, error) {
	if serial == "" {
		return nil, errors.New("ADB serial is required")
	}
	cmdArgs := append(selectorArgs(serial), "shell")
	cmdArgs = append(cmdArgs, args...)
	return c.run(ctx, cmdArgs...)
}

func (c *ExecClient) Push(ctx context.Context, serial, local, remote string) error {
	if serial == "" {
		return errors.New("ADB serial is required")
	}
	_, err := c.run(ctx, append(selectorArgs(serial), "push", local, remote)...)
	return err
}

func (c *ExecClient) Forward(ctx context.Context, serial, remote string) (string, error) {
	out, err := c.run(ctx, append(selectorArgs(serial), "forward", "tcp:0", remote)...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (c *ExecClient) RemoveForward(ctx context.Context, serial, local string) error {
	_, err := c.run(ctx, append(selectorArgs(serial), "forward", "--remove", local)...)
	return err
}

// WaitForDevice is useful when a wireless ADB connect has just been requested.
func WaitForDevice(ctx context.Context, c Client, serial string, timeout time.Duration) (Device, error) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		devices, err := c.Devices(ctx)
		if err == nil {
			for _, d := range devices {
				if d.Serial == serial && d.State == "device" {
					return d, nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return Device{}, ctx.Err()
		case <-deadline.C:
			return Device{}, fmt.Errorf("device %s did not become ready", serial)
		case <-ticker.C:
		}
	}
}

func (c *ExecClient) RestartServer(ctx context.Context) error {
	c.lifecycle.Lock()
	defer c.lifecycle.Unlock()
	if _, err := c.runUnlocked(ctx, "kill-server"); err != nil {
		return err
	}
	_, err := c.runUnlocked(ctx, "start-server")
	return err
}
