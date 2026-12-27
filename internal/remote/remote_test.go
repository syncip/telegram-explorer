package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"telegram-explorer/internal/store"
)

func kinds(t *testing.T, run func(t *testing.T, dir string, c Config)) {
	for name, start := range map[string]func(*testing.T, string) Config{KindSFTP: sftpServer, KindFTP: ftpServer, "ftps": ftpsServer, KindWebDAV: webdavServer} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			c := start(t, dir)
			if name == KindSFTP || name == "ftps" {
				c.Trust = trustOf(t, c)
			}
			run(t, dir, c)
		})
	}
}

// trustOf asks for the host key like the first visit does.
func trustOf(t *testing.T, c Config) string {
	t.Helper()
	f := dial(t, c)
	_, err := f.List(t.Context(), "/")
	var trust *TrustError
	if !errors.As(err, &trust) || trust.Changed {
		t.Fatalf("an unknown host key must be shown first, got %v", err)
	}
	return trust.Fingerprint
}

func dial(t *testing.T, c Config) FS {
	t.Helper()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	f, err := Dial(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func content(t *testing.T, f FS, p string, off int64) []byte {
	t.Helper()
	r, err := f.Read(t.Context(), p, off)
	must(t, err)
	defer r.Close()
	data, err := io.ReadAll(r)
	must(t, err)
	return data
}

func TestFileSystem(t *testing.T) {
	kinds(t, func(t *testing.T, dir string, c Config) {
		ctx := t.Context()
		f := dial(t, c)
		must(t, f.Mkdir(ctx, "/Fotos & Filme"))
		data := make([]byte, 3<<20+17)
		rand.Read(data)
		const p = "/Fotos & Filme/Größe 100% #1 +äß.bin"
		mtime := time.Date(2024, 5, 6, 7, 8, 10, 0, time.UTC).Unix()
		must(t, f.Write(ctx, p, bytes.NewReader(data), int64(len(data)), mtime))

		list, err := f.List(ctx, "/Fotos & Filme")
		must(t, err)
		if len(list) != 1 || list[0].Name != filepath.Base(p) || list[0].Size != int64(len(data)) || list[0].IsDir {
			t.Fatalf("list: %+v", list)
		}
		e, err := f.Stat(ctx, p)
		must(t, err)
		if e.Size != int64(len(data)) || e.IsDir {
			t.Fatalf("stat: %+v", e)
		}
		if c.Kind != KindWebDAV && !near(e.MTime, mtime) {
			t.Errorf("modification time %d, want %d", e.MTime, mtime)
		}
		if !bytes.Equal(content(t, f, p, 0), data) || !bytes.Equal(content(t, f, p, 1<<20+5), data[1<<20+5:]) {
			t.Fatal("content differs")
		}

		// Overwriting replaces, a failed upload leaves the old file alone.
		must(t, f.Write(ctx, p, strings.NewReader("neu"), 3, 0))
		if err := f.Write(ctx, p, io.MultiReader(strings.NewReader("ka"), broken{}), 10, 0); err == nil {
			t.Error("a broken upload must fail")
		}
		if err := f.Write(ctx, p, strings.NewReader("kurz"), 10, 0); err == nil {
			t.Error("an upload that ends early must fail")
		}
		if got := content(t, f, p, 0); string(got) != "neu" {
			t.Errorf("after failed uploads: %q", got)
		}
		if left, _ := filepath.Glob(filepath.Join(dir, "Fotos & Filme", tempPrefix+"*")); len(left) != 0 {
			t.Errorf("left behind: %v", left)
		}

		must(t, f.Rename(ctx, p, "/b.bin"))
		must(t, f.Write(ctx, "/c.bin", strings.NewReader("c"), 1, 0))
		if err := f.Rename(ctx, "/b.bin", "/c.bin"); !errors.Is(err, store.ErrExists) {
			t.Errorf("renaming onto an existing file: %v", err)
		}
		must(t, f.Mkdir(ctx, "/Fotos & Filme/tief"))
		must(t, f.Write(ctx, "/Fotos & Filme/tief/x", strings.NewReader("x"), 1, 0))
		must(t, f.Write(ctx, "/Fotos & Filme/leer", strings.NewReader(""), 0, 0))
		must(t, f.Rename(ctx, "/Fotos & Filme", "/Neu"))
		if got := content(t, f, "/Neu/tief/x", 0); string(got) != "x" {
			t.Errorf("after renaming the folder: %q", got)
		}
		if err := f.Mkdir(ctx, "/Neu"); !errors.Is(err, store.ErrExists) {
			t.Errorf("creating a folder twice: %v", err)
		}
		must(t, f.Remove(ctx, "/Neu"))
		must(t, f.Remove(ctx, "/b.bin"))
		for _, gone := range []string{"/Neu", "/b.bin", "/nie/da"} {
			if _, err := f.Stat(ctx, gone); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("stat %s: %v", gone, err)
			}
		}
		if _, err := f.List(ctx, "/Neu"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("list of a removed folder: %v", err)
		}
		if _, err := f.Read(ctx, "/b.bin", 0); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("read of a removed file: %v", err)
		}
	})
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, errors.New("weg") }

