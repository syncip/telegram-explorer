package vault

import (
	"bufio"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"golang.org/x/crypto/chacha20poly1305"
)

// A full backup can be larger than memory, so it is encrypted as a stream:
//
//	magic | u32 len | vault header | u32 len | stream key sealed by the master key |
//	frames of (u32 length, high bit set on the last frame | sealed chunk)
//
// Each chunk is bound to its number and to whether it is the last one, so
// frames cannot be reordered, dropped or cut off unnoticed.
const (
	streamMagic = "TELEXFB1"
	streamChunk = 1 << 20
	lastFrame   = 1 << 31
)

// IsStreamBackup tells a full backup from the older database-only backup by
// its first bytes.
func IsStreamBackup(prefix []byte) bool {
	return len(prefix) >= len(streamMagic) && string(prefix[:len(streamMagic)]) == streamMagic
}

type streamWriter struct {
	w    io.Writer
	aead cipher.AEAD
	buf  []byte
	n    uint64
	err  error
}

// NewStreamBackup encrypts everything written to the returned writer. Close
// writes the last frame; without it the backup does not open.
func (v *Vault) NewStreamBackup(w io.Writer, header []byte) (io.WriteCloser, error) {
	key := make([]byte, chacha20poly1305.KeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	wrapped, err := v.Seal("stream-backup", key)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	head := []byte(streamMagic)
	head = binary.BigEndian.AppendUint32(head, uint32(len(header)))
	head = append(head, header...)
	head = binary.BigEndian.AppendUint32(head, uint32(len(wrapped)))
	head = append(head, wrapped...)
	if _, err := w.Write(head); err != nil {
		return nil, err
	}
	return &streamWriter{w: w, aead: aead, buf: make([]byte, 0, streamChunk)}, nil
}

func streamNonce(n uint64, last bool) ([]byte, []byte) {
	nonce := make([]byte, chacha20poly1305.NonceSize)
	binary.BigEndian.PutUint64(nonce, n)
	ad := []byte{0}
	if last {
		ad[0] = 1
	}
	return nonce, ad
}

func (s *streamWriter) frame(last bool) error {
	nonce, ad := streamNonce(s.n, last)
	sealed := s.aead.Seal(nil, nonce, s.buf, ad)
	size := uint32(len(sealed))
	if last {
		size |= lastFrame
	}
	if _, err := s.w.Write(binary.BigEndian.AppendUint32(nil, size)); err != nil {
		return err
	}
	if _, err := s.w.Write(sealed); err != nil {
		return err
	}
	s.n++
	s.buf = s.buf[:0]
	return nil
}

func (s *streamWriter) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	written := 0
	for len(p) > 0 {
		take := min(len(p), streamChunk-len(s.buf))
		s.buf = append(s.buf, p[:take]...)
		p = p[take:]
		written += take
		if len(s.buf) == streamChunk {
			if s.err = s.frame(false); s.err != nil {
				return written, s.err
			}
		}
	}
	return written, nil
}

func (s *streamWriter) Close() error {
	if s.err != nil {
		return s.err
	}
	s.err = errors.New("backup already closed")
	return s.frame(true)
}

type streamReader struct {
	r    *bufio.Reader
	aead cipher.AEAD
	buf  []byte
	n    uint64
	done bool
}

// OpenStreamBackup checks the passphrase and returns the decrypted content.
// Reading fails with ErrCorrupt if the backup was changed or cut off.
func OpenStreamBackup(r io.Reader, passphrase string) (io.Reader, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	magic := make([]byte, len(streamMagic))
	if _, err := io.ReadFull(br, magic); err != nil || !IsStreamBackup(magic) {
		return nil, errors.New("keine gültige Backup-Datei")
	}
	readPart := func() ([]byte, error) {
		var n uint32
		if err := binary.Read(br, binary.BigEndian, &n); err != nil {
			return nil, errors.New("Backup-Datei ist beschädigt")
		}
		if n > 1<<16 {
			return nil, errors.New("Backup-Datei ist beschädigt")
		}
		b := make([]byte, n)
		if _, err := io.ReadFull(br, b); err != nil {
			return nil, errors.New("Backup-Datei ist beschädigt")
		}
		return b, nil
	}
	header, err := readPart()
	if err != nil {
		return nil, err
	}
	wrapped, err := readPart()
	if err != nil {
		return nil, err
	}
	v, err := Unlock(header, passphrase)
	if err != nil {
		return nil, err
	}
	key, err := v.Open("stream-backup", wrapped)
	if err != nil {
		return nil, ErrCorrupt
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	return &streamReader{r: br, aead: aead}, nil
}

func (s *streamReader) Read(p []byte) (int, error) {
	for len(s.buf) == 0 {
		if s.done {
			return 0, io.EOF
		}
		var size uint32
		if err := binary.Read(s.r, binary.BigEndian, &size); err != nil {
			return 0, fmt.Errorf("Backup ist unvollständig: %w", ErrCorrupt)
		}
		last := size&lastFrame != 0
		size &^= lastFrame
		if size > streamChunk+Overhead {
			return 0, ErrCorrupt
		}
		sealed := make([]byte, size)
		if _, err := io.ReadFull(s.r, sealed); err != nil {
			return 0, fmt.Errorf("Backup ist unvollständig: %w", ErrCorrupt)
		}
		nonce, ad := streamNonce(s.n, last)
		plain, err := s.aead.Open(sealed[:0], nonce, sealed, ad)
		if err != nil {
			return 0, ErrCorrupt
		}
		s.n++
		s.buf = plain
		s.done = last
	}
	n := copy(p, s.buf)
	s.buf = s.buf[n:]
	return n, nil
}
