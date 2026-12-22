// Package auth manages the single user: credentials, TOTP, sessions and
// brute-force protection, shared by the web UI and SFTP.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/ssh"

	"telegram-explorer/internal/store"
)

const (
	// SessionTTL is how long a browser session lasts.
	SessionTTL = 7 * 24 * time.Hour
	// AppSessionTTL is how long an unused app login lasts; every use renews it.
	AppSessionTTL = 180 * 24 * time.Hour
	touchEvery    = time.Minute
	freeTries     = 5
	maxLock       = 15 * time.Minute
)

// ErrInvalid is the only answer to wrong credentials.
var ErrInvalid = errors.New("Anmeldedaten sind falsch")

// User is stored as one settings value.
type User struct {
	Username string `json:"username"`
	Password string `json:"password"`
	SFTP     string `json:"sftp,omitempty"`
	// SFTPKeys holds public keys in the authorized_keys format.
	SFTPKeys string `json:"sftpKeys,omitempty"`
	WebDAV   string `json:"webdav,omitempty"`
	TOTP     string `json:"totp,omitempty"`
	// Recovery holds hashes of one-time codes that replace a TOTP code.
	Recovery []string `json:"recovery,omitempty"`
}

// Manager implements authentication.
type Manager struct {
	Store *store.Store
	// Limiter is shared by all login surfaces.
	Limiter *Limiter

	mu       sync.Mutex
	touched  map[string]time.Time // session id -> last recorded use
	pending  string               // TOTP secret during enrollment
	recovery sync.Mutex           // makes using up a recovery code atomic
	lastStep int64                // last accepted TOTP step, against replay
}

// Device describes who a new session is for.
type Device struct {
	// App marks a login of the Android app, which lasts longer and renews itself.
	App  bool
	Name string
	IP   string
}

// New creates a manager.
func New(s *store.Store) *Manager {
	return &Manager{Store: s, Limiter: NewLimiter(), touched: map[string]time.Time{}}
}

// hashing bounds how many password hashes run at once. Each takes 64 MiB, so
// without a bound a burst of logins could use up the memory of the server.
var hashing = make(chan struct{}, 2)

func argon(password string, salt []byte) []byte {
	hashing <- struct{}{}
	defer func() { <-hashing }()
	return argon2.IDKey([]byte(password), salt, 2, 64*1024, 2, 32)
}

// HashPassword derives an encoded Argon2id hash.
func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	hash := argon(password, salt)
	return hex.EncodeToString(salt) + "$" + hex.EncodeToString(hash), nil
}

// CheckHash verifies a password against HashPassword's output.
func CheckHash(encoded, password string) bool {
	saltHex, hashHex, ok := strings.Cut(encoded, "$")
	if !ok {
		return false
	}
	salt, err1 := hex.DecodeString(saltHex)
	want, err2 := hex.DecodeString(hashHex)
	if err1 != nil || err2 != nil {
		return false
	}
	got := argon(password, salt)
	return subtle.ConstantTimeCompare(got, want) == 1
}