func TestParallel(t *testing.T) {
	kinds(t, func(t *testing.T, _ string, c Config) {
		f := dial(t, c)
		var wg sync.WaitGroup
		for i := range 24 {
			wg.Go(func() {
				p := "/" + strings.Repeat("x", i+1)
				data := bytes.Repeat([]byte{byte(i)}, 200<<10+i)
				if err := f.Write(t.Context(), p, bytes.NewReader(data), int64(len(data)), 0); err != nil {
					t.Error(err)
					return
				}
				r, err := f.Read(t.Context(), p, 0)
				if err != nil {
					t.Error(err)
					return
				}
				got, err := io.ReadAll(r)
				r.Close()
				if err != nil || !bytes.Equal(got, data) {
					t.Errorf("%s: %d bytes, %v", p, len(got), err)
				}
			})
		}
		wg.Wait()
		list, err := f.List(t.Context(), "/")
		must(t, err)
		if len(list) != 24 {
			t.Errorf("%d files, want 24", len(list))
		}
	})
}

// A download that nobody finishes must not block the connection for others.
func TestAbandonedRead(t *testing.T) {
	kinds(t, func(t *testing.T, _ string, c Config) {
		f := dial(t, c)
		data := make([]byte, 8<<20)
		must(t, f.Write(t.Context(), "/groß", bytes.NewReader(data), int64(len(data)), 0))
		for range 8 {
			ctx, cancel := context.WithCancel(t.Context())
			r, err := f.Read(ctx, "/groß", 0)
			must(t, err)
			io.ReadFull(r, make([]byte, 100))
			cancel()
			r.Close()
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if _, err := f.Stat(ctx, "/groß"); err != nil {
			t.Fatal(err)
		}
	})
}

func TestWrongPassword(t *testing.T) {
	kinds(t, func(t *testing.T, _ string, c Config) {
		c.Password = "falsch"
		f := dial(t, c)
		if _, err := f.List(t.Context(), "/"); !errors.Is(err, ErrAuth) {
			t.Errorf("got %v", err)
		}
	})
}

func TestUnreachable(t *testing.T) {
	l := listen(t)
	addr := l.Addr().String()
	l.Close()
	host, port, _ := strings.Cut(addr, ":")
	n := 0
	for _, d := range port {
		n = n*10 + int(d-'0')
	}
	for _, c := range []Config{
		{Kind: KindSFTP, Host: host, Port: n, User: "x"}, {Kind: KindFTP, Host: host, Port: n}, {Kind: KindWebDAV, URL: "http://" + addr},
	} {
		f := dial(t, c)
		if _, err := f.List(t.Context(), "/"); !errors.Is(err, ErrOffline) {
			t.Errorf("%s: %v", c.Kind, err)
		}
	}
}

// Another host key than the confirmed one must stop the login.
func TestChangedHostKey(t *testing.T) {
	c := sftpServer(t, t.TempDir())
	c.Trust = "ssh-ed25519 SHA256:anders"
	f := dial(t, c)
	_, err := f.List(t.Context(), "/")
	var trust *TrustError
	if !errors.As(err, &trust) || !trust.Changed {
		t.Errorf("got %v", err)
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{"": "/", "a": "/a", "/a/../../b": "/b", "/a//b/": "/a/b", "..": "/"} {
		if got, err := Clean(in); err != nil || got != want {
			t.Errorf("Clean(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := Clean("a\r\nDELE b"); err == nil {
		t.Error("line breaks must be refused")
	}
}

func TestRef(t *testing.T) {
	for in, want := range map[string]Ref{"12": {Node: 12}, "r3:/a: b": {Remote: 3, Path: "/a: b"}, "r3:a/../..": {Remote: 3, Path: "/"}} {
		got, err := ParseRef(in)
		if err != nil || got != want {
			t.Errorf("ParseRef(%q) = %+v, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "0", "-1", "r", "r:/", "rx:/a", "r3", "r-1:/"} {
		if ref, err := ParseRef(in); err == nil {
			t.Errorf("ParseRef(%q) = %+v", in, ref)
		}
	}
}

// Uploads close an encrypted data connection in their own way, also an empty
// one that never sent anything.
func TestFTPSUploadEnd(t *testing.T) {
	dir := t.TempDir()
	c := ftpsServer(t, dir)
	c.Trust = trustOf(t, c)
	f := dial(t, c)
	for i, size := range []int{0, 1, 4 << 20} {
		name := fmt.Sprintf("/%d.bin", i)
		if err := f.Write(t.Context(), name, bytes.NewReader(make([]byte, size)), int64(size), 0); err != nil {
			t.Fatalf("%d bytes: %v", size, err)
		}
		if e, err := f.Stat(t.Context(), name); err != nil || e.Size != int64(size) {
			t.Fatalf("%d bytes arrived as %d: %v", size, e.Size, err)
		}
	}
}
