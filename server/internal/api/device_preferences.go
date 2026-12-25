package api

import (
	"encoding/json"
	"io"
	"net/http"
	"remote-control/server/internal/adb"
	"strings"
)

type adminDevice struct {
	adb.Device
	Ignored bool `json:"ignored"`
}

func (s *Server) writeAdminDevices(w http.ResponseWriter, r *http.Request) {
	if err := s.syncVerifiedDeviceIDs(r.Context()); err != nil {
		writeJSON(w, 500, map[string]string{"error": "同步设备身份失败"})
		return
	}
	ignored, err := s.accounts.ListIgnoredDevices(r.Context())
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "读取设备展示配置失败"})
		return
	}
	devices := s.deviceManager.Status().Devices
	result := make([]adminDevice, 0, len(devices))
	for _, d := range devices {
		result = append(result, adminDevice{Device: d, Ignored: ignored[d.Serial]})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, result)
}

func (s *Server) handleAdminDeviceResource(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/admin/devices/"), "/"), "/")
	if len(parts) < 2 || len(parts) > 3 {
		http.NotFound(w, r)
		return
	}
	id := strings.TrimSpace(parts[0])
	if id == "" {
		writeJSON(w, 400, map[string]string{"error": "invalid device id"})
		return
	}
	switch parts[1] {
	case "security":
		s.handleAdminDeviceSecurity(w, r, id, parts)
	case "preferences":
		if len(parts) != 2 {
			http.NotFound(w, r)
			return
		}
		s.handleAdminDevicePreferences(w, r, id)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) handleAdminDevicePreferences(w http.ResponseWriter, r *http.Request, id string) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPatch {
		w.Header().Set("Allow", http.MethodPatch)
		writeJSON(w, 405, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		Ignored *bool `json:"ignored"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil || req.Ignored == nil || decoder.Decode(new(any)) != io.EOF {
		writeJSON(w, 400, map[string]string{"error": "ignored 必须为布尔值"})
		return
	}
	if err := s.syncVerifiedDeviceIDs(r.Context()); err != nil {
		writeJSON(w, 500, map[string]string{"error": "同步设备身份失败"})
		return
	}
	known := false
	for _, d := range s.deviceManager.Status().Devices {
		if d.Serial == id {
			known = true
			break
		}
	}
	if !known {
		writeJSON(w, 404, map[string]string{"error": "设备不存在，请刷新设备列表"})
		return
	}
	if err := s.accounts.SetDeviceIgnored(r.Context(), id, *req.Ignored); err != nil {
		writeJSON(w, 500, map[string]string{"error": "保存设备展示配置失败"})
		return
	}
	writeJSON(w, 200, map[string]any{"deviceId": id, "ignored": *req.Ignored})
}
