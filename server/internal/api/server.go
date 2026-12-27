package api

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	"remote-control/server/internal/accounts"
	"remote-control/server/internal/adb"
	"remote-control/server/internal/adbkeys"
	"remote-control/server/internal/auth"
	"remote-control/server/internal/config"
	"remote-control/server/internal/device"
	"remote-control/server/internal/deviceunlock"
	"remote-control/server/internal/mail"
	"remote-control/server/internal/settings"
	"remote-control/server/internal/transport"
	"remote-control/server/internal/videoquality"
)

type Server struct {
	adbKeys       *adbkeys.Manager
	restartADB    func(context.Context) error
	cfg           config.Config
	transport     transport.Server
	deviceManager device.HTTPManager
	settings      *settings.Manager
	sessions      *auth.Manager
	adminToken    string
	accounts      *accounts.Store
	mailMu        sync.Mutex
	lastMail      map[string]time.Time

	projectionMu         sync.Mutex
	projectionAdmissions int
	projectionDeadline   time.Time
	projectionGeneration uint64
}

func New(cfg config.Config, t transport.Server, manager device.HTTPManager, runtimeSettings *settings.Manager, accountStore *accounts.Store) *Server {
	return &Server{
		cfg: cfg, transport: t, deviceManager: manager, settings: runtimeSettings,
		sessions: auth.NewManager(), adminToken: cfg.AdminToken, accounts: accountStore, lastMail: make(map[string]time.Time),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth/login", s.handleLogin)
	mux.HandleFunc("/api/auth/options", s.handleAuthOptions)
	mux.HandleFunc("/api/auth/register", s.handleRegister)
	mux.HandleFunc("/api/auth/verify-email", s.handleVerifyEmail)
	mux.HandleFunc("/api/auth/password/send-code", s.requireSession(http.HandlerFunc(s.handlePasswordSendCode)).ServeHTTP)
	mux.HandleFunc("/api/auth/password/change", s.requireSession(http.HandlerFunc(s.handlePasswordChange)).ServeHTTP)
	mux.HandleFunc("/api/auth/me", s.handleMe)
	mux.HandleFunc("/api/auth/logout", s.handleLogout)
	protected := http.NewServeMux()
	protected.HandleFunc("/api/config", s.handleConfig)
	protected.HandleFunc("/api/devices", s.handleUserDevices)
	protected.HandleFunc("/api/me/default-device", s.handleDefaultDevice)
	protected.HandleFunc("/api/me/device-quality", s.handleUserDeviceQuality)
	protected.HandleFunc("/api/device", s.handleDeviceStatus)
	protected.HandleFunc("/api/device/connect", s.handleDeviceConnect)
	protected.HandleFunc("/api/device/disconnect", s.handleDeviceDisconnect)
	admin := http.NewServeMux()
	admin.HandleFunc("/api/admin/adb/keys", s.handleADBKeys)
	admin.HandleFunc("/api/admin/adb/keys/", s.handleADBKeyResource)
	admin.HandleFunc("/api/admin/settings", s.handleAdminSettings)
	admin.HandleFunc("/api/admin/settings/email/test", s.handleAdminEmailTest)
	admin.HandleFunc("/api/admin/devices", s.handleAdminDevices)
	admin.HandleFunc("/api/admin/unlock-strategies", s.handleAdminUnlockStrategies)
	admin.HandleFunc("/api/admin/devices/scan", s.handleAdminDeviceScan)
	admin.HandleFunc("/api/admin/devices/tcp/enable", s.handleAdminEnableTCP)
	admin.HandleFunc("/api/admin/devices/", s.handleAdminDeviceResource)
	admin.HandleFunc("/api/admin/users", s.handleAdminUsers)
	admin.HandleFunc("/api/admin/users/", s.handleAdminUserDevices)
	mux.Handle("/api/admin/", s.requireAdmin(admin))
	if s.transport != nil {
		transportMux := http.NewServeMux()
		s.transport.Mount(transportMux)
		mux.Handle("/ws", s.projectionTransport(s.requireDeviceAccess(s.requireSession(transportMux))))
		mux.Handle("/api/webrtc/", s.projectionTransport(s.requireDeviceAccess(s.requireSession(transportMux))))
	}
	mux.Handle("/api/", s.requireSession(protected))
	mux.Handle("/", http.FileServer(http.Dir("./web/dist")))
	return securityHeaders(mux)
}

func (s *Server) handleAuthOptions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	cfg := s.settings.Get()
	writeJSON(w, 200, map[string]bool{"registrationEnabled": cfg.RegistrationEnabled, "emailVerificationRequired": cfg.RegistrationEmailVerification})
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	cfg := s.settings.Get()
	if !cfg.RegistrationEnabled {
		writeJSON(w, 403, map[string]string{"error": "当前未开放自主注册"})
		return
	}
	var req struct {
		Email    string `json:"email"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return
	}
	if len(req.Password) < 8 {
		writeJSON(w, 400, map[string]string{"error": "密码至少需要 8 个字符"})
		return
	}
	if cfg.RegistrationEmailVerification {
		if err := s.accounts.CreatePendingUser(r.Context(), req.Email, req.Username, req.Password); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if err := s.issueEmailCode(r.Context(), req.Email, "registration", "DroidCast 邮箱验证码"); err != nil {
			_ = s.accounts.DeletePendingUser(r.Context(), req.Email)
			writeJSON(w, 503, map[string]string{"error": "发送验证邮件失败: " + err.Error()})
			return
		}
		writeJSON(w, 202, map[string]any{"verificationRequired": true, "email": strings.TrimSpace(req.Email)})
		return
	}
	u, err := s.accounts.CreateUser(r.Context(), req.Email, req.Username, req.Password)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 201, map[string]any{"created": true, "username": u.Username})
}

func (s *Server) handleVerifyEmail(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return
	}
	ok, err := s.verifyEmailCode(r.Context(), req.Email, "registration", req.Code)
	if err != nil || !ok {
		writeJSON(w, 400, map[string]string{"error": "验证码无效或已过期"})
		return
	}
	if err := s.accounts.ActivateVerifiedEmail(r.Context(), req.Email); err != nil {
		writeJSON(w, 400, map[string]string{"error": "账号不存在或已失效"})
		return
	}
	writeJSON(w, 200, map[string]bool{"verified": true})
}

func (s *Server) handlePasswordSendCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	sess, _ := sessionFromRequest(r)
	if sess.Role != "user" {
		writeJSON(w, 403, map[string]string{"error": "管理员账号不使用邮箱验证"})
		return
	}
	if !s.settings.Get().RegistrationEmailVerification {
		writeJSON(w, 409, map[string]string{"error": "当前未启用邮箱验证"})
		return
	}
	id, _ := strconv.ParseInt(sess.UserID, 10, 64)
	email, err := s.accounts.UserEmail(r.Context(), id)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": "用户邮箱不可用"})
		return
	}
	if err := s.issueEmailCode(r.Context(), email, "password_change", "DroidCast 密码修改验证码"); err != nil {
		writeJSON(w, 503, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]bool{"sent": true})
}

func (s *Server) handlePasswordChange(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	sess, _ := sessionFromRequest(r)
	if sess.Role != "user" {
		writeJSON(w, 403, map[string]string{"error": "管理员密码通过 ADMIN_TOKEN 管理"})
		return
	}
	var req struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
		Code            string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return
	}
	if len(req.NewPassword) < 8 {
		writeJSON(w, 400, map[string]string{"error": "新密码至少需要 8 个字符"})
		return
	}
	id, _ := strconv.ParseInt(sess.UserID, 10, 64)
	if !s.accounts.CheckPassword(r.Context(), id, req.CurrentPassword) {
		writeJSON(w, 400, map[string]string{"error": "当前密码错误"})
		return
	}
	cfg := s.settings.Get()
	if cfg.RegistrationEmailVerification {
		email, err := s.accounts.UserEmail(r.Context(), id)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": "用户邮箱不可用"})
			return
		}
		ok, err := s.verifyEmailCode(r.Context(), email, "password_change", req.Code)
		if err != nil || !ok {
			writeJSON(w, 400, map[string]string{"error": "请先完成邮箱验证码验证"})
			return
		}
	}
	if err := s.accounts.SetPassword(r.Context(), id, req.NewPassword); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]bool{"success": true})
}

func (s *Server) issueEmailCode(ctx context.Context, email, purpose, subject string) error {
	email = strings.TrimSpace(strings.ToLower(email))
	key := purpose + ":" + email
	s.mailMu.Lock()
	now := time.Now()
	if last, ok := s.lastMail[key]; ok && now.Sub(last) < time.Minute {
		s.mailMu.Unlock()
		return fmt.Errorf("验证码发送过于频繁，请稍后再试")
	}
	s.lastMail[key] = now
	if len(s.lastMail) > 2048 {
		for existing, sentAt := range s.lastMail {
			if now.Sub(sentAt) > time.Hour {
				delete(s.lastMail, existing)
			}
		}
	}
	s.mailMu.Unlock()
	var raw [4]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	number := (uint32(raw[0])<<16 | uint32(raw[1])<<8 | uint32(raw[2])) % 1000000
	code := fmt.Sprintf("%06d", number)
	codeHash, err := bcrypt.GenerateFromPassword([]byte(code), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if err := s.accounts.SaveEmailCode(ctx, email, purpose, string(codeHash), time.Now().Add(30*time.Minute)); err != nil {
		return err
	}
	cfg := s.settings.Get()
	body := "你的 DroidCast 验证码是：" + code + "\n有效期为 30 分钟，请勿向他人透露。"
	if err := mail.Send(cfg, email, subject, body); err != nil {
		return err
	}
	return nil
}

func (s *Server) verifyEmailCode(ctx context.Context, email, purpose, code string) (bool, error) {
	email = strings.TrimSpace(strings.ToLower(email))
	code = strings.TrimSpace(code)
	return s.accounts.VerifyEmailCode(ctx, email, purpose, code)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Account  string `json:"account"`
		Password string `json:"password"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid login request", http.StatusBadRequest)
		return
	}
	var token string
	var session auth.Session
	var err error
	if req.Account == "admin" {
		if !constantTimeEqual(req.Password, s.adminToken) {
			http.Error(w, "用户名或密码错误", http.StatusUnauthorized)
			return
		}
		token, session, err = s.sessions.CreateWithID("admin", "admin", "admin")
	} else {
		if s.accounts == nil {
			http.Error(w, "用户服务不可用", http.StatusInternalServerError)
			return
		}
		u, authErr := s.accounts.Authenticate(r.Context(), req.Account, req.Password)
		if authErr != nil {
			http.Error(w, "用户名或密码错误", http.StatusUnauthorized)
			return
		}
		token, session, err = s.sessions.CreateWithID(fmt.Sprint(u.ID), u.Username, "user")
	}
	if err != nil {
		http.Error(w, "create session failed", http.StatusInternalServerError)
		return
	}
	auth.SetCookie(w, token)
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":   true,
		"username":        session.Username,
		"role":            session.Role,
		"expiresAt":       session.ExpiresAt,
		"defaultDeviceId": s.defaultDeviceForSession(r, session),
	})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	session, ok := s.sessions.Get(auth.TokenFromRequest(r))
	if !ok {
		auth.ClearCookie(w)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated":   true,
		"username":        session.Username,
		"role":            session.Role,
		"expiresAt":       session.ExpiresAt,
		"defaultDeviceId": s.defaultDeviceForSession(r, session),
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.sessions.Revoke(auth.TokenFromRequest(r))
	auth.ClearCookie(w)
	writeJSON(w, http.StatusOK, map[string]bool{"success": true})
}