// Token returns a random URL-safe token.
func Token(bytes int) string {
	b := make([]byte, bytes)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// User loads the account, or nil before setup.
func (m *Manager) User() (*User, error) {
	raw, err := m.Store.Setting("user")
	if err != nil || raw == nil {
		return nil, err
	}
	var u User
	return &u, json.Unmarshal(raw, &u)
}

// Save stores the account.
func (m *Manager) Save(u *User) error {
	raw, err := json.Marshal(u)
	if err != nil {
		return err
	}
	return m.Store.SetSetting("user", raw)
}

// Login checks the web credentials and returns a session token.
func (m *Manager) Login(username, password, code string, d Device) (string, error) {
	u, err := m.User()
	if err != nil {
		return "", err
	}
	if u == nil {
		return "", ErrInvalid
	}
	ok := CheckHash(u.Password, password)
	if subtle.ConstantTimeCompare([]byte(username), []byte(u.Username)) != 1 || !ok {
		return "", ErrInvalid
	}
	if u.TOTP != "" && !m.checkTOTP(u.TOTP, code, time.Now()) {
		used, err := m.useRecovery(code)
		if err != nil {
			return "", err
		}
		if !used {
			return "", ErrInvalid
		}
		m.Store.Log(store.LevelWarn, store.KindLogin, "Anmeldung mit einem Wiederherstellungscode")
	}
	return m.NewSession(d)
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func ttl(kind string) time.Duration {
	if kind == store.SessionApp {
		return AppSessionTTL
	}
	return SessionTTL
}

// NewSession starts a session without checking credentials. Sessions live in
// the database, so they survive a restart of the server.
func (m *Manager) NewSession(d Device) (string, error) {
	now := time.Now()
	m.Store.DeleteExpiredSessions(now.Unix())
	kind := store.SessionWeb
	if d.App {
		kind = store.SessionApp
	}
	name := strings.TrimSpace(d.Name)
	if len(name) > 80 {
		name = name[:80]
	}
	token := Token(32)
	se := &store.Session{ID: Token(9), Kind: kind, Name: name, IP: d.IP,
		CreatedAt: now.Unix(), LastSeen: now.Unix(), ExpiresAt: now.Add(ttl(kind)).Unix()}
	if err := m.Store.CreateSession(hashToken(token), se); err != nil {
		return "", err
	}
	return token, nil
}

// Session returns the live session of a token and records its use. App
// sessions are renewed with every use.
func (m *Manager) Session(token, ip string) (*store.Session, bool) {
	if token == "" {
		return nil, false
	}
	se, err := m.Store.SessionByHash(hashToken(token))
	now := time.Now()
	if err != nil || now.Unix() >= se.ExpiresAt {
		return nil, false
	}
	m.mu.Lock()
	due := now.Sub(m.touched[se.ID]) >= touchEvery
	if due {
		m.touched[se.ID] = now
	}
	m.mu.Unlock()
	if due {
		expires := se.ExpiresAt
		if se.Kind == store.SessionApp {
			expires = now.Add(AppSessionTTL).Unix()
		}
		if m.Store.TouchSession(se.ID, ip, now.Unix(), expires) == nil {
			se.LastSeen, se.ExpiresAt, se.IP = now.Unix(), expires, ip
		}
	}
	return se, true
}

// ValidSession reports whether a token belongs to a live session.
func (m *Manager) ValidSession(token string) bool {
	se, err := m.Store.SessionByHash(hashToken(token))
	return err == nil && time.Now().Unix() < se.ExpiresAt
}

// Logout ends a session.
func (m *Manager) Logout(token string) {
	m.Store.DeleteSessionByHash(hashToken(token))
}

// LogoutAll ends every session except the one with keepID ("" ends all).
func (m *Manager) LogoutAll(keepID string) error {
	return m.Store.DeleteSessions(keepID)
}

// Sessions lists the live sessions.
func (m *Manager) Sessions() ([]*store.Session, error) {
	return m.Store.Sessions(time.Now().Unix())
}

// Revoke ends the session with this id.
func (m *Manager) Revoke(id string) error {
	return m.Store.DeleteSession(id)
}

// SFTPEnabled reports whether an SFTP password or key is set.
func (m *Manager) SFTPEnabled() bool {
	u, err := m.User()
	return err == nil && u != nil && (u.SFTP != "" || u.SFTPKeys != "")
}

// ParseKeys reads public keys in the authorized_keys format, one per line.
func ParseKeys(text string) ([]ssh.PublicKey, error) {
	var keys []ssh.PublicKey
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			return nil, fmt.Errorf("Zeile %d ist kein öffentlicher SSH-Schlüssel", i+1)
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// CheckSFTPKey reports whether a public key may log in over SFTP.
func (m *Manager) CheckSFTPKey(username string, key ssh.PublicKey) bool {
	u, err := m.User()
	if err != nil || u == nil || u.SFTPKeys == "" || username != u.Username {
		return false
	}
	keys, err := ParseKeys(u.SFTPKeys)
	if err != nil {
		return false
	}
	for _, k := range keys {
		if subtle.ConstantTimeCompare(k.Marshal(), key.Marshal()) == 1 {
			return true
		}
	}
	return false
}

// CheckSFTP validates SFTP credentials. SFTP has no second factor, so it uses
// its own password and stays closed until one is set.
func (m *Manager) CheckSFTP(username, password string) bool {
	u, err := m.User()
	if err != nil || u == nil || u.SFTP == "" {
		return false
	}
	ok := CheckHash(u.SFTP, password)
	return ok && subtle.ConstantTimeCompare([]byte(username), []byte(u.Username)) == 1
}

// WebDAVEnabled reports whether a WebDAV password is set.
func (m *Manager) WebDAVEnabled() bool {
	u, err := m.User()
	return err == nil && u != nil && u.WebDAV != ""
}

// CheckWebDAV validates WebDAV credentials. Like SFTP it has its own password.
func (m *Manager) CheckWebDAV(username, password string) bool {
	u, err := m.User()
	if err != nil || u == nil || u.WebDAV == "" {
		return false
	}
	ok := CheckHash(u.WebDAV, password)
	return ok && subtle.ConstantTimeCompare([]byte(username), []byte(u.Username)) == 1
}

// BeginTOTP creates a secret to enroll.
func (m *Manager) BeginTOTP() (secret, uri string, err error) {
	u, err := m.User()
	if err != nil || u == nil {
		return "", "", errors.New("kein Benutzer")
	}
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return "", "", err
	}
	secret = base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw)
	m.mu.Lock()
	m.pending = secret
	m.mu.Unlock()
	return secret, fmt.Sprintf("otpauth://totp/TelegramExplorer:%s?secret=%s&issuer=TelegramExplorer", u.Username, secret), nil
}

// ConfirmTOTP activates the pending secret once a code from the app matches. It
// returns the recovery codes, which are shown this one time only.
func (m *Manager) ConfirmTOTP(code string) ([]string, error) {
	m.mu.Lock()
	secret := m.pending
	m.mu.Unlock()
	if secret == "" || !m.checkTOTP(secret, code, time.Now()) {
		return nil, errors.New("Code ist falsch")
	}
	u, err := m.User()
	if err != nil {
		return nil, err
	}
	u.TOTP = secret
	var codes []string
	codes, u.Recovery = newRecovery()
	m.mu.Lock()
	m.pending = ""
	m.mu.Unlock()
	return codes, m.Save(u)
}

const recoveryCodes = 10

// newRecovery makes one-time codes. They are digits only, so they fit into the
// numeric code field of the app.
func newRecovery() (codes, hashes []string) {
	limit := big.NewInt(1_000_000_000_000)
	for range recoveryCodes {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			panic(err)
		}
		s := fmt.Sprintf("%012d", n)
		codes = append(codes, s[:4]+"-"+s[4:8]+"-"+s[8:])
		hashes = append(hashes, hashToken("recovery:"+s))
	}
	return codes, hashes
}

