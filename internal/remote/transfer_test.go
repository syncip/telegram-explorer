package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"telegram-explorer/internal/files"
	"telegram-explorer/internal/store"
	"telegram-explorer/internal/vault"
)

type world struct {
	*Manager
	st  *store.Store
	dir map[string]string
	id  map[string]int64
}

// newWorld is a server with one storage of each kind.
func newWorld(t *testing.T, run bool) *world {
	t.Helper()
	data := t.TempDir()
	st, err := store.Open(filepath.Join(data, "telex.db"))
	must(t, err)
	t.Cleanup(func() { st.Close() })
	backend, err := files.NewLocalBackend(filepath.Join(data, "blobs"))
	must(t, err)
	e, err := files.New(st, backend, data)
	must(t, err)
	v, _, err := vault.Create("langes geheimnis")
	must(t, err)
	e.SetVault(v)
	w := &world{Manager: New(e), st: st, dir: map[string]string{}, id: map[string]int64{}}
	for kind, start := range map[string]func(*testing.T, string) Config{KindSFTP: sftpServer, KindFTP: ftpServer, KindWebDAV: webdavServer} {
		w.dir[kind] = t.TempDir()
		c := start(t, w.dir[kind])
		if kind == KindSFTP {
			c.Trust = trustOf(t, c)
		}
		info, err := w.Add(t.Context(), Input{Config: c, Name: kind})
		must(t, err)
		w.id[kind] = info.ID
	}
	if run {
		ctx, cancel := context.WithCancel(context.Background())
		e.Start(ctx)
		w.Start(ctx)
		t.Cleanup(func() { cancel(); time.Sleep(100 * time.Millisecond) })
	}
	return w
}

func (w *world) ref(kind, p string) Ref { return Ref{Remote: w.id[kind], Path: p} }

func (w *world) idle(t *testing.T) {
	t.Helper()
	for range 400 {
		list, err := w.Transfers()
		must(t, err)
		open := 0
		for _, x := range list {
			if x.State == store.StatePending {
				open++
			}
		}
		if open == 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	list, _ := w.st.Transfers()
	for _, x := range list {
		t.Logf("%+v", x)
	}
	t.Fatal("transfers did not finish")
}

func write(t *testing.T, p string, data []byte) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(t, os.WriteFile(p, data, 0o644))
}

