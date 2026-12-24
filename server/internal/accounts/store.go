package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
	_ "modernc.org/sqlite"
)

var ErrInvalidCredentials = errors.New("用户名或密码错误")
var ErrUserExists = errors.New("邮箱或用户名已存在")
var ErrForbiddenDevice = errors.New("没有该设备的访问权限")

type Store struct{ db *sql.DB }

type WirelessDevice struct {
	AndroidSerial string    `json:"androidSerial"`
	USBSerial     string    `json:"usbSerial"`
	IPAddress     string    `json:"ipAddress"`
	TCPSerial     string    `json:"tcpSerial"`
	Port          int       `json:"port"`
	CreatedAt     time.Time `json:"createdAt"`
}

type User struct {
	ID              int64     `json:"id"`
	Email           string    `json:"email"`
	Username        string    `json:"username"`
	Active          bool      `json:"active"`
	DefaultDeviceID string    `json:"defaultDeviceId,omitempty"`
	Devices         []string  `json:"devices"`
	CreatedAt       time.Time `json:"createdAt"`
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	for _, q := range []string{
		`PRAGMA busy_timeout=5000`,
		`PRAGMA foreign_keys=ON`,
		`CREATE TABLE IF NOT EXISTS users (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT NOT NULL COLLATE NOCASE UNIQUE, username TEXT COLLATE NOCASE UNIQUE, password_hash TEXT NOT NULL, active INTEGER NOT NULL DEFAULT 1, email_verified INTEGER NOT NULL DEFAULT 0, default_device_id TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS email_verification_codes (id INTEGER PRIMARY KEY AUTOINCREMENT, email TEXT NOT NULL COLLATE NOCASE, purpose TEXT NOT NULL, code_hash TEXT NOT NULL, expires_at TEXT NOT NULL, used_at TEXT, attempts INTEGER NOT NULL DEFAULT 0, created_at TEXT NOT NULL)`,
		`CREATE INDEX IF NOT EXISTS idx_email_codes_lookup ON email_verification_codes(email, purpose, created_at)`,
		`CREATE TRIGGER IF NOT EXISTS users_identity_unique_insert BEFORE INSERT ON users
			BEGIN
				SELECT CASE WHEN EXISTS (
					SELECT 1 FROM users
					WHERE lower(email)=lower(NEW.email)
					   OR (NEW.username IS NOT NULL AND lower(email)=lower(NEW.username))
					   OR (NEW.username IS NOT NULL AND lower(username)=lower(NEW.email))
					   OR (NEW.username IS NOT NULL AND lower(username)=lower(NEW.username))
				) THEN RAISE(ABORT, 'email or username already exists') END;
			END`,
		`CREATE TABLE IF NOT EXISTS user_devices (user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, device_id TEXT NOT NULL, created_at TEXT NOT NULL, PRIMARY KEY(user_id, device_id))`,
		`CREATE TABLE IF NOT EXISTS user_device_quality_limits (user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, device_id TEXT NOT NULL, max_quality TEXT NOT NULL DEFAULT '1080p', updated_at TEXT NOT NULL, PRIMARY KEY(user_id, device_id))`,
		`CREATE TABLE IF NOT EXISTS user_device_quality_preferences (user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE, device_id TEXT NOT NULL, preferred_quality TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY(user_id, device_id))`,
		`CREATE TABLE IF NOT EXISTS wireless_devices (tcp_serial TEXT PRIMARY KEY, usb_serial TEXT NOT NULL, android_serial TEXT NOT NULL DEFAULT '', ip_address TEXT NOT NULL, port INTEGER NOT NULL, created_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS device_security (device_id TEXT PRIMARY KEY, pin TEXT NOT NULL DEFAULT '', auto_unlock INTEGER NOT NULL DEFAULT 0, unlock_strategy TEXT NOT NULL DEFAULT 'auto', created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`,
	} {
		if _, err = db.Exec(q); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err := ensureWirelessIdentityColumn(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureDeviceUnlockStrategyColumn(db); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureUserEmailSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func ensureUserEmailSchema(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(users)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	hasEmail := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &defaultValue, &pk); err != nil {
			return err
		}
		if name == "email" {
			hasEmail = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !hasEmail {
		return errors.New("users 数据库结构已过期；开发阶段请备份后重新创建数据库")
	}
	return nil
}

func ensureWirelessIdentityColumn(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(wireless_devices)`)
	if err != nil {
		return err
	}
	hasColumn := false
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var defaultValue any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "android_serial" {
			hasColumn = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if !hasColumn {
		_, err = db.Exec(`ALTER TABLE wireless_devices ADD COLUMN android_serial TEXT NOT NULL DEFAULT ''`)
	}
	return err
}
func ensureDeviceUnlockStrategyColumn(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(device_security)`)
	if err != nil {
		return err
	}
	hasColumn := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &typ, &notnull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "unlock_strategy" {
			hasColumn = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if !hasColumn {
		_, err = db.Exec(`ALTER TABLE device_security ADD COLUMN unlock_strategy TEXT NOT NULL DEFAULT 'auto'`)
	}
	return err
}

func (s *Store) Close() error { return s.db.Close() }
func (s *Store) Authenticate(ctx context.Context, account, password string) (User, error) {
	var u User
	var hash string
	var active int
	var created string
	err := s.db.QueryRowContext(ctx, `SELECT id,email,COALESCE(username,''),password_hash,active,default_device_id,created_at
		FROM users WHERE email=? COLLATE NOCASE OR username=? COLLATE NOCASE LIMIT 1`,
		strings.TrimSpace(account), strings.TrimSpace(account)).Scan(&u.ID, &u.Email, &u.Username, &hash, &active, &u.DefaultDeviceID, &created)
	if err != nil || active != 1 || bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return User{}, ErrInvalidCredentials
	}
	u.Active = true
	if u.Username == "" {
		u.Username = u.Email
	}
	u.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	u.Devices, _ = s.DevicesForUser(ctx, u.ID)
	return u, nil
}

func (s *Store) CreateUser(ctx context.Context, email, username, password string) (User, error) {
	email = strings.TrimSpace(strings.ToLower(email))
	username = strings.TrimSpace(username)
	if err := validateEmail(email); err != nil {
		return User{}, err
	}
	if username != "" && (len([]rune(username)) < 2 || len([]rune(username)) > 64 || strings.EqualFold(username, "admin")) {
		return User{}, errors.New("用户名长度必须为 2 到 64 个字符，且不能使用 admin")
	}
	if len(password) < 8 {
		return User{}, errors.New("密码至少需要 8 个字符")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return User{}, err
	}
	now := time.Now().UTC()
	_, err = s.db.ExecContext(ctx, `INSERT INTO users(email,username,password_hash,active,email_verified,created_at) VALUES(?,?,?,1,0,?)`,
		email, nullableString(username), string(hash), now.Format(time.RFC3339Nano))
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") || strings.Contains(strings.ToLower(err.Error()), "already exists") {
			return User{}, ErrUserExists
		}
		return User{}, err
	}
	var id int64
	if err := s.db.QueryRowContext(ctx, `SELECT id FROM users WHERE email=? COLLATE NOCASE`, email).Scan(&id); err != nil {
		return User{}, err
	}
	displayName := username
	if displayName == "" {
		displayName = email
	}
	return User{ID: id, Email: email, Username: displayName, Active: true, Devices: []string{}, CreatedAt: now}, nil
}