// useRecovery uses up a recovery code.
func (m *Manager) useRecovery(code string) (bool, error) {
	code = strings.NewReplacer("-", "", " ", "").Replace(code)
	if len(code) != 12 {
		return false, nil
	}
	m.recovery.Lock()
	defer m.recovery.Unlock()
	u, err := m.User()
	if err != nil || u == nil {
		return false, err
	}
	i := slices.Index(u.Recovery, hashToken("recovery:"+code))
	if i < 0 {
		return false, nil
	}
	u.Recovery = slices.Delete(u.Recovery, i, i+1)
	return true, m.Save(u)
}

// ResetLogin sets a new web password, turns the second factor off and ends all
// sessions. It is the way back in for whoever controls the server itself.
func (m *Manager) ResetLogin(password string) (username string, err error) {
	u, err := m.User()
	if err != nil {
		return "", err
	}
	if u == nil {
		return "", errors.New("noch nicht eingerichtet")
	}
	if u.Password, err = HashPassword(password); err != nil {
		return "", err
	}
	u.TOTP, u.Recovery = "", nil
	if err := m.Save(u); err != nil {
		return "", err
	}
	m.Store.Log(store.LevelWarn, store.KindLogin, "Zugang auf der Kommandozeile zurückgesetzt, alle Geräte abgemeldet")
	return u.Username, m.LogoutAll("")
}