func (s *Server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, ok := s.sessions.Get(auth.TokenFromRequest(r))
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			return
		}
		ctx := context.WithValue(r.Context(), sessionContextKey{}, session)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

type sessionContextKey struct{}

func sessionFromRequest(r *http.Request) (auth.Session, bool) {
	v, ok := r.Context().Value(sessionContextKey{}).(auth.Session)
	return v, ok
}
func (s *Server) requireAdmin(next http.Handler) http.Handler {
	return s.requireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, _ := sessionFromRequest(r)
		if sess.Role != "admin" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "admin required"})
			return
		}
		next.ServeHTTP(w, r)
	}))
}
func (s *Server) defaultDeviceForSession(r *http.Request, sess auth.Session) string {
	if sess.Role != "user" || s.accounts == nil {
		return ""
	}
	id, _ := strconv.ParseInt(sess.UserID, 10, 64)
	var result string
	_ = s.accountsDefault(r.Context(), id, &result)
	return result
}
func (s *Server) accountsDefault(ctx context.Context, id int64, out *string) error {
	return s.accounts.DefaultDevice(ctx, id, out)
}

// verifiedDevice returns only current physical identities. A diagnostic
// endpoint is never a grant target, even if an old DB row matches it.
func verifiedDevice(devices []adb.Device, id string) bool {
	for _, d := range devices {
		if d.Serial == id && d.IdentityVerified {
			return true
		}
	}
	return false
}

