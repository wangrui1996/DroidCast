package security

import (
	"net/http"
	"net/url"
	"strings"
)

type OriginPolicy func() (enabled bool, allowed []string)

func CheckOrigin(r *http.Request, enabled bool, allowedOrigins []string) bool {
	if !enabled {
		return true
	}
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	for _, candidate := range allowedOrigins {
		if strings.EqualFold(origin, candidate) {
			return true
		}
	}
	// Empty allowlist means same-origin only, never allow arbitrary origins.
	return strings.EqualFold(u.Host, r.Host)
}