func (s *Store) CreatePendingUser(ctx context.Context, email, username, password string) error {
	email = strings.TrimSpace(strings.ToLower(email))
	username = strings.TrimSpace(username)
	if err := validateEmail(email); err != nil {
		return err
	}
	if username != "" && (len([]rune(username)) < 2 || len([]rune(username)) > 64 || strings.EqualFold(username, "admin")) {
		return errors.New("用户名长度必须为 2 到 64 个字符，且不能使用 admin")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO users(email,username,password_hash,active,email_verified,created_at) VALUES(?,?,?,0,0,?)`,
		email, nullableString(username), string(hash), time.Now().UTC().Format(time.RFC3339Nano))
	if err != nil && (strings.Contains(strings.ToLower(err.Error()), "unique") || strings.Contains(strings.ToLower(err.Error()), "already exists")) {
		return ErrUserExists
	}
	return err
}

func (s *Store) ActivateVerifiedEmail(ctx context.Context, email string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE users SET active=1,email_verified=1 WHERE email=? COLLATE NOCASE`, strings.TrimSpace(email))
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrInvalidCredentials
	}
	return nil
}

func (s *Store) CheckPassword(ctx context.Context, userID int64, password string) bool {
	var hash string
	if err := s.db.QueryRowContext(ctx, `SELECT password_hash FROM users WHERE id=? AND active=1`, userID).Scan(&hash); err != nil {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

func (s *Store) DeletePendingUser(ctx context.Context, email string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE email=? COLLATE NOCASE AND active=0`, email)
	return err
}

func (s *Store) SetPassword(ctx context.Context, userID int64, password string) error {
	if len(password) < 8 {
		return errors.New("密码至少需要 8 个字符")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE users SET password_hash=? WHERE id=?`, string(hash), userID)
	return err
}

func (s *Store) UserEmail(ctx context.Context, userID int64) (string, error) {
	var email string
	err := s.db.QueryRowContext(ctx, `SELECT email FROM users WHERE id=?`, userID).Scan(&email)
	return email, err
}

func (s *Store) SaveEmailCode(ctx context.Context, email, purpose, codeHash string, expires time.Time) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx, `UPDATE email_verification_codes SET used_at=? WHERE email=? COLLATE NOCASE AND purpose=? AND used_at IS NULL`, now, email, purpose); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO email_verification_codes(email,purpose,code_hash,expires_at,created_at) VALUES(?,?,?,?,?)`,
		strings.ToLower(strings.TrimSpace(email)), purpose, codeHash, expires.UTC().Format(time.RFC3339Nano), now)
	return err
}

func (s *Store) VerifyEmailCode(ctx context.Context, email, purpose, code string) (bool, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var id int64
	var stored, expires string
	var attempts int
	err = tx.QueryRowContext(ctx, `SELECT id,code_hash,expires_at,attempts FROM email_verification_codes WHERE email=? COLLATE NOCASE AND purpose=? AND used_at IS NULL ORDER BY id DESC LIMIT 1`, email, purpose).Scan(&id, &stored, &expires, &attempts)
	if err != nil {
		return false, err
	}
	exp, _ := time.Parse(time.RFC3339Nano, expires)
	if attempts >= 5 || !time.Now().UTC().Before(exp) {
		_, _ = tx.ExecContext(ctx, `UPDATE email_verification_codes SET used_at=? WHERE id=?`, now, id)
		_ = tx.Commit()
		return false, nil
	}
	if bcrypt.CompareHashAndPassword([]byte(stored), []byte(code)) != nil {
		_, _ = tx.ExecContext(ctx, `UPDATE email_verification_codes SET attempts=attempts+1 WHERE id=?`, id)
		_ = tx.Commit()
		return false, nil
	}
	_, err = tx.ExecContext(ctx, `UPDATE email_verification_codes SET used_at=? WHERE id=?`, now, id)
	if err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func nullableString(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}

func validateEmail(email string) error {
	if len(email) > 254 {
		return errors.New("请输入有效的邮箱地址")
	}
	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Address != email || !strings.Contains(strings.Split(email, "@")[1], ".") {
		return errors.New("请输入有效的邮箱地址")
	}
	return nil
}

func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,email,COALESCE(username,''),active,default_device_id,created_at FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	out := []User{}
	for rows.Next() {
		var u User
		var active int
		var created string
		if err := rows.Scan(&u.ID, &u.Email, &u.Username, &active, &u.DefaultDeviceID, &created); err != nil {
			rows.Close()
			return nil, err
		}
		u.Active = active == 1
		if u.Username == "" {
			u.Username = u.Email
		}
		u.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append(out, u)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for i := range out {
		out[i].Devices, err = s.DevicesForUser(ctx, out[i].ID)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) SetDevices(ctx context.Context, userID int64, devices []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists int
	if err = tx.QueryRowContext(ctx, `SELECT 1 FROM users WHERE id=?`, userID).Scan(&exists); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM user_devices WHERE user_id=?`, userID); err != nil {
		return err
	}
	for _, id := range devices {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO user_devices(user_id,device_id,created_at) VALUES(?,?,?)`, userID, id, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM user_device_quality_limits WHERE user_id=? AND device_id NOT IN (SELECT device_id FROM user_devices WHERE user_id=?)`, userID, userID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM user_device_quality_preferences WHERE user_id=? AND device_id NOT IN (SELECT device_id FROM user_devices WHERE user_id=?)`, userID, userID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE users SET default_device_id='' WHERE id=? AND default_device_id NOT IN (SELECT device_id FROM user_devices WHERE user_id=?)`, userID, userID); err != nil {
		return err
	}
	return tx.Commit()
}
func (s *Store) DevicesForUser(ctx context.Context, userID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT device_id FROM user_devices WHERE user_id=? ORDER BY device_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
func (s *Store) HasDevice(ctx context.Context, userID int64, deviceID string) bool {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM user_devices WHERE user_id=? AND device_id=?`, userID, deviceID).Scan(&n)
	return err == nil
}
func (s *Store) SetDefaultDevice(ctx context.Context, userID int64, deviceID string) error {
	if deviceID != "" && !s.HasDevice(ctx, userID, deviceID) {
		return ErrForbiddenDevice
	}
	res, err := s.db.ExecContext(ctx, `UPDATE users SET default_device_id=? WHERE id=?`, deviceID, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("user not found")
	}
	return nil
}

func (s *Store) DefaultDevice(ctx context.Context, userID int64, out *string) error {
	return s.db.QueryRowContext(ctx, `SELECT default_device_id FROM users WHERE id=?`, userID).Scan(out)
}

// SaveWirelessDevice persists a TCP ADB endpoint discovered through an
// authorized USB connection. The TCP serial is the stable reconnect target.
func (s *Store) SaveWirelessDevice(ctx context.Context, d WirelessDevice) error {
	if strings.TrimSpace(d.AndroidSerial) == "" || strings.TrimSpace(d.TCPSerial) == "" || strings.TrimSpace(d.USBSerial) == "" || d.Port < 1 || d.Port > 65535 {
		return errors.New("invalid wireless device configuration")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `
		INSERT INTO wireless_devices(tcp_serial, usb_serial, android_serial, ip_address, port, created_at)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(tcp_serial) DO UPDATE SET
			usb_serial=excluded.usb_serial,
			android_serial=excluded.android_serial,
			ip_address=excluded.ip_address,
			port=excluded.port,
			created_at=excluded.created_at`,
		d.TCPSerial, d.USBSerial, d.AndroidSerial, d.IPAddress, d.Port, now)
	if err != nil {
		return err
	}

	// Grants and default-device preferences use Android's stable ro.serialno,
	// never the transient USB serial or IP:port ADB endpoint.
	for _, oldID := range []string{d.USBSerial, d.TCPSerial} {
		if oldID == d.AndroidSerial {
			continue
		}
		_, err = tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO user_devices(user_id, device_id, created_at)
			SELECT user_id, ?, created_at FROM user_devices WHERE device_id=?`,
			d.AndroidSerial, oldID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `DELETE FROM user_devices WHERE device_id=?`, oldID)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE users SET default_device_id=? WHERE default_device_id=?`, d.AndroidSerial, oldID)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListWirelessDevices returns the saved TCP ADB endpoints for startup recovery.
func (s *Store) ListWirelessDevices(ctx context.Context) ([]WirelessDevice, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT tcp_serial, usb_serial, android_serial, ip_address, port, created_at FROM wireless_devices ORDER BY tcp_serial`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]WirelessDevice, 0)
	for rows.Next() {
		var d WirelessDevice
		var created string
		if err := rows.Scan(&d.TCPSerial, &d.USBSerial, &d.AndroidSerial, &d.IPAddress, &d.Port, &created); err != nil {
			return nil, err
		}
		d.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		result = append(result, d)
	}
	return result, rows.Err()
}

