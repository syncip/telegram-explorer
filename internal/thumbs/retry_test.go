package thumbs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"testing"

	"telegram-explorer/internal/store"
	"telegram-explorer/internal/vault"
)

// TestMain lets the test binary stand in for ffmpeg: it reads its input and
// then fails, as ffmpeg does with a broken connection or a damaged video.
func TestMain(m *testing.M) {
	if os.Getenv("THUMBS_FAKE_FFMPEG") == "1" {
		if i := slices.Index(os.Args, "-i"); i > 0 && i+1 < len(os.Args) {
			if res, err := http.Get(os.Args[i+1]); err == nil {
				io.Copy(io.Discard, res.Body)
				res.Body.Close()
			}
		}
		os.Exit(1)
	}
	os.Exit(m.Run())
}

type fakeSource struct {
	*bytes.Reader
	err error
}

func (s fakeSource) Read(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	return s.Reader.Read(p)
}

func (fakeSource) Close() error { return nil }

// A failed download is tried again later, a damaged video is not.
func TestVideoReadError(t *testing.T) {
	t.Setenv("THUMBS_FAKE_FFMPEG", "1")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	offline := errors.New("offline")
	src := fakeSource{bytes.NewReader([]byte("not a video")), offline}
	m := &Maker{Dir: t.TempDir(), FFmpeg: self, Vault: func() *vault.Vault { return nil },
		Open: func(context.Context, *store.Node) (Source, error) { return src, nil }}
	n := &store.Node{ID: 7, Name: "clip.mp4", Mime: "video/mp4", Size: 11}

	if _, err := m.Get(context.Background(), n); !errors.Is(err, offline) {
		t.Fatalf("read error: %v", err)
	}
	if _, err := os.Stat(m.none(n)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read error was remembered: %v", err)
	}
	src.err = nil
	if _, err := m.Get(context.Background(), n); !errors.Is(err, ErrNone) {
		t.Fatalf("damaged video: %v", err)
	}
	if _, err := os.Stat(m.none(n)); err != nil {
		t.Fatalf("damaged video was not remembered: %v", err)
	}
}
