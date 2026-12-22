package files

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-explorer/internal/store"
)

func TestRotateBackups(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	var refs []backupRef
	id := 0
	for at := now.Add(-60 * 24 * time.Hour); !at.After(now); at = at.Add(6 * time.Hour) {
		id++
		refs, _ = rotate(append(refs, backupRef{ID: id, At: at.Unix()}), at)
	}
	if len(refs) < 12 || len(refs) > 17 {
		t.Fatalf("%d backups kept", len(refs))
	}
	for i, r := range refs[len(refs)-backupsRecent:] {
		if r.ID != id-backupsRecent+1+i {
			t.Fatalf("latest backups are not kept: %v", refs)
		}
	}
	oldest := now.Sub(time.Unix(refs[0].At, 0))
	if oldest < 21*24*time.Hour || oldest > 36*24*time.Hour {
		t.Fatalf("oldest is %s old", oldest)
	}
	// Many backups on one day must not push out the older ones.
	before := refs[0].ID
	for i := range 20 {
		refs, _ = rotate(append(refs, backupRef{ID: 1000 + i, At: now.Unix() + int64(i)}), now)
	}
	if refs[0].ID != before {
		t.Fatal("a busy day pushed out old backups")
	}
	if got := parseBackups([]byte("[7,8]")); len(got) != 2 || got[1].ID != 8 {
		t.Fatalf("old format: %v", got)
	}
}

func TestBookkeepingIsNoChange(t *testing.T) {
	e := setup(t, nil)
	before, _ := e.Store.FileChanges()
	e.Store.SetSetting("tg_session", []byte("x"))
	e.Store.Log(store.LevelInfo, store.KindSystem, "x")
	if err := e.Backup(context.Background()); err != nil {
		t.Fatal(err)
	}
	if after, _ := e.Store.FileChanges(); after != before {
		t.Fatalf("counted %d changes", after-before)
	}
}

func TestFullDisk(t *testing.T) {
	e := setup(t, nil)
	old := freeSpace
	defer func() { freeSpace = old }()
	if n := e.FreeSpace(); n <= 0 {
		t.Fatalf("free space %d", n)
	}
	freeSpace = func(string) (int64, error) { return reserve + 100, nil }
	if err := e.CheckSpace(100); err != nil {
		t.Fatal(err)
	}
	if err := e.CheckSpace(101); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
	freeSpace = func(string) (int64, error) { return reserve - 1, nil }
	if _, err := e.NewStageFile(); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
}

func TestIdle(t *testing.T) {
	e := setup(t, nil)
	e.Touch()
	later := time.Now().Add(16 * time.Minute)
	if e.idle(later) {
		t.Fatal("locks although it is off")
	}
	e.SetAutoLock(15)
	if e.idle(time.Now()) || !e.idle(later) {
		t.Fatal("wrong idle time")
	}
	n := put(t, e, "a.txt", []byte("hallo"), true)
	if e.idle(later) {
		t.Fatal("locks with a pending upload")
	}
	if err := e.upload(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	n, _ = e.Store.Get(n.ID)
	r, err := e.Open(context.Background(), n)
	if err != nil {
		t.Fatal(err)
	}
	if e.idle(later) {
		t.Fatal("locks during a download")
	}
	r.Close()
	r.Close()
	if !e.idle(later) || e.readers.Load() != 0 {
		t.Fatal("does not lock after the download")
	}
}

type notifyBackend struct {
	*LocalBackend
	mu   sync.Mutex
	sent []string
}

func (b *notifyBackend) Notify(_ context.Context, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sent = append(b.sent, text)
	return nil
}

func TestSweepAndNotify(t *testing.T) {
	old := sweepPause
	sweepPause = 0
	defer func() { sweepPause = old }()
	local, err := NewLocalBackend(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	b := &notifyBackend{LocalBackend: local}
	e := setup(t, b)
	ctx := context.Background()
	e.Notify("aus")
	e.sendNotes(ctx)
	if len(b.sent) != 0 {
		t.Fatal("sent although it is off")
	}
	e.SetNotify(true)

	good := put(t, e, "gut.bin", make([]byte, 10), true)
	lost := put(t, e, "weg.bin", make([]byte, 10), true)
	for _, n := range []*store.Node{good, lost} {
		if err := e.upload(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	e.Store.SetVerify(good.ID, store.VerifyOK, "", "")
	blocks, _ := e.Store.Blocks(lost.ID)
	os.Remove(local.path(blocks[0].MsgID))
	for range 2 {
		if err := e.sweep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	good, _ = e.Store.Get(good.ID)
	lost, _ = e.Store.Get(lost.ID)
	if good.VerifyStatus != store.VerifyOK || lost.VerifyStatus != store.VerifyBad || e.AutoVerifyAt() == 0 {
		t.Fatalf("%q %q", good.VerifyStatus, lost.VerifyStatus)
	}
	e.sendNotes(ctx)
	if len(b.sent) != 1 || strings.Count(b.sent[0], "weg.bin") != 1 || strings.Contains(b.sent[0], "gut.bin") {
		t.Fatalf("messages: %q", b.sent)
	}

	// Nothing found at all is no reason to mark every file as lost.
	blocks, _ = e.Store.Blocks(good.ID)
	os.Remove(local.path(blocks[0].MsgID))
	if err := e.sweep(ctx); err == nil {
		t.Fatal("an unreadable channel must be an error")
	}
	if good, _ = e.Store.Get(good.ID); good.VerifyStatus != store.VerifyOK {
		t.Fatal("marked although the channel was unreadable")
	}
}
