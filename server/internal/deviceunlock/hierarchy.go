package deviceunlock

import (
	"encoding/xml"
	"io"
	"strings"
)

// Fallback for SystemUI builds without explicit bouncer/mode fields. Inspect
// only structure in memory. Never log, persist or parse the user's text.
func hierarchyPanel(raw string) panel {
	start := strings.Index(raw, "<hierarchy")
	end := strings.Index(raw, "</hierarchy>")
	if start < 0 || end < start {
		return uncertain
	}
	decoder := xml.NewDecoder(strings.NewReader(raw[start : end+len("</hierarchy>")]))
	var lock, pin bool
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return uncertain
		}
		n, ok := token.(xml.StartElement)
		if !ok || n.Name.Local != "node" {
			continue
		}
		var pkg, id string
		var focused, enabled, password bool
		for _, a := range n.Attr {
			switch a.Name.Local {
			case "package":
				pkg = a.Value
			case "resource-id":
				id = a.Value
			case "focused":
				focused = a.Value == "true"
			case "enabled":
				enabled = a.Value == "true"
			case "password":
				password = a.Value == "true"
			}
		}
		if pkg != "com.android.systemui" {
			return uncertain
		}
		switch id {
		case "com.android.systemui:id/keyguard_status_view", "com.android.systemui:id/keyguard_clock_container":
			lock = true
		case "com.android.systemui:id/pinEntry", "com.android.systemui:id/pin_entry":
			if !focused || !enabled || !password || pin {
				return uncertain
			}
			pin = true
		default:
			if focused || password || strings.Contains(strings.ReplaceAll(strings.ToLower(id), "_", ""), "simpin") || strings.Contains(strings.ReplaceAll(strings.ToLower(id), "_", ""), "simpuk") {
				return uncertain
			}
		}
	}
	if pin {
		return ready
	}
	if lock {
		return closed
	}
	return uncertain
}