func totpCode(secret string, step int64) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	v := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	return fmt.Sprintf("%06d", v%1000000), nil
}

func (m *Manager) checkTOTP(secret, code string, now time.Time) bool {
	step := now.Unix() / 30
	for s := step - 1; s <= step+1; s++ {
		want, err := totpCode(secret, s)
		if err != nil || subtle.ConstantTimeCompare([]byte(want), []byte(code)) != 1 {
			continue
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if s <= m.lastStep {
			return false
		}
		m.lastStep = s
		return true
	}
	return false
}

const (
	maxWaiting    = 8  // attempts of one key that may queue
	maxWaitingAll = 64 // attempts of all keys together
)

// Limiter locks out a key with exponentially growing delays.
type Limiter struct {
	mu      sync.Mutex
	keys    map[string]*entry
	turns   map[string]*turn
	waiting int
}

// turn lets the attempts of one key through one at a time.
type turn struct {
	slot  chan struct{}
	users int
}

// IPKey groups addresses for the limiter: whoever has one IPv6 address usually
// has a whole /64 of them.
func IPKey(host string) string {
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String()
	}
	p, _ := ip.Prefix(64)
	return p.String()
}

// Enter starts an attempt. Attempts of the same key run one after the other, so
// a burst cannot slip through before the first failure is counted. A positive
// wait means the attempt is refused; otherwise leave has to be called once the
// result has been reported with Fail or Success.
func (l *Limiter) Enter(key string) (leave func(), wait time.Duration) {
	l.mu.Lock()
	t := l.turns[key]
	if t == nil {
		t = &turn{slot: make(chan struct{}, 1)}
		l.turns[key] = t
	}
	if t.users >= maxWaiting || l.waiting >= maxWaitingAll {
		if t.users == 0 {
			delete(l.turns, key)
		}
		l.mu.Unlock()
		return nil, time.Second
	}
	t.users++
	l.waiting++
	l.mu.Unlock()
	t.slot <- struct{}{}
	leave = func() {
		<-t.slot
		l.mu.Lock()
		defer l.mu.Unlock()
		l.waiting--
		if t.users--; t.users == 0 {
			delete(l.turns, key)
		}
	}
	if wait = l.Blocked(key); wait > 0 {
		leave()
		return nil, wait
	}
	return leave, 0
}

type entry struct {
	fails int
	until time.Time
	last  time.Time
}

// NewLimiter creates a limiter.
func NewLimiter() *Limiter { return &Limiter{keys: map[string]*entry{}, turns: map[string]*turn{}} }

// Blocked returns how long a key must still wait.
func (l *Limiter) Blocked(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.keys[key]; ok {
		return max(0, time.Until(e.until))
	}
	return 0
}

// Fail counts a failed attempt. It reports true when this one locks the key for
// the first time.
func (l *Limiter) Fail(key string) (locked bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	for k, e := range l.keys {
		if now.Sub(e.last) > time.Hour {
			delete(l.keys, k)
		}
	}
	e, ok := l.keys[key]
	if !ok {
		e = &entry{}
		l.keys[key] = e
	}
	e.fails++
	e.last = now
	if e.fails > freeTries {
		e.until = now.Add(min(time.Second<<min(e.fails-freeTries, 10), maxLock))
	}
	return e.fails == freeTries+1
}

// Success clears a key.
func (l *Limiter) Success(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.keys, key)
}
