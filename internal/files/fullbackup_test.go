package files

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"telegram-explorer/internal/store"
	"telegram-explorer/internal/vault"
)

func backupEngine(t *testing.T, dir, passphrase string) *Engine {
	t.Helper()
	s, err := store.Open(filepath.Join(dir, "telex.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	b, err := NewLocalBackend(filepath.Join(dir, "local-backend"))
	if err != nil {
		t.Fatal(err)
	}
	e, err := New(s, b, dir)
	if err != nil {
		t.Fatal(err)
	}
	if passphrase != "" {
		v, header, err := vault.Create(passphrase)
		if err != nil {
			t.Fatal(err)
		}
		s.SetSetting("vault", header)
		e.SetVault(v)
	}
	return e
}

func TestFullBackupRoundTrip(t *testing.T) {
	old := t.TempDir()
	e := backupEngine(t, old, "passphrase123")
	// Not started, so the file stays pending with its data on disk only.
	content := bytes.Repeat([]byte("noch nicht bei Telegram "), 100000)
	n := put(t, e, "offen.txt", content, true)
	e.Store.SetSetting("tg_session", []byte("sitzung"))
	os.MkdirAll(filepath.Join(old, "thumbs", "ab"), 0o700)
	os.WriteFile(filepath.Join(old, "thumbs", "ab", "1.jpg"), []byte("vorschau"), 0o600)
	os.MkdirAll(filepath.Join(old, "drafts"), 0o700)
	os.WriteFile(filepath.Join(old, "drafts", "x.json"), []byte(`{"node":1}`), 0o600)
	os.WriteFile(filepath.Join(e.Dir, "in-123.tmp"), []byte("halb empfangen"), 0o600)

	var buf bytes.Buffer
	if err := e.WriteFullBackup(&buf); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf.Bytes(), []byte("noch nicht bei Telegram")) || bytes.Contains(buf.Bytes(), []byte("sitzung")) {
		t.Fatal("backup is not encrypted")
	}
	backup := buf.Bytes()

	fresh := t.TempDir()
	if _, err := UnpackFullBackup(bytes.NewReader(backup), "falsch-falsch", fresh); !errors.Is(err, vault.ErrWrongPassphrase) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	if _, err := UnpackFullBackup(bytes.NewReader(backup[:len(backup)-100]), "passphrase123", fresh); err == nil {
		t.Fatal("cut-off backup was accepted")
	}
	if done, _ := ApplyRestore(fresh); done {
		t.Fatal("a failed unpack must not be applied")
	}
	tampered := bytes.Clone(backup)
	tampered[len(tampered)/2] ^= 1
	if _, err := UnpackFullBackup(bytes.NewReader(tampered), "passphrase123", fresh); err == nil {
		t.Fatal("tampered backup was accepted")
	}

	// The new server has already created its empty database.
	os.WriteFile(filepath.Join(fresh, "telex.db"), []byte("leer"), 0o600)
	m, err := UnpackFullBackup(bytes.NewReader(backup), "passphrase123", fresh)
	if err != nil {
		t.Fatal(err)
	}
	if m.Files < 4 {
		t.Fatalf("manifest lists %d files", m.Files)
	}
	if done, err := ApplyRestore(fresh); err != nil || !done {
		t.Fatalf("apply: %v %v", done, err)
	}
	if _, err := os.Stat(filepath.Join(fresh, RestoreDir)); !os.IsNotExist(err) {
		t.Fatal("restore directory left behind")
	}
	if _, err := os.Stat(filepath.Join(fresh, "stage", "in-123.tmp")); !os.IsNotExist(err) {
		t.Fatal("unfinished transfer was backed up")
	}
	if b, _ := os.ReadFile(filepath.Join(fresh, "thumbs", "ab", "1.jpg")); string(b) != "vorschau" {
		t.Fatal("preview missing")
	}

	e2 := backupEngine(t, fresh, "")
	if raw, _ := e2.Store.Setting("tg_session"); string(raw) != "sitzung" {
		t.Fatal("telegram session missing")
	}
	header, _ := e2.Store.Setting("vault")
	v, err := vault.Unlock(header, "passphrase123")
	if err != nil {
		t.Fatal(err)
	}
	e2.SetVault(v)
	got, err := e2.Store.Get(n.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != store.StatePending || filepath.Dir(got.StagePath) != e2.Dir {
		t.Fatalf("restored node: state %s, stage %s", got.State, got.StagePath)
	}
	data, err := os.ReadFile(got.StagePath)
	if err != nil || !bytes.Equal(data, content) {
		t.Fatal("stage file differs")
	}
}