func TestTransferRound(t *testing.T) {
	w := newWorld(t, true)
	big := make([]byte, 5<<20+3)
	rand.Read(big)
	write(t, filepath.Join(w.dir[KindSFTP], "Urlaub", "a.bin"), big)
	write(t, filepath.Join(w.dir[KindSFTP], "Urlaub", "tief", "b.txt"), []byte("hallo"))
	must(t, os.MkdirAll(filepath.Join(w.dir[KindSFTP], "Urlaub", "leer"), 0o755))

	// SFTP -> Telegram -> WebDAV -> FTP, the last step as a move.
	_, err := w.Send(t.Context(), []Ref{w.ref(KindSFTP, "/Urlaub")}, Ref{Node: store.RootID}, false)
	must(t, err)
	w.idle(t)
	n, err := w.st.Child(store.RootID, "Urlaub")
	must(t, err)
	_, err = w.Send(t.Context(), []Ref{{Node: n.ID}}, w.ref(KindWebDAV, "/"), false)
	must(t, err)
	w.idle(t)
	_, err = w.Send(t.Context(), []Ref{w.ref(KindWebDAV, "/Urlaub")}, w.ref(KindFTP, "/"), true)
	must(t, err)
	w.idle(t)

	got, err := os.ReadFile(filepath.Join(w.dir[KindFTP], "Urlaub", "a.bin"))
	if err != nil || !bytes.Equal(got, big) {
		t.Fatalf("a.bin: %d bytes, %v", len(got), err)
	}
	if got, _ := os.ReadFile(filepath.Join(w.dir[KindFTP], "Urlaub", "tief", "b.txt")); string(got) != "hallo" {
		t.Errorf("b.txt: %q", got)
	}
	if i, err := os.Stat(filepath.Join(w.dir[KindFTP], "Urlaub", "leer")); err != nil || !i.IsDir() {
		t.Errorf("the empty folder is missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.dir[KindWebDAV], "Urlaub")); !os.IsNotExist(err) {
		t.Errorf("the original of a move is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.dir[KindSFTP], "Urlaub", "a.bin")); err != nil {
		t.Errorf("a copy must keep the original: %v", err)
	}
	if list, _ := w.st.Transfers(); len(list) != 0 {
		t.Errorf("left in the queue: %+v", list[0])
	}

	// A second copy gets a name of its own.
	_, err = w.Send(t.Context(), []Ref{w.ref(KindSFTP, "/Urlaub")}, w.ref(KindFTP, "/"), false)
	must(t, err)
	w.idle(t)
	if _, err := os.Stat(filepath.Join(w.dir[KindFTP], "Urlaub (2)", "a.bin")); err != nil {
		t.Error(err)
	}
}

func TestUploadTransfer(t *testing.T) {
	w := newWorld(t, true)
	for kind := range w.dir {
		stage := w.Engine.StagePath("test-" + kind)
		write(t, stage, []byte("inhalt"))
		write(t, filepath.Join(w.dir[kind], "alt.txt"), []byte("alt"))
		_, err := w.SendUpload(stage, w.ref(kind, "/"), "alt.txt", 6, 0, true)
		must(t, err)
	}
	w.idle(t)
	for kind := range w.dir {
		if got, _ := os.ReadFile(filepath.Join(w.dir[kind], "alt.txt")); string(got) != "inhalt" {
			t.Errorf("%s: %q", kind, got)
		}
		if _, err := os.Stat(w.Engine.StagePath("test-" + kind)); !os.IsNotExist(err) {
			t.Errorf("%s: the stage file is still there", kind)
		}
	}
	// Without the permission to overwrite, a file that turned up stays.
	stage := w.Engine.StagePath("zwei")
	write(t, stage, []byte("fremd!!"))
	x, err := w.SendUpload(stage, w.ref(KindSFTP, "/"), "alt.txt", 7, 0, false)
	must(t, err)
	w.idle(t)
	if got, _ := os.ReadFile(filepath.Join(w.dir[KindSFTP], "alt.txt")); string(got) != "inhalt" {
		t.Errorf("overwritten: %q", got)
	}
	if x, err = w.st.Transfer(x.ID); err != nil || x.State != store.StateFailed {
		t.Errorf("must fail: %+v %v", x, err)
	}
	must(t, w.CancelTransfer(x.ID))
	if _, err := os.Stat(stage); !os.IsNotExist(err) {
		t.Error("cancelling must remove the stage file")
	}
}

// A move may only delete what has been copied.
func TestMoveKeepsChangedOriginal(t *testing.T) {
	w := newWorld(t, false)
	dir := filepath.Join(w.dir[KindSFTP], "Ordner")
	write(t, filepath.Join(dir, "a"), []byte("a"))
	list, err := w.Send(t.Context(), []Ref{w.ref(KindSFTP, "/Ordner")}, w.ref(KindFTP, "/"), true)
	must(t, err)
	f, err := w.FS(w.id[KindSFTP])
	must(t, err)
	from := &growing{fsSource{f, "/Ordner"}, func() { write(t, filepath.Join(dir, "spät"), []byte("neu")) }}
	items, err := from.items(t.Context())
	must(t, err)
	now, err := from.items(t.Context())
	must(t, err)
	if sameItems(items, now) {
		t.Fatal("the added file went unnoticed")
	}
	must(t, os.Remove(filepath.Join(dir, "spät")))
	must(t, w.transfer(t.Context(), list[0], &running{}))
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("unchanged originals go: %v", err)
	}
}

// growing changes the source after it was listed.
type growing struct {
	fsSource
	then func()
}

func (g *growing) items(ctx context.Context) ([]item, error) {
	list, err := g.fsSource.items(ctx)
	g.then()
	return list, err
}

// After a restart an attempt continues where the last one stopped.
func TestResume(t *testing.T) {
	w := newWorld(t, false)
	write(t, filepath.Join(w.dir[KindSFTP], "O", "a"), []byte("aaaa"))
	write(t, filepath.Join(w.dir[KindSFTP], "O", "b"), []byte("bbbb"))
	list, err := w.Send(t.Context(), []Ref{w.ref(KindSFTP, "/O")}, w.ref(KindWebDAV, "/"), false)
	must(t, err)
	write(t, filepath.Join(w.dir[KindWebDAV], "O", "a"), []byte("aaaa"))
	must(t, w.transfer(t.Context(), list[0], &running{}))
	if got, _ := os.ReadFile(filepath.Join(w.dir[KindWebDAV], "O", "b")); string(got) != "bbbb" {
		t.Errorf("b: %q", got)
	}
	// The same size alone is not enough.
	foreign := filepath.Join(w.dir[KindWebDAV], "O", "a")
	write(t, foreign, []byte("frem"))
	old := time.Now().Add(-time.Hour)
	must(t, os.Chtimes(foreign, old, old))
	if err := w.transfer(t.Context(), list[0], &running{}); !errors.Is(err, store.ErrExists) {
		t.Errorf("a foreign file with the same size: %v", err)
	}
}

func TestSendRefuses(t *testing.T) {
	w := newWorld(t, false)
	write(t, filepath.Join(w.dir[KindSFTP], "O", "u", "a"), []byte("a"))
	for _, c := range []struct{ src, dst Ref }{
		{w.ref(KindSFTP, "/O"), w.ref(KindSFTP, "/O")},
		{w.ref(KindSFTP, "/O"), w.ref(KindSFTP, "/O/u")},
		{w.ref(KindSFTP, "/"), w.ref(KindFTP, "/")},
		{w.ref(KindSFTP, "/fehlt"), w.ref(KindFTP, "/")},
		{Ref{Node: store.RootID}, w.ref(KindFTP, "/")},
		{w.ref(KindSFTP, "/O"), Ref{Remote: 99, Path: "/"}},
	} {
		if _, err := w.Send(t.Context(), []Ref{c.src}, c.dst, false); err == nil {
			t.Errorf("%v -> %v was accepted", c.src, c.dst)
		}
	}
	if list, _ := w.st.Transfers(); len(list) != 0 {
		t.Errorf("%d transfers queued", len(list))
	}
}

func TestSecrets(t *testing.T) {
	w := newWorld(t, false)
	id := w.id[KindFTP]
	r, err := w.st.Remote(id)
	must(t, err)
	if bytes.Contains(r.Config, []byte(testPass)) || bytes.Contains(r.Config, []byte(testUser)) {
		t.Error("the settings are stored in the clear")
	}
	info, err := w.Info(id)
	must(t, err)
	in := Input{Name: "Neu", Config: Config{Host: info.Host, Port: info.Port, User: info.User}}
	if info, err = w.Update(t.Context(), id, in); err != nil || info.Name != "Neu" || !info.HasPass {
		t.Fatalf("renaming keeps the password: %+v %v", info, err)
	}
	// The stored password must not go to another server.
	in.Host = "localhost"
	if _, err := w.Update(t.Context(), id, in); err == nil || !strings.Contains(err.Error(), "neu eingeben") {
		t.Errorf("another host without a password: %v", err)
	}

	must(t, w.Delete(id))
	if _, err := w.FS(id); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("after deleting: %v", err)
	}
}

func TestReader(t *testing.T) {
	w := newWorld(t, false)
	data := make([]byte, 1<<20)
	rand.Read(data)
	for kind := range w.dir {
		write(t, filepath.Join(w.dir[kind], "f"), data)
		f, err := w.FS(w.id[kind])
		must(t, err)
		r := w.Open(t.Context(), f, "/f", int64(len(data)))
		for _, off := range []int64{500000, 0, 1048000} {
			_, err := r.Seek(off, io.SeekStart)
			must(t, err)
			got := make([]byte, 500)
			_, err = io.ReadFull(r, got)
			must(t, err)
			if !bytes.Equal(got, data[off:off+500]) {
				t.Errorf("%s: wrong data at %d", kind, off)
			}
		}
		must(t, r.Close())
	}
}
