package security

import (
	"net/http"
	"net/url"
	"strings"
)

// CheckOrigin validates a browser Origin header. When enabled is false,
// Origin validation is explicitly bypassed. When allowedOrigin is configured,
// the Origin must match it exactly; otherwise same-origin host validation is used.
func CheckOrigin(r *http.Request, enabled bool, allowedOrigin string) bool {
	if !enabled {
		return true
	}

	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}

	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.User != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return false
	}

	if allowedOrigin != "" {
		return strings.EqualFold(origin, allowedOrigin)
	}
	return strings.EqualFold(u.Host, r.Host)
}