func connectableDevice(devices []adb.Device, id string) bool {
	for _, d := range devices {
		if d.Serial == id && d.IdentityVerified && d.State == "device" {
			return true
		}
	}
	return false
}

func (s *Server) requireDeviceAccess(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := auth.TokenFromRequest(r)
		sess, ok := s.sessions.Get(token)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "authentication required"})
			return
		}
		snap := s.deviceManager.Status()
		if sess.Role != "admin" {
			id, _ := strconv.ParseInt(sess.UserID, 10, 64)
			if snap.DeviceID == "" || !connectableDevice(snap.Devices, snap.DeviceID) || !s.accounts.HasDevice(r.Context(), id, snap.DeviceID) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "device access denied"})
				return
			}
			if snap.ScrcpyRunning {
				quality, err := s.accounts.GetDeviceVideoQuality(r.Context(), id, snap.DeviceID)
				if err != nil {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "读取设备画质权限失败"})
					return
				}
				if provider, ok := s.deviceManager.(interface{ ActiveQuality() string }); ok {
					if active := provider.ActiveQuality(); active != "" && videoquality.Rank(active) > videoquality.Rank(quality.MaxQuality) {
						writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前设备视频画质超过你的权限上限"})
						return
					}
				}
			}
		}
		// Do not trust a device ID from the browser. Re-check grants when the
		// control message arrives, including after a long-lived WebRTC offer.
		deviceID, generation := snap.DeviceID, snap.CaptureGeneration
		ctx := device.WithUnlockAccess(r.Context(), func(c context.Context, id string) bool {
			current, valid := s.sessions.Get(token)
			if !valid || id == "" || id != deviceID {
				return false
			}
			active := s.deviceManager.Status()
			if active.DeviceID != id || active.CaptureGeneration != generation || active.Status != device.StateReady || !active.ScrcpyRunning {
				return false
			}
			if current.Role == "admin" {
				return true
			}
			user, err := strconv.ParseInt(current.UserID, 10, 64)
			return err == nil && s.accounts.HasDevice(c, user, id)
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
func (s *Server) handleUserDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sess, _ := sessionFromRequest(r)
	snap := s.deviceManager.Status()
	var list []adb.Device
	if sess.Role == "admin" {
		list = snap.Devices
	} else {
		id, _ := strconv.ParseInt(sess.UserID, 10, 64)
		var err error
		list, err = s.authorizedDevices(r.Context(), id, snap.Devices)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取设备授权失败"})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": list, "defaultDeviceId": s.defaultDeviceForSession(r, sess)})
}

