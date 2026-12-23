package adb

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type Device struct {
	Serial         string `json:"serial"`
	State          string `json:"state"`
	Product        string `json:"product,omitempty"`
	Model          string `json:"model,omitempty"`
	Device         string `json:"device,omitempty"`
	ConnectionType string `json:"connectionType"`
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

type ExecClient struct{ Path string }

func New(path string) *ExecClient { return &ExecClient{Path: path} }

// ExecutablePath returns the configured adb executable for diagnostics.
func (c *ExecClient) ExecutablePath() string { return c.Path }

func (c *ExecClient) command(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, c.Path, args...)
}

func (c *ExecClient) run(ctx context.Context, args ...string) ([]byte, error) {
	cmd := c.command(ctx, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("adb %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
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
	var devices []Device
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
		d := Device{Serial: fields[0], State: fields[1], ConnectionType: "usb"}
		if strings.Contains(d.Serial, ":") {
			d.ConnectionType = "tcp"
		}
		for _, field := range fields[2:] {
			kv := strings.SplitN(field, ":", 2)
			if len(kv) != 2 {
				continue
			}
			switch kv[0] {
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
	cmdArgs := []string{"-s", serial, "shell"}
	cmdArgs = append(cmdArgs, args...)
	return c.run(ctx, cmdArgs...)
}

func (c *ExecClient) Push(ctx context.Context, serial, local, remote string) error {
	if serial == "" {
		return errors.New("ADB serial is required")
	}
	_, err := c.run(ctx, "-s", serial, "push", local, remote)
	return err
}

func (c *ExecClient) Forward(ctx context.Context, serial, remote string) (string, error) {
	out, err := c.run(ctx, "-s", serial, "forward", "tcp:0", remote)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func (c *ExecClient) RemoveForward(ctx context.Context, serial, local string) error {
	_, err := c.run(ctx, "-s", serial, "forward", "--remove", local)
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
