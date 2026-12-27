// Package adbkeys owns imported host credentials, independently of device grants.
package adbkeys

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"database/sql"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const MaxKeySize = 16 * 1024

var ErrInvalid = errors.New("无效的 ADB RSA 私钥或名称")
var ErrNotFound = errors.New("密钥不存在")
var ErrBuiltin = errors.New("不能删除默认密钥")

type DuplicateError struct{ Name string }

func (e *DuplicateError) Error() string { return "ADB 密钥已存在" }

type Key struct {
	Fingerprint string `json:"fingerprint"`
	Name        string `json:"name"`
	CreatedAt   int64  `json:"createdAt"`
	Builtin     bool   `json:"builtin"`
}
type Manager struct {
	mu               sync.Mutex
	db               *sql.DB
	dir, defaultPath string
	pending          bool
}

func parse(data []byte) (string, []byte, error) {
	if len(data) > MaxKeySize {
		return "", nil, ErrInvalid
	}
	b, rest := pem.Decode(data)
	if b == nil || len(strings.TrimSpace(string(rest))) != 0 || len(b.Headers) != 0 {
		return "", nil, ErrInvalid
	}
	var k *rsa.PrivateKey
	switch b.Type {
	case "RSA PRIVATE KEY":
		k, _ = x509.ParsePKCS1PrivateKey(b.Bytes)
	case "PRIVATE KEY":
		v, _ := x509.ParsePKCS8PrivateKey(b.Bytes)
		k, _ = v.(*rsa.PrivateKey)
	}
	if k == nil || k.N.BitLen() != 2048 || k.Validate() != nil {
		return "", nil, ErrInvalid
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		return "", nil, ErrInvalid
	}
	sum := sha256.Sum256(der)
	normalized, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return "", nil, ErrInvalid
	}
	return hex.EncodeToString(sum[:]), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: normalized}), nil
}
func Open(path string) (*Manager, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	base := filepath.Join(home, ".android")
	dir := filepath.Join(base, "keys")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if err = os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	m := &Manager{db: db, dir: dir, defaultPath: filepath.Join(base, "adbkey")}
	for _, q := range []string{`PRAGMA busy_timeout=5000`, `CREATE TABLE IF NOT EXISTS adb_keys(fingerprint TEXT PRIMARY KEY,name TEXT NOT NULL,created_at INTEGER NOT NULL)`} {
		if _, err = db.Exec(q); err != nil {
			db.Close()
			return nil, err
		}
	}
	if err = m.reconcile(); err != nil {
		db.Close()
		return nil, err
	}
	return m, nil
}
func (m *Manager) Close() error { return m.db.Close() }
func (m *Manager) Dir() string  { return m.dir }
func validID(id string) bool {
	b, e := hex.DecodeString(id)
	return e == nil && len(b) == 32 && id == strings.ToLower(id)
}
func (m *Manager) path(id string) string { return filepath.Join(m.dir, id+".adb_key") }
func (m *Manager) builtin() (Key, error) {
	data, e := os.ReadFile(m.defaultPath)
	if os.IsNotExist(e) {
		return Key{}, nil
	}
	if e != nil {
		return Key{}, e
	}
	id, _, e := parse(data)
	return Key{Fingerprint: id, Name: "系统默认密钥", Builtin: true}, e
}
func (m *Manager) list(ctx context.Context) ([]Key, error) {
	rows, e := m.db.QueryContext(ctx, `SELECT fingerprint,name,created_at FROM adb_keys ORDER BY created_at,fingerprint`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Key{}
	for rows.Next() {
		var k Key
		if e = rows.Scan(&k.Fingerprint, &k.Name, &k.CreatedAt); e != nil {
			return nil, e
		}
		out = append(out, k)
	}
	return out, rows.Err()
}
func (m *Manager) List(ctx context.Context) ([]Key, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys, e := m.list(ctx)
	if e != nil {
		return nil, false, e
	}
	k, e := m.builtin()
	if e != nil {
		return nil, false, e
	}
	if k.Fingerprint != "" {
		keys = append([]Key{k}, keys...)
	}
	return keys, m.pending, e
}

// Recover interrupted writes without silently deleting credentials. The file is authoritative.
func (m *Manager) reconcile() error {
	ctx := context.Background()
	keys, e := m.list(ctx)
	if e != nil {
		return e
	}
	known := map[string]bool{}
	for _, k := range keys {
		if !validID(k.Fingerprint) {
			return ErrInvalid
		}
		known[k.Fingerprint] = true
	}
	entries, e := os.ReadDir(m.dir)
	if e != nil {
		return e
	}
	for _, f := range entries {
		if strings.HasPrefix(f.Name(), ".import-") && f.Type().IsRegular() {
			if e := os.Remove(filepath.Join(m.dir, f.Name())); e != nil {
				return e
			}
			continue
		}
		if !strings.HasSuffix(f.Name(), ".adb_key") {
			continue
		}
		id := strings.TrimSuffix(f.Name(), ".adb_key")
		if !validID(id) || !f.Type().IsRegular() {
			return fmt.Errorf("invalid managed ADB key file")
		}
		data, e := os.ReadFile(m.path(id))
		if e != nil {
			return e
		}
		actual, _, e := parse(data)
		if e != nil || actual != id {
			return fmt.Errorf("invalid managed ADB key fingerprint")
		}
		if e = os.Chmod(m.path(id), 0600); e != nil {
			return e
		}
		if !known[id] {
			if _, e = m.db.Exec(`INSERT INTO adb_keys VALUES(?,?,?)`, id, "Recovered "+id[:8], time.Now().Unix()); e != nil {
				return e
			}
		}
		delete(known, id)
	}
	for id := range known {
		if _, e = m.db.Exec(`DELETE FROM adb_keys WHERE fingerprint=?`, id); e != nil {
			return e
		}
	}
	return nil
}
func (m *Manager) Import(ctx context.Context, name string, data []byte) (Key, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 64 {
		return Key{}, ErrInvalid
	}
	id, normalized, e := parse(data)
	if e != nil {
		return Key{}, e
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, e := m.builtin()
	if e != nil {
		return Key{}, e
	}
	if b.Fingerprint == id {
		return Key{}, &DuplicateError{b.Name}
	}
	var existing string
	e = m.db.QueryRowContext(ctx, `SELECT name FROM adb_keys WHERE fingerprint=?`, id).Scan(&existing)
	if e == nil {
		return Key{}, &DuplicateError{existing}
	}
	if e != sql.ErrNoRows {
		return Key{}, e
	}
	f, e := os.CreateTemp(m.dir, ".import-*")
	if e != nil {
		return Key{}, e
	}
	defer os.Remove(f.Name())
	_, e = f.Write(normalized)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return Key{}, e
	}
	// Publish a complete file without overwriting an existing credential.
	if e = os.Link(f.Name(), m.path(id)); os.IsExist(e) {
		return Key{}, &DuplicateError{"已存在的密钥文件"}
	} else if e != nil {
		return Key{}, e
	}
	k := Key{Fingerprint: id, Name: name, CreatedAt: time.Now().Unix()}
	if _, e = m.db.ExecContext(ctx, `INSERT INTO adb_keys VALUES(?,?,?)`, id, name, k.CreatedAt); e != nil {
		os.Remove(m.path(id))
		return Key{}, e
	}
	m.pending = true
	return k, nil
}
func (m *Manager) Delete(ctx context.Context, id string) error {
	if !validID(id) {
		return ErrNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, e := m.builtin()
	if e != nil {
		return e
	}
	if b.Fingerprint == id {
		return ErrBuiltin
	}
	var name string
	if e = m.db.QueryRowContext(ctx, `SELECT name FROM adb_keys WHERE fingerprint=?`, id).Scan(&name); e == sql.ErrNoRows {
		return ErrNotFound
	} else if e != nil {
		return e
	}
	if e = os.Remove(m.path(id)); e != nil {
		return e
	}
	m.pending = true
	_, e = m.db.ExecContext(ctx, `DELETE FROM adb_keys WHERE fingerprint=?`, id)
	return e
}
func (m *Manager) Apply(ctx context.Context, restart func(context.Context) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.pending {
		return nil
	}
	if e := restart(ctx); e != nil {
		return e
	}
	m.pending = false
	return nil
}