func (s *Server) authorizedDevices(ctx context.Context, userID int64, detected []adb.Device) ([]adb.Device, error) {
	ids, err := s.accounts.DevicesForUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	bySerial := make(map[string]adb.Device, len(detected))
	for _, d := range detected {
		if d.IdentityVerified {
			bySerial[d.Serial] = d
		}
	}
	result := make([]adb.Device, 0, len(ids))
	for _, id := range ids {
		if strings.Contains(id, ":") {
			continue
		}
		if d, ok := bySerial[id]; ok {
			result = append(result, d)
		} else {
			result = append(result, adb.Device{Serial: id, State: "offline"})
		}
	}
	return result, nil
}

func (s *Server) handleDefaultDevice(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		http.Error(w, "method not allowed", 405)
		return
	}
	sess, _ := sessionFromRequest(r)
	if sess.Role != "user" {
		writeJSON(w, 403, map[string]string{"error": "普通用户才能设置个人默认设备"})
		return
	}
	var req struct {
		DeviceID string `json:"deviceId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return
	}
	id, _ := strconv.ParseInt(sess.UserID, 10, 64)
	if err := s.accounts.SetDefaultDevice(r.Context(), id, req.DeviceID); err != nil {
		writeJSON(w, 403, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"defaultDeviceId": req.DeviceID})
}
func (s *Server) handleUserDeviceQuality(w http.ResponseWriter, r *http.Request) {
	sess, _ := sessionFromRequest(r)
	if sess.Role != "user" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅普通用户可以设置个人画质偏好"})
		return
	}
	id, _ := strconv.ParseInt(sess.UserID, 10, 64)
	switch r.Method {
	case http.MethodGet:
		deviceID := strings.TrimSpace(r.URL.Query().Get("deviceId"))
		if deviceID == "" {
			writeJSON(w, 400, map[string]string{"error": "deviceId is required"})
			return
		}
		result, err := s.accounts.GetDeviceVideoQuality(r.Context(), id, deviceID)
		if err != nil {
			writeJSON(w, 403, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, result)
	case http.MethodPut:
		var req struct {
			DeviceID         string `json:"deviceId"`
			PreferredQuality string `json:"preferredQuality"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid request"})
			return
		}
		if req.PreferredQuality != "" && videoquality.Validate(req.PreferredQuality) != nil {
			writeJSON(w, 400, map[string]string{"error": "无效的画质选项"})
			return
		}
		current, err := s.accounts.GetDeviceVideoQuality(r.Context(), id, req.DeviceID)
		if err != nil {
			writeJSON(w, 403, map[string]string{"error": err.Error()})
			return
		}
		if req.PreferredQuality != "" && videoquality.Rank(req.PreferredQuality) > videoquality.Rank(current.MaxQuality) {
			writeJSON(w, 400, map[string]string{"error": "所选画质超过管理员设置的最高画质"})
			return
		}
		if err := s.accounts.SetDeviceVideoPreference(r.Context(), id, req.DeviceID, req.PreferredQuality); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "preferredQuality": req.PreferredQuality})
	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) unlockEnabled(ctx context.Context, snap device.Snapshot) bool {
	if snap.DeviceID == "" || !snap.ScrcpyRunning || snap.Status != device.StateReady {
		return false
	}
	policy, err := s.accounts.UnlockPolicy(ctx, snap.DeviceID)
	return err == nil && policy.Enabled
}

