package thumbs

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestHugeImage(t *testing.T) {
	var buf bytes.Buffer
	png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 4, 4)))
	raw := buf.Bytes()
	if tooLarge(raw) {
		t.Fatal("small image refused")
	}
	// The header claims 60000 x 60000 pixels.
	binary.BigEndian.PutUint32(raw[16:], 60000)
	binary.BigEndian.PutUint32(raw[20:], 60000)
	binary.BigEndian.PutUint32(raw[29:], crc32.ChecksumIEEE(raw[12:29]))
	if !tooLarge(raw) {
		t.Fatal("huge image accepted")
	}
}

func TestRemoveAndSweep(t *testing.T) {
	m := &Maker{Dir: t.TempDir()}
	for _, n := range []string{"1-a.jpg", "11-a.jpg", "2-a.none", "3-a.jpg"} {
		os.WriteFile(filepath.Join(m.Dir, n), nil, 0o600)
	}
	m.Remove(1, 2)
	left, _ := os.ReadDir(m.Dir)
	if len(left) != 2 || left[0].Name() != "11-a.jpg" || left[1].Name() != "3-a.jpg" {
		t.Fatalf("left: %v", left)
	}
	var none *Maker
	none.Remove(1)
}

// The protocol limit must still let ffmpeg read files and the local server.
func TestFFmpeg(t *testing.T) {
	bin := FindFFmpeg()
	if bin == "" {
		t.Skip("ffmpeg is not installed")
	}
	clip := filepath.Join(t.TempDir(), "clip.mp4")
	if out, err := exec.Command(bin, "-loglevel", "error", "-f", "lavfi", "-i", "testsrc=duration=2:size=320x240", clip).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	m := &Maker{FFmpeg: bin}
	if data, err := m.ffmpeg(context.Background(), clip, "1"); err != nil || len(data) == 0 {
		t.Fatalf("file: %v", err)
	}
	f, err := os.Open(clip)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, _ := f.Stat()
	url, stop, err := serve(f, info.ModTime())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if data, err := m.ffmpeg(context.Background(), url, "1"); err != nil || len(data) == 0 {
		t.Fatalf("http: %v", err)
	}
}