// MigrateDeviceIDs replaces legacy ADB endpoint identifiers with verified
// Android physical serials while preserving user grants and default devices.
func (s *Store) MigrateDeviceIDs(ctx context.Context, aliases map[string]string) error {
	if len(aliases) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for oldID, newID := range aliases {
		oldID, newID = strings.TrimSpace(oldID), strings.TrimSpace(newID)
		if oldID == "" || newID == "" || oldID == newID {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO user_devices(user_id, device_id, created_at)
			SELECT user_id, ?, created_at FROM user_devices WHERE device_id=?`, newID, oldID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM user_devices WHERE device_id=?`, oldID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET default_device_id=? WHERE default_device_id=?`, newID, oldID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetUserActive changes a user's login permission without touching profile or device grants.
func (s *Store) SetUserActive(ctx context.Context, userID int64, active bool) error {
	if userID <= 0 {
		return errors.New("invalid user id")
	}
	value := 0
	if active {
		value = 1
	}
	result, err := s.db.ExecContext(ctx, `UPDATE users SET active=? WHERE id=?`, value, userID)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DeviceSecurityStatus contains only non-secret device security metadata.
// The PIN itself is never included in API-facing structures.
type DeviceSecurityStatus struct {
	DeviceID      string `json:"deviceId"`
	PINConfigured bool   `json:"pinConfigured"`
	AutoUnlock    bool   `json:"autoUnlock"`
	StrategyID    string `json:"strategyId"`
	UpdatedAt     string `json:"updatedAt,omitempty"`
}

// GetDeviceSecurityStatus returns whether a PIN is configured and whether
// automatic unlock is enabled. It never returns the PIN value.
func (s *Store) GetDeviceSecurityStatus(ctx context.Context, deviceID string) (DeviceSecurityStatus, error) {
	var result DeviceSecurityStatus
	var pin string
	var autoUnlock int
	var updatedAt string
	err := s.db.QueryRowContext(ctx,
		`SELECT device_id, pin, auto_unlock, unlock_strategy, updated_at FROM device_security WHERE device_id=?`,
		strings.TrimSpace(deviceID),
	).Scan(&result.DeviceID, &pin, &autoUnlock, &result.StrategyID, &updatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return DeviceSecurityStatus{DeviceID: strings.TrimSpace(deviceID), StrategyID: "auto"}, nil
		}
		return DeviceSecurityStatus{}, err
	}
	result.PINConfigured = pin != ""
	result.AutoUnlock = autoUnlock == 1
	result.UpdatedAt = updatedAt
	return result, nil
}

// SetDevicePIN stores the administrator-provided numeric Android lock PIN.
// PIN values are deliberately not returned from this method or status APIs.
func (s *Store) SetDevicePIN(ctx context.Context, deviceID, pin string) error {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return errors.New("设备 ID 不能为空")
	}
	if len(pin) < 4 || len(pin) > 16 {
		return errors.New("PIN 必须为 4 到 16 位数字")
	}
	for _, ch := range pin {
		if ch < '0' || ch > '9' {
			return errors.New("PIN 只能包含数字")
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO device_security(device_id, pin, auto_unlock, unlock_strategy, created_at, updated_at)
		VALUES(?, ?, 0, 'auto', ?, ?)
		ON CONFLICT(device_id) DO UPDATE SET
			pin=excluded.pin,
			updated_at=excluded.updated_at`,
		deviceID, pin, now, now,
	)
	return err
}

// ClearDevicePIN removes the PIN and disables automatic unlock for the device.
func (s *Store) ClearDevicePIN(ctx context.Context, deviceID string) error {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `UPDATE device_security SET pin='', auto_unlock=0, updated_at=? WHERE device_id=?`, now, strings.TrimSpace(deviceID))
	return err
}