func (s *Server) handleDeviceStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	sess, _ := sessionFromRequest(r)
	snap := s.deviceManager.Status()
	if sess.Role != "admin" {
		id, _ := strconv.ParseInt(sess.UserID, 10, 64)
		if snap.DeviceID != "" && !s.accounts.HasDevice(r.Context(), id, snap.DeviceID) {
			snap.Unlock = nil
			snap.UnlockEnabled = false
			snap.Serial = ""
			snap.DeviceID = ""
			snap.Connected = false
			snap.ScrcpyRunning = false
			snap.AudioAvailable = false
			snap.Status = device.StateDisconnected
		}
		var err error
		snap.Devices, err = s.authorizedDevices(r.Context(), id, snap.Devices)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取设备授权失败"})
			return
		}
	}
	snap.UnlockEnabled = s.unlockEnabled(r.Context(), snap)
	writeJSON(w, http.StatusOK, snap)
}

func (s *Server) handleDeviceConnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		Serial string `json:"serial"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return
	}
	req.Serial = strings.TrimSpace(req.Serial)
	if !connectableDevice(s.deviceManager.Status().Devices, req.Serial) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "设备不存在或设备身份尚未验证"})
		return
	}
	sess, _ := sessionFromRequest(r)
	qualityID := s.settings.Get().DefaultVideoQuality
	maxQuality := "original"
	if sess.Role != "admin" {
		id, _ := strconv.ParseInt(sess.UserID, 10, 64)
		if !s.accounts.HasDevice(r.Context(), id, req.Serial) {
			writeJSON(w, 403, map[string]string{"error": "device access denied"})
			return
		}
		quality, err := s.accounts.GetDeviceVideoQuality(r.Context(), id, req.Serial)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取用户画质配置失败"})
			return
		}
		maxQuality = quality.MaxQuality
		if quality.PreferredQuality != "" {
			qualityID = quality.PreferredQuality
		}
	}
	if _, err := videoquality.Normalize(qualityID); err != nil {
		qualityID = videoquality.Default().ID
	}
	if _, err := videoquality.Normalize(maxQuality); err != nil {
		maxQuality = "1080p"
	}

	// A running Scrcpy session is shared by all viewers. Never restart it just
	// because another user joins; first enforce that the new viewer is allowed
	// to see the already-running quality.
	s.projectionMu.Lock()
	defer s.projectionMu.Unlock()
	current := s.deviceManager.Status()
	viewers := s.projectionViewers()
	hasOtherViewers := viewers > 0 || s.projectionAdmissions > 0
	allowReconfigure := false
	if current.Connected && current.DeviceID == req.Serial && current.ScrcpyRunning {
		// Existing viewers and in-flight joiners keep the current profile.
		if hasOtherViewers || !allowReconfigure {
			if qualityProvider, ok := s.deviceManager.(interface{ ActiveQuality() string }); ok {
				active := qualityProvider.ActiveQuality()
				if active != "" && videoquality.Rank(active) > videoquality.Rank(maxQuality) {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前设备画质超过你的权限上限，暂时无法加入该视频会话"})
					return
				}
				if active != "" {
					qualityID = active
				}
			}
		}
	}
	if videoquality.Rank(qualityID) > videoquality.Rank(maxQuality) {
		qualityID, _ = videoquality.Min(qualityID, maxQuality)
	}
	if current.Connected && current.DeviceID != req.Serial {
		if hasOtherViewers {
			writeJSON(w, 409, map[string]string{"error": "another device session is active"})
			return
		}
		if err := s.stopProjection(r.Context()); err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
	}
	var connectErr error
	if connector, ok := s.deviceManager.(interface {
		ConnectWithQualityMode(context.Context, string, string, bool) error
	}); ok {
		connectErr = connector.ConnectWithQualityMode(r.Context(), req.Serial, qualityID, allowReconfigure)
	} else if connector, ok := s.deviceManager.(interface {
		ConnectWithQuality(context.Context, string, string) error
	}); ok {
		connectErr = connector.ConnectWithQuality(r.Context(), req.Serial, qualityID)
	} else {
		connectErr = s.deviceManager.Connect(r.Context(), req.Serial)
	}
	if connectErr != nil {
		writeJSON(w, 409, map[string]string{"error": connectErr.Error()})
		return
	}
	if qualityProvider, ok := s.deviceManager.(interface{ ActiveQuality() string }); ok {
		if active := qualityProvider.ActiveQuality(); active != "" {
			qualityID = active
			if videoquality.Rank(active) > videoquality.Rank(maxQuality) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "当前共享视频流超过你的画质权限上限"})
				return
			}
		}
	}
	s.projectionDeadline = time.Now().Add(projectionJoinTimeout)
	snap := s.deviceManager.Status()
	writeJSON(w, 200, map[string]any{"unlockEnabled": s.unlockEnabled(r.Context(), snap), "status": snap.Status, "connected": snap.Connected, "serial": snap.Serial, "deviceId": snap.DeviceID, "scrcpyRunning": snap.ScrcpyRunning, "audioAvailable": snap.AudioAvailable, "devices": snap.Devices, "activeQuality": qualityID})
}

func (s *Server) handleDeviceDisconnect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	sess, _ := sessionFromRequest(r)
	if sess.Role != "admin" {
		id, _ := strconv.ParseInt(sess.UserID, 10, 64)
		snap := s.deviceManager.Status()
		if snap.DeviceID == "" || !s.accounts.HasDevice(r.Context(), id, snap.DeviceID) {
			writeJSON(w, 403, map[string]string{"error": "device access denied"})
			return
		}
	}
	// Transport closure owns subscription removal; this endpoint must not stop other viewers.
	s.projectionMu.Lock()
	if s.projectionViewers() == 0 && s.projectionAdmissions == 0 {
		s.projectionDeadline = time.Now().Add(projectionIdleGrace)
	}
	s.projectionMu.Unlock()
	writeJSON(w, 200, s.deviceManager.Status())
}
func (s *Server) handleAdminDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	s.writeAdminDevices(w, r)
}

// handleAdminDeviceSecurity manages per-device PIN settings. PIN values are
// accepted only on write requests and are never returned in responses.
func (s *Server) handleAdminUnlockStrategies(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"strategies": deviceunlock.AvailableStrategies()})
}

func (s *Server) handleAdminDeviceSecurity(w http.ResponseWriter, r *http.Request, deviceID string, parts []string) {
	w.Header().Set("Cache-Control", "no-store")

	// PINs are bound to verified physical Android identities, not transient
	// USB/TCP ADB endpoint names.
	knownDevice := verifiedDevice(s.deviceManager.Status().Devices, deviceID)
	if !knownDevice {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "设备不存在或设备身份尚未验证"})
		return
	}

	if len(parts) == 2 && r.Method == http.MethodGet {
		status, err := s.accounts.GetDeviceSecurityStatus(r.Context(), deviceID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "读取设备安全配置失败"})
			return
		}
		writeJSON(w, http.StatusOK, status)
		return
	}

	if len(parts) != 3 {
		http.NotFound(w, r)
		return
	}

	changed := func() {
		if notifier, ok := s.deviceManager.(interface{ UnlockChanged(string) }); ok {
			notifier.UnlockChanged(deviceID)
		}
	}
	switch {
	case parts[2] == "resume" && r.Method == http.MethodPost:
		snap := s.deviceManager.Status()
		if snap.DeviceID == deviceID && snap.Unlock != nil && (snap.Unlock.Status == deviceunlock.Preparing || snap.Unlock.Status == deviceunlock.Entering || snap.Unlock.Status == deviceunlock.Verifying) {
			writeJSON(w, 409, map[string]string{"error": "设备正在解锁，请等待结果"})
			return
		}
		var req struct {
			Confirm bool `json:"confirm"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&req) != nil || !req.Confirm {
			writeJSON(w, 400, map[string]string{"error": "请先确认恢复一键解锁"})
			return
		}
		if err := s.accounts.ResumeUnlock(r.Context(), deviceID); err != nil {
			writeJSON(w, 409, map[string]string{"error": "请刷新设备状态并检查 PIN 配置"})
			return
		}
		changed()
		writeJSON(w, 200, map[string]bool{"success": true})
	case parts[2] == "pin" && r.Method == http.MethodPut:
		var req struct {
			PIN string `json:"pin"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "PIN 请求格式无效"})
			return
		}
		if err := s.accounts.SetDevicePIN(r.Context(), deviceID, req.PIN); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		changed()
		writeJSON(w, http.StatusOK, map[string]bool{"success": true, "pinConfigured": true})

	case parts[2] == "pin" && r.Method == http.MethodDelete:
		if err := s.accounts.ClearDevicePIN(r.Context(), deviceID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "清除设备 PIN 失败"})
			return
		}
		changed()
		writeJSON(w, http.StatusOK, map[string]bool{"success": true, "pinConfigured": false, "autoUnlock": false})

	case parts[2] == "strategy" && r.Method == http.MethodPut:
		var req struct {
			StrategyID string `json:"strategyId"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil || !deviceunlock.IsKnownStrategy(req.StrategyID) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的解锁策略"})
			return
		}
		if err := s.accounts.SetDeviceUnlockStrategy(r.Context(), deviceID, req.StrategyID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "保存设备解锁策略失败"})
			return
		}
		changed()
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "strategyId": req.StrategyID})

	case parts[2] == "auto-unlock" && r.Method == http.MethodPut:
		var req struct {
			Enabled *bool `json:"enabled"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&req); err != nil || req.Enabled == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "enabled is required"})
			return
		}
		if err := s.accounts.SetDeviceAutoUnlock(r.Context(), deviceID, *req.Enabled); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请先设置设备 PIN"})
			} else {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "更新一键解锁配置失败"})
			}
			return
		}
		changed()
		writeJSON(w, http.StatusOK, map[string]bool{"success": true, "autoUnlock": *req.Enabled})

	default:
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (s *Server) handleAdminDeviceScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	scanner, ok := s.deviceManager.(interface{ Scan(context.Context) error })
	if !ok {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "device scan is not supported"})
		return
	}
	if err := scanner.Scan(r.Context()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	if discovery, ok := s.deviceManager.(interface{ RequestNetworkDiscovery() }); ok {
		discovery.RequestNetworkDiscovery()
	}
	s.writeAdminDevices(w, r)
}

func (s *Server) handleAdminEnableTCP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	var req struct {
		USBSerial string `json:"usbSerial"`
		Port      int    `json:"port"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request"})
		return
	}
	if req.Port == 0 {
		req.Port = 5555
	}
	enabler, ok := s.deviceManager.(interface {
		EnableTCP(context.Context, string, int) (device.WirelessConnection, error)
	})
	if !ok {
		writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "TCP ADB is not supported"})
		return
	}
	connection, err := enabler.EnableTCP(r.Context(), req.USBSerial, req.Port)
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if err := s.accounts.SaveWirelessDevice(r.Context(), accounts.WirelessDevice{
		AndroidSerial: connection.AndroidSerial,
		USBSerial:     connection.USBSerial,
		IPAddress:     connection.IPAddress,
		TCPSerial:     connection.TCPSerial,
		Port:          connection.Port,
	}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{
			"error": "TCP ADB 已启用，但保存自动重连配置失败: " + err.Error(),
		})
		return
	}
	if targetAdder, ok := s.deviceManager.(interface {
		AddReconnectTarget(device.WirelessConnection)
	}); ok {
		targetAdder.AddReconnectTarget(connection)
	}

	writeJSON(w, http.StatusOK, connection)
}

