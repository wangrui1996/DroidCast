package settings

import (
	"errors"
	"net/url"
	"strings"

	"remote-control/server/internal/adb"
	"remote-control/server/internal/videoquality"
)

type Transport string

const (
	WebSocket Transport = "websocket"
	WebRTC    Transport = "webrtc"
)

type Settings struct {
	NetworkScanCIDR               string    `json:"networkScanCIDR"`
	NetworkScanPort               int       `json:"networkScanPort"`
	OriginCheckEnabled            bool      `json:"originCheckEnabled"`
	AllowedOrigins                []string  `json:"allowedOrigins"`
	VideoTransport                Transport `json:"videoTransport"`
	DefaultVideoQuality           string    `json:"defaultVideoQuality"`
	RegistrationEnabled           bool      `json:"registrationEnabled"`
	RegistrationEmailVerification bool      `json:"registrationEmailVerification"`
	SMTPHost                      string    `json:"smtpHost"`
	SMTPTLSServerName             string    `json:"smtpTLSServerName"`
	SMTPPort                      int       `json:"smtpPort"`
	SMTPUsername                  string    `json:"smtpUsername"`
	SMTPPassword                  string    `json:"smtpPassword,omitempty"`
	SMTPFrom                      string    `json:"smtpFrom"`
}

func Default() Settings {
	return Settings{NetworkScanPort: adb.DefaultDiscoveryPort, OriginCheckEnabled: true, AllowedOrigins: []string{}, VideoTransport: WebSocket, RegistrationEnabled: true, RegistrationEmailVerification: true, SMTPPort: 587, DefaultVideoQuality: "720p"}
}

func (s Settings) Validate() error {
	if s.NetworkScanPort < 1 || s.NetworkScanPort > 65535 {
		return errors.New("networkScanPort must be between 1 and 65535")
	}
	if s.NetworkScanCIDR != "" {
		if _, err := adb.DiscoveryPrefix(s.NetworkScanCIDR); err != nil {
			return err
		}
	}
	if s.SMTPPort < 1 || s.SMTPPort > 65535 {
		return errors.New("smtpPort must be between 1 and 65535")
	}
	if err := videoquality.Validate(s.DefaultVideoQuality); err != nil {
		return errors.New("defaultVideoQuality 无效")
	}
	if s.VideoTransport != WebSocket && s.VideoTransport != WebRTC {
		return errors.New("videoTransport must be websocket or webrtc")
	}
	seen := make(map[string]struct{}, len(s.AllowedOrigins))
	for _, raw := range s.AllowedOrigins {
		origin := strings.TrimSpace(raw)
		if origin == "" {
			return errors.New("allowedOrigins contains an empty value")
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("allowedOrigins must contain origins only, e.g. https://example.com")
		}
		key := strings.ToLower(u.Scheme + "://" + u.Host)
		if _, ok := seen[key]; ok {
			return errors.New("allowedOrigins contains duplicates")
		}
		seen[key] = struct{}{}
	}
	return nil
}