// SetDeviceUnlockStrategy stores the administrator-selected strategy ID.
// Strategy validity is checked against the backend registry by the API layer.
func (s *Store) SetDeviceUnlockStrategy(ctx context.Context, deviceID, strategyID string) error {
	deviceID = strings.TrimSpace(deviceID)
	strategyID = strings.TrimSpace(strategyID)
	if deviceID == "" || strategyID == "" {
		return errors.New("设备 ID 和解锁策略不能为空")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO device_security(device_id, pin, auto_unlock, unlock_strategy, created_at, updated_at)
		VALUES(?, '', 0, ?, ?, ?)
		ON CONFLICT(device_id) DO UPDATE SET unlock_strategy=excluded.unlock_strategy, updated_at=excluded.updated_at`,
		deviceID, strategyID, now, now)
	return err
}

// DeviceUnlockStrategy returns the selected strategy for trusted backend execution.
func (s *Store) DeviceUnlockStrategy(ctx context.Context, deviceID string) (string, error) {
	var strategyID string
	err := s.db.QueryRowContext(ctx, `SELECT unlock_strategy FROM device_security WHERE device_id=?`, strings.TrimSpace(deviceID)).Scan(&strategyID)
	if errors.Is(err, sql.ErrNoRows) {
		return "auto", nil
	}
	return strategyID, err
}

// SetDeviceAutoUnlock updates the automatic-unlock preference. Enabling it
// requires a previously configured PIN.
func (s *Store) SetDeviceAutoUnlock(ctx context.Context, deviceID string, enabled bool) error {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return errors.New("设备 ID 不能为空")
	}
	value := 0
	if enabled {
		value = 1
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := s.db.ExecContext(ctx,
		`UPDATE device_security SET auto_unlock=?, updated_at=? WHERE device_id=? AND pin<>''`,
		value, now, deviceID,
	)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// DevicePIN returns the PIN for trusted backend automation only.
// Do not expose this method through HTTP handlers or log its return value.
func (s *Store) DevicePIN(ctx context.Context, deviceID string) (string, error) {
	var pin string
	err := s.db.QueryRowContext(ctx,
		`SELECT pin FROM device_security WHERE device_id=? AND auto_unlock=1`,
		strings.TrimSpace(deviceID),
	).Scan(&pin)
	return pin, err
}

// DeviceVideoQuality stores a user's optional preference and administrator-set
// ceiling for one authorized device. An empty preference means "use system default".
type DeviceVideoQuality struct {
	PreferredQuality string `json:"preferredQuality"`
	MaxQuality       string `json:"maxQuality"`
}

func (s *Store) GetDeviceVideoQuality(ctx context.Context, userID int64, deviceID string) (DeviceVideoQuality, error) {
	if !s.HasDevice(ctx, userID, deviceID) {
		return DeviceVideoQuality{}, ErrForbiddenDevice
	}
	result := DeviceVideoQuality{MaxQuality: "1080p"}
	err := s.db.QueryRowContext(ctx, `SELECT preferred_quality FROM user_device_quality_preferences WHERE user_id=? AND device_id=?`, userID, deviceID).Scan(&result.PreferredQuality)
	if err != nil && err != sql.ErrNoRows {
		return DeviceVideoQuality{}, err
	}
	err = s.db.QueryRowContext(ctx, `SELECT max_quality FROM user_device_quality_limits WHERE user_id=? AND device_id=?`, userID, deviceID).Scan(&result.MaxQuality)
	if err != nil && err != sql.ErrNoRows {
		return DeviceVideoQuality{}, err
	}
	return result, nil
}

func (s *Store) SetDeviceVideoPreference(ctx context.Context, userID int64, deviceID, quality string) error {
	if !s.HasDevice(ctx, userID, deviceID) {
		return ErrForbiddenDevice
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if strings.TrimSpace(quality) == "" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM user_device_quality_preferences WHERE user_id=? AND device_id=?`, userID, deviceID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO user_device_quality_preferences(user_id,device_id,preferred_quality,updated_at) VALUES(?,?,?,?) ON CONFLICT(user_id,device_id) DO UPDATE SET preferred_quality=excluded.preferred_quality,updated_at=excluded.updated_at`, userID, deviceID, quality, now)
	return err
}

func (s *Store) SetDeviceVideoQualityLimit(ctx context.Context, userID int64, deviceID, quality string) error {
	if !s.HasDevice(ctx, userID, deviceID) {
		return ErrForbiddenDevice
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.ExecContext(ctx, `INSERT INTO user_device_quality_limits(user_id,device_id,max_quality,updated_at) VALUES(?,?,?,?) ON CONFLICT(user_id,device_id) DO UPDATE SET max_quality=excluded.max_quality,updated_at=excluded.updated_at`, userID, deviceID, quality, now)
	return err
}
