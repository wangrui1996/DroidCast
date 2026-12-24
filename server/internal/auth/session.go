package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"sync"
	"time"
)

const (
	CookieName = "droidcast_session"
	SessionTTL = 12 * time.Hour
)

type Session struct {
	UserID    string
	Username  string
	Role      string
	ExpiresAt time.Time
}

type Manager struct {
	mu       sync.RWMutex
	sessions map[[32]byte]Session
	now      func() time.Time
}

func NewManager() *Manager {
	return &Manager{sessions: make(map[[32]byte]Session), now: time.Now}
}

func (m *Manager) Create(username, role string) (string, Session, error) {
	return m.CreateWithID(username, role, username)
}

func (m *Manager) CreateWithID(userID, username, role string) (string, Session, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", Session{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	key := sha256.Sum256([]byte(token))
	session := Session{UserID: userID, Username: username, Role: role, ExpiresAt: m.now().Add(SessionTTL)}

	m.mu.Lock()
	for existingKey, existing := range m.sessions {
		if !m.now().Before(existing.ExpiresAt) {
			delete(m.sessions, existingKey)
		}
	}
	m.sessions[key] = session
	m.mu.Unlock()
	return token, session, nil
}

func (m *Manager) Get(token string) (Session, bool) {
	if token == "" {
		return Session{}, false
	}
	key := sha256.Sum256([]byte(token))
	now := m.now()
	m.mu.RLock()
	session, ok := m.sessions[key]
	m.mu.RUnlock()
	if !ok {
		return Session{}, false
	}
	if !now.Before(session.ExpiresAt) {
		m.mu.Lock()
		delete(m.sessions, key)
		m.mu.Unlock()
		return Session{}, false
	}
	return session, true
}

func (m *Manager) Revoke(token string) {
	if token == "" {
		return
	}
	key := sha256.Sum256([]byte(token))
	m.mu.Lock()
	delete(m.sessions, key)
	m.mu.Unlock()
}

func TokenFromRequest(r *http.Request) string {
	cookie, err := r.Cookie(CookieName)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func SetCookie(w http.ResponseWriter, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(SessionTTL.Seconds()),
		Expires:  time.Now().Add(SessionTTL),
		// Secure is intentionally omitted per deployment decision.
	})
}

func ClearCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(1, 0),
	})
}

// RevokeUser removes every in-memory session belonging to a user.
func (m *Manager) RevokeUser(userID string) {
	if userID == "" {
		return
	}
	m.mu.Lock()
	for key, session := range m.sessions {
		if session.UserID == userID {
			delete(m.sessions, key)
		}
	}
	m.mu.Unlock()
}