func (s *Server) handleAdminUsers(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		users, err := s.accounts.ListUsers(r.Context())
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, users)
	case http.MethodPost:
		var req struct {
			Email    string `json:"email"`
			Username string `json:"username"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
			writeJSON(w, 400, map[string]string{"error": "invalid request"})
			return
		}
		u, err := s.accounts.CreateUser(r.Context(), req.Email, req.Username, req.Password)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 201, u)
	default:
		http.Error(w, "method not allowed", 405)
	}
}
func (s *Server) handleAdminUserDevices(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/admin/users/"), "/"), "/")
	if r.Method != http.MethodPut && !(len(parts) == 4 && r.Method == http.MethodGet) {
		http.Error(w, "method not allowed", 405)
		return
	}
	if len(parts) != 2 && len(parts) != 4 {
		http.NotFound(w, r)
		return
	}
	id, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid user id", 400)
		return
	}
	if len(parts) == 4 {
		if parts[1] != "devices" || parts[3] != "quality" {
			http.NotFound(w, r)
			return
		}
		deviceID := strings.TrimSpace(parts[2])
		if r.Method == http.MethodGet {
			value, err := s.accounts.GetDeviceVideoQuality(r.Context(), id, deviceID)
			if err != nil {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]string{"maxQuality": value.MaxQuality})
			return
		}
		if r.Method != http.MethodPut {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		var req struct {
			MaxQuality string `json:"maxQuality"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil || videoquality.Validate(req.MaxQuality) != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "无效的最高画质"})
			return
		}
		if err := s.accounts.SetDeviceVideoQualityLimit(r.Context(), id, deviceID, req.MaxQuality); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "maxQuality": req.MaxQuality})
		return
	}
	if parts[1] == "status" {
		var req struct {
			Active *bool `json:"active"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || req.Active == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "active is required"})
			return
		}
		if err := s.accounts.SetUserActive(r.Context(), id, *req.Active); err != nil {
			if err == sql.ErrNoRows {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "用户不存在"})
			} else {
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			}
			return
		}
		if !*req.Active {
			s.sessions.RevokeUser(strconv.FormatInt(id, 10))
		}
		writeJSON(w, http.StatusOK, map[string]bool{"success": true, "active": *req.Active})
		return
	}
	if parts[1] != "devices" {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Devices []string `json:"devices"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&req); err != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	available := map[string]bool{}
	for _, d := range s.deviceManager.Status().Devices {
		if d.IdentityVerified {
			available[d.Serial] = true
		}
	}
	for _, d := range req.Devices {
		if !available[d] {
			writeJSON(w, 400, map[string]string{"error": "设备不存在或未被 ADB 检测到：" + d})
			return
		}
	}
	if err := s.accounts.SetDevices(r.Context(), id, req.Devices); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]bool{"success": true})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	v := s.settings.Get()
	writeJSON(w, http.StatusOK, map[string]any{
		"transport": v.VideoTransport, "videoCodec": "h264", "defaultVideoQuality": v.DefaultVideoQuality,
		"controlEnabled": true, "deviceEnabled": s.deviceManager != nil,
	})
}

