package remote

import (
	"context"
	"errors"
	"io"
	"path"
	"sync"
	"time"
)

const walkers = 4

// Walk visits everything below a folder, level by level and several folders at
// a time. visit is never called concurrently; returning false ends the walk.
func Walk(ctx context.Context, f FS, root string, visit func(p string, e Entry) bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	level := []string{root}
	for len(level) > 0 {
		var (
			mu    sync.Mutex
			wg    sync.WaitGroup
			next  []string
			first error
			done  bool
			slots = make(chan struct{}, walkers)
		)
		for _, dir := range level {
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				list, err := f.List(ctx, dir)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					if first == nil && !done {
						first = err
						cancel()
					}
					return
				}
				for _, e := range list {
					if done || first != nil {
						return
					}
					p := path.Join(dir, e.Name)
					if !visit(p, e) {
						done = true
						cancel()
						return
					}
					if e.IsDir && !e.Link {
						next = append(next, p)
					}
				}
			})
		}
		wg.Wait()
		if first != nil || done {
			return first
		}
		level = next
	}
	return nil
}

// Reader reads a file with seeking, as http.ServeContent wants it. It opens the
// file with the first Read, so a HEAD request transfers nothing.
type Reader struct {
	ctx     context.Context
	fs      FS
	path    string
	size    int64
	pos, at int64
	body    io.ReadCloser
	release func()
}

// Open prepares a file for reading.
func (m *Manager) Open(ctx context.Context, f FS, p string, size int64) *Reader {
	return &Reader{ctx: ctx, fs: f, path: p, size: size, release: m.Engine.Hold()}
}

func (r *Reader) Read(b []byte) (int, error) {
	if r.pos >= r.size {
		return 0, io.EOF
	}
	if r.body != nil && r.at != r.pos {
		r.body.Close()
		r.body = nil
	}
	if err := r.Prepare(); err != nil {
		return 0, err
	}
	if rest := r.size - r.pos; int64(len(b)) > rest {
		b = b[:rest]
	}
	n, err := r.body.Read(b)
	r.pos += int64(n)
	r.at = r.pos
	if err == io.EOF && r.pos < r.size {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// Seek implements io.Seeker.
func (r *Reader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += r.pos
	case io.SeekEnd:
		offset += r.size
	}
	if offset < 0 {
		return 0, errors.New("ungültige Position")
	}
	r.pos = offset
	return offset, nil
}

// Close ends the transfer.
func (r *Reader) Close() error {
	r.release()
	if r.body != nil {
		return r.body.Close()
	}
	return nil
}

// Ages of modification times that count as the same: FTP and WebDAV servers
// round them.
const sameTime = 2 * time.Second

func near(a, b int64) bool {
	d := time.Duration(a-b) * time.Second
	return d <= sameTime && d >= -sameTime
}

// Prepare opens the file at the current position, to see an error early.
func (r *Reader) Prepare() error {
	if r.body != nil || r.pos >= r.size {
		return nil
	}
	body, err := r.fs.Read(r.ctx, r.path, r.pos)
	if err != nil {
		return err
	}
	r.body, r.at = body, r.pos
	return nil
}
