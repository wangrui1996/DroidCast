package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"remote-control/server/internal/adbkeys"
	"remote-control/server/internal/device"
	"strings"
	"time"
)

func (s *Server) SetADBKeys(m *adbkeys.Manager, restart func(context.Context) error) {
	s.adbKeys = m
	s.restartADB = restart
}
func keyError(w http.ResponseWriter, e error) {
	status := 500
	msg := "ADB 密钥操作失败"
	code := "ADB_KEY_ERROR"
	var dup *adbkeys.DuplicateError
	switch {
	case errors.As(e, &dup):
		writeJSON(w, 409, map[string]string{"code": "ADB_KEY_ALREADY_EXISTS", "error": dup.Error(), "existingName": dup.Name})
		return
	case errors.Is(e, adbkeys.ErrInvalid):
		status = 400
		msg = e.Error()
	case errors.Is(e, adbkeys.ErrNotFound):
		status = 404
		msg = e.Error()
	case errors.Is(e, adbkeys.ErrBuiltin):
		status = 403
		msg = e.Error()
	case errors.Is(e, device.ErrADBInUse):
		status = 409
		msg = e.Error()
		code = "ADB_IN_USE"
	}
	writeJSON(w, status, map[string]string{"code": code, "error": msg})
}
func (s *Server) handleADBKeys(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.adbKeys == nil {
		http.Error(w, "unavailable", 503)
		return
	}
	switch r.Method {
	case http.MethodGet:
		keys, pending, e := s.adbKeys.List(r.Context())
		if e != nil {
			keyError(w, e)
			return
		}
		writeJSON(w, 200, map[string]any{"keys": keys, "pendingApply": pending})
	case http.MethodPost:
		r.Body = http.MaxBytesReader(w, r.Body, 32*1024)
		reader, e := r.MultipartReader()
		if e != nil {
			keyError(w, adbkeys.ErrInvalid)
			return
		}
		var name string
		var data []byte
		seen := map[string]bool{}
		for {
			part, e := reader.NextPart()
			if e == io.EOF {
				break
			}
			if e != nil {
				keyError(w, adbkeys.ErrInvalid)
				return
			}
			field := part.FormName()
			if seen[field] || (field != "name" && field != "file") {
				part.Close()
				keyError(w, adbkeys.ErrInvalid)
				return
			}
			seen[field] = true
			b, e := io.ReadAll(io.LimitReader(part, adbkeys.MaxKeySize+1))
			part.Close()
			if e != nil || len(b) > adbkeys.MaxKeySize {
				keyError(w, adbkeys.ErrInvalid)
				return
			}
			if field == "name" {
				name = string(b)
			} else {
				data = b
			}
		}
		k, e := s.adbKeys.Import(r.Context(), name, data)
		if e != nil {
			keyError(w, e)
			return
		}
		writeJSON(w, 201, map[string]any{"key": k, "pendingApply": true})
	default:
		http.Error(w, "method not allowed", 405)
	}
}
func (s *Server) handleADBKeyResource(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.adbKeys == nil || s.restartADB == nil {
		http.Error(w, "unavailable", 503)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/admin/adb/keys/")
	if id == "apply" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", 405)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if e := s.adbKeys.Apply(ctx, s.restartADB); e != nil {
			keyError(w, e)
			return
		}
		writeJSON(w, 200, map[string]bool{"pendingApply": false})
		return
	}
	if r.Method != http.MethodDelete {
		http.Error(w, "method not allowed", 405)
		return
	}
	if e := s.adbKeys.Delete(r.Context(), id); e != nil {
		keyError(w, e)
		return
	}
	writeJSON(w, 200, map[string]bool{"pendingApply": true})
}
