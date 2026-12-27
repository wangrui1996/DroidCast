package settings

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
	"remote-control/server/internal/adb"
)

type Store struct {
	db            *sql.DB
	encryptionKey [32]byte
}

func Open(ctx context.Context, path, secret string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	for _, pragma := range []string{`PRAGMA busy_timeout=5000`, `PRAGMA foreign_keys=ON`, `PRAGMA journal_mode=WAL`} {
		if _, err = db.ExecContext(ctx, pragma); err != nil {
			db.Close()
			return nil, err
		}
	}
	if _, err = db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS system_settings (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL)`); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, encryptionKey: sha256.Sum256([]byte("droidcast/smtp-password/v1:" + secret))}, nil
}
func (s *Store) Load(ctx context.Context) (Settings, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key='runtime'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		v := Default()
		v.NetworkScanCIDR = adb.DefaultDiscoveryCIDR()
		if err := s.Save(ctx, v); err != nil {
			return Settings{}, err
		}
		return v, nil
	}
	if err != nil {
		return Settings{}, err
	}
	var v Settings
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return Settings{}, err
	}
	if v.SMTPPassword != "" {
		// If ADMIN_TOKEN was rotated, the old encrypted SMTP password can no
		// longer be decrypted. Keep the service available and require the
		// administrator to enter the SMTP password again.
		if err := s.decryptPassword(&v); err != nil {
			v.SMTPPassword = ""
		}
	}
	if v.NetworkScanPort == 0 {
		v.NetworkScanPort = adb.DefaultDiscoveryPort
		v.NetworkScanCIDR = adb.DefaultDiscoveryCIDR()
		if err := s.Save(ctx, v); err != nil {
			return Settings{}, err
		}
	}
	if err := v.Validate(); err != nil {
		return Settings{}, err
	}
	return v, nil
}
func (s *Store) Save(ctx context.Context, v Settings) error {
	if err := v.Validate(); err != nil {
		return err
	}
	persisted := v
	if persisted.SMTPPassword != "" {
		if err := s.encryptPassword(&persisted); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(persisted)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO system_settings(key,value,updated_at) VALUES('runtime',?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`, string(raw), time.Now().UTC().Format(time.RFC3339Nano))
	return err
}
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) encryptPassword(v *Settings) error {
	block, err := aes.NewCipher(s.encryptionKey[:])
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return err
	}
	ciphertext := gcm.Seal(nonce, nonce, []byte(v.SMTPPassword), nil)
	v.SMTPPassword = "enc:v1:" + base64.RawStdEncoding.EncodeToString(ciphertext)
	return nil
}
func (s *Store) decryptPassword(v *Settings) error {
	if !strings.HasPrefix(v.SMTPPassword, "enc:v1:") {
		return fmt.Errorf("SMTP password is not encrypted; clear and re-enter it in admin settings")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(v.SMTPPassword, "enc:v1:"))
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(s.encryptionKey[:])
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	if len(raw) < gcm.NonceSize() {
		return errors.New("invalid encrypted SMTP password")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return errors.New("cannot decrypt SMTP password; ADMIN_TOKEN may have changed")
	}
	v.SMTPPassword = string(plain)
	return nil
}
