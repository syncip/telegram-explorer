package auth

import (
	"crypto/ed25519"
	"crypto/rand"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"telegram-explorer/internal/store"
)

func newManager(t *testing.T) *Manager {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "meta.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m := New(st)
	hash, _ := HashPassword("kennwort123")
	if err := m.Save(&User{Username: "martin", Password: hash}); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestLimiterStopsBurst(t *testing.T) {
	l := NewLimiter()
	var checked atomic.Int64
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			leave, wait := l.Enter("ip")
			if wait > 0 {
				return
			}
			defer leave()
			checked.Add(1)
			time.Sleep(time.Millisecond)
			l.Fail("ip")
		})
	}
	wg.Wait()
	if n := checked.Load(); n == 0 || n > freeTries+1 {
		t.Fatalf("%d attempts got through", n)
	}
	if len(l.turns) != 0 || l.waiting != 0 {
		t.Fatalf("leftovers: %d turns, %d waiting", len(l.turns), l.waiting)
	}
}

func TestIPKey(t *testing.T) {
	for in, want := range map[string]string{
		"192.0.2.7":           "192.0.2.7",
		"::ffff:192.0.2.7":    "192.0.2.7",
		"2001:db8:1:2:3::4":   "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::": "2001:db8:1:2::/64",
		"unsinn":              "unsinn",
	} {
		if got := IPKey(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestRecoveryCodes(t *testing.T) {
	m := newManager(t)
	secret, _, err := m.BeginTOTP()
	if err != nil {
		t.Fatal(err)
	}
	code, _ := totpCode(secret, time.Now().Unix()/30)
	codes, err := m.ConfirmTOTP(code)
	if err != nil || len(codes) != recoveryCodes {
		t.Fatalf("%v %v", codes, err)
	}
	if u, _ := m.User(); strings.Contains(strings.Join(u.Recovery, ""), strings.ReplaceAll(codes[0], "-", "")) {
		t.Fatal("codes are stored readable")
	}
	if _, err := m.Login("martin", "kennwort123", "", Device{}); err != ErrInvalid {
		t.Fatalf("without a code: %v", err)
	}
	if _, err := m.Login("martin", "falsch", codes[0], Device{}); err != ErrInvalid {
		t.Fatalf("wrong password: %v", err)
	}
	// A wrong password must not use the code up, and the app sends digits only.
	if _, err := m.Login("martin", "kennwort123", strings.ReplaceAll(codes[0], "-", ""), Device{}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Login("martin", "kennwort123", codes[0], Device{}); err != ErrInvalid {
		t.Fatalf("used twice: %v", err)
	}
	if u, _ := m.User(); len(u.Recovery) != recoveryCodes-1 {
		t.Fatalf("%d codes left", len(u.Recovery))
	}
}

func TestResetLogin(t *testing.T) {
	m := newManager(t)
	u, _ := m.User()
	u.TOTP, u.SFTP = "GEZDGNBVGY3TQOJQ", "bleibt"
	m.Save(u)
	token, err := m.NewSession(Device{})
	if err != nil {
		t.Fatal(err)
	}
	if name, err := m.ResetLogin("neueskennwort"); err != nil || name != "martin" {
		t.Fatal(name, err)
	}
	if m.ValidSession(token) {
		t.Fatal("old session still works")
	}
	if _, err := m.Login("martin", "neueskennwort", "", Device{}); err != nil {
		t.Fatal(err)
	}
	if u, _ := m.User(); u.SFTP != "bleibt" {
		t.Fatal("reset touched other settings")
	}
}

func TestSFTPKeys(t *testing.T) {
	m := newManager(t)
	key := func() ssh.PublicKey {
		pub, _, _ := ed25519.GenerateKey(rand.Reader)
		k, _ := ssh.NewPublicKey(pub)
		return k
	}
	mine, other := key(), key()
	if m.CheckSFTPKey("martin", mine) || m.SFTPEnabled() {
		t.Fatal("no key is set yet")
	}
	u, _ := m.User()
	u.SFTPKeys = "# Laptop\n" + string(ssh.MarshalAuthorizedKey(mine))
	m.Save(u)
	if !m.SFTPEnabled() || !m.CheckSFTPKey("martin", mine) || m.CheckSFTPKey("martin", other) || m.CheckSFTPKey("eva", mine) {
		t.Fatal("wrong key check")
	}
	if _, err := ParseKeys("ssh-ed25519 kaputt"); err == nil {
		t.Fatal("broken key accepted")
	}
}