func (s *Server) handleAdminSettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, publicSettings(s.settings.Get()))
	case http.MethodPut:
		var next settings.Settings
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&next); err != nil {
			http.Error(w, "invalid settings payload", http.StatusBadRequest)
			return
		}
		current := s.settings.Get()
		if next.SMTPPassword == "" {
			next.SMTPPassword = current.SMTPPassword
		}
		if err := s.settings.Update(r.Context(), next); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, publicSettings(s.settings.Get()))
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func publicSettings(v settings.Settings) map[string]any {
	return map[string]any{
		"networkScanCIDR": v.NetworkScanCIDR, "networkScanPort": v.NetworkScanPort,
		"originCheckEnabled": v.OriginCheckEnabled, "allowedOrigins": v.AllowedOrigins, "videoTransport": v.VideoTransport, "defaultVideoQuality": v.DefaultVideoQuality,
		"registrationEnabled": v.RegistrationEnabled, "registrationEmailVerification": v.RegistrationEmailVerification,
		"smtpHost": v.SMTPHost, "smtpTLSServerName": v.SMTPTLSServerName, "smtpPort": v.SMTPPort,
		"smtpUsername": v.SMTPUsername, "smtpFrom": v.SMTPFrom, "smtpPasswordConfigured": v.SMTPPassword != "",
	}
}

func (s *Server) handleAdminEmailTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	var req struct {
		To string `json:"to"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "invalid request"})
		return
	}
	if strings.TrimSpace(req.To) == "" {
		writeJSON(w, 400, map[string]string{"error": "请填写测试收件邮箱"})
		return
	}
	if err := mail.Send(s.settings.Get(), req.To, "DroidCast SMTP 测试邮件", "这是一封 SMTP 配置测试邮件。"); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]bool{"success": true})
}

func constantTimeEqual(a, b string) bool {
	if b == "" || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}
