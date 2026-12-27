package config

import (
	"fmt"
	"os"
	"strings"
	"time"
)

type Config struct {
	Addr                  string
	DatabasePath          string
	AdminToken            string
	ADBPath               string
	DeviceSerial          string
	DeviceMode            string
	DeviceMonitorInterval time.Duration
	ScrcpyVersion         string
	ScrcpyServerPath      string
}

func Load() (Config, error) {
	addr := strings.TrimSpace(os.Getenv("LISTEN_ADDR"))
	if addr == "" {
		addr = ":8080"
	}
	dbPath := strings.TrimSpace(os.Getenv("DATABASE_PATH"))
	if dbPath == "" {
		dbPath = "/data/droidcast.db"
	}
	adbPath := strings.TrimSpace(os.Getenv("ADB_PATH"))
	if adbPath == "" {
		adbPath = "adb"
	}
	scrcpyVersion := strings.TrimSpace(os.Getenv("SCRCPY_VERSION"))
	if scrcpyVersion == "" {
		return Config{}, fmt.Errorf("SCRCPY_VERSION is required")
	}
	scrcpyServerPath := strings.TrimSpace(os.Getenv("SCRCPY_SERVER_PATH"))
	if scrcpyServerPath == "" {
		return Config{}, fmt.Errorf("SCRCPY_SERVER_PATH is required")
	}
	adminToken := strings.TrimSpace(os.Getenv("ADMIN_TOKEN"))
	if adminToken == "" {
		return Config{}, fmt.Errorf("ADMIN_TOKEN is required")
	}
	mode := "auto"
	interval := 2 * time.Second
	return Config{Addr: addr, DatabasePath: dbPath, AdminToken: adminToken, ADBPath: adbPath,
		DeviceSerial: "", DeviceMode: mode, DeviceMonitorInterval: interval,
		ScrcpyVersion: scrcpyVersion, ScrcpyServerPath: scrcpyServerPath}, nil
}
