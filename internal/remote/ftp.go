package remote

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jlaffaye/ftp"
)

// ftpConns limits the connections to one server. FTP needs one for every
// transfer, and many servers allow only a few per address.
const ftpConns = 5

type ftpFS struct {
	c     Config
	slots chan struct{}
	tls   *tls.Config

	mu     sync.Mutex
	idle   []*ftpConn
	closed bool
}

type ftpConn struct {
	*ftp.ServerConn
	raw  net.Conn // the control connection
	root string
	used time.Time
}

func newFTP(c Config) *ftpFS {
	f := &ftpFS{c: c, slots: make(chan struct{}, ftpConns)}
	if c.TLS != TLSNone {
		f.tls = tlsConfig(c.Host, c.Trust)
	}
	return f
}

func (f *ftpFS) dial(ctx context.Context) (*ftpConn, error) {
	addr := net.JoinHostPort(f.c.Host, strconv.Itoa(f.c.Port))
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 15 * time.Second}
	raw, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, offline(err)
	}
	first := true
	options := []ftp.DialOption{
		ftp.DialWithShutTimeout(20 * time.Second),
		// The first call is the control connection, the others carry data.
		ftp.DialWithDialFunc(func(network, address string) (net.Conn, error) {
			if first {
				first = false
				if f.c.TLS == TLSImplicit {
					return tls.Client(deadlineConn{raw}, f.tls), nil
				}
				return deadlineConn{raw}, nil
			}
			data, err := dialer.Dial(network, address)
			if err != nil || f.tls == nil {
				return deadlineConn{data}, err
			}
			return &ftpData{Conn: tls.Client(deadlineConn{data}, f.tls), tcp: data}, nil
		}),
	}
	if f.c.TLS == TLSExplicit {
		options = append(options, ftp.DialWithExplicitTLS(f.tls))
	} else if f.c.TLS == TLSImplicit {
		options = append(options, ftp.DialWithTLS(f.tls))
	}
	conn, err := within(ctx, func() { raw.Close() }, func() (*ftpConn, error) {
		sc, err := ftp.Dial(addr, options...)
		if err != nil {
			return nil, err
		}
		user, password := f.c.User, f.c.Password
		if user == "" {
			user, password = "anonymous", "anonymous"
		}
		if err := sc.Login(user, password); err != nil {
			if code(err) == ftp.StatusNotLoggedIn {
				return nil, ErrAuth
			}
			return nil, err
		}
		root := f.c.Path
		if !strings.HasPrefix(root, "/") {
			home, err := sc.CurrentDir()
			if err != nil {
				home = "/"
			}
			root = path.Join("/", home, root)
		}
		return &ftpConn{ServerConn: sc, raw: raw, root: root, used: time.Now()}, nil
	})
	if err != nil {
		raw.Close()
		return nil, offline(err)
	}
	return conn, nil
}

// ftpData is an encrypted data connection. An upload never reads from it, so
// what the server sends on its own (session tickets) stays behind, and closing
// the socket then may reset it. Uploads to pyftpdlib hung until the timeout that
// way. Ending both directions in order works everywhere.
type ftpData struct {
	*tls.Conn
	tcp  net.Conn
	read atomic.Bool
}

const ftpLinger = 5 * time.Second

func (d *ftpData) Read(b []byte) (int, error) {
	d.read.Store(true)
	return d.Conn.Read(b)
}

func (d *ftpData) Close() error {
	if d.read.Load() || d.Conn.CloseWrite() != nil {
		return d.Conn.Close()
	}
	if c, ok := d.tcp.(*net.TCPConn); ok {
		c.CloseWrite()
	}
	d.tcp.SetReadDeadline(time.Now().Add(ftpLinger))
	io.Copy(io.Discard, d.tcp)
	return d.tcp.Close()
}

func code(err error) int {
	var te *textproto.Error
	if errors.As(err, &te) {
		return te.Code
	}
	return 0
}

// get takes a connection out of the pool. It has to go back with put.
func (f *ftpFS) get(ctx context.Context) (*ftpConn, error) {
	select {
	case f.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	for {
		f.mu.Lock()
		if f.closed {
			f.mu.Unlock()
			<-f.slots
			return nil, errors.New("Speicher wurde getrennt")
		}
		var c *ftpConn
		if n := len(f.idle); n > 0 {
			c = f.idle[n-1]
			f.idle = f.idle[:n-1]
		}
		f.mu.Unlock()
		if c == nil {
			c, err := f.dial(ctx)
			if err != nil {
				<-f.slots
			}
			return c, err
		}
		if time.Since(c.used) < idlePing {
			return c, nil
		}
		ping, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err := within(ping, func() { c.raw.Close() }, func() (struct{}, error) { return struct{}{}, c.NoOp() })
		cancel()
		if err == nil {
			return c, nil
		}
		c.raw.Close()
	}
}

// put returns a connection. After an answer from the server it is fine to use
// again, after anything else nobody knows what state it is in.
func (f *ftpFS) put(c *ftpConn, err error) {
	defer func() { <-f.slots }()
	if err != nil && (code(err) == 0 || code(err) == ftp.StatusNotAvailable) {
		c.raw.Close()
		return
	}
	c.used = time.Now()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		c.raw.Close()
		return
	}
	f.idle = append(f.idle, c)
}

func (f *ftpFS) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	for _, c := range f.idle {
		c.raw.Close()
	}
	f.idle = nil
	return nil
}

func ftpErr(p string, err error) error {
	switch c := code(err); {
	case err == nil:
		return nil
	case c == ftp.StatusFileUnavailable:
		var te *textproto.Error
		errors.As(err, &te)
		if msg := strings.ToLower(te.Msg); strings.Contains(msg, "permission") || strings.Contains(msg, "denied") || strings.Contains(msg, "not allowed") {
			return fmt.Errorf("„%s“: %w", path.Base(p), ErrPermission)
		}
		return notFound(p)
	case c == ftp.StatusExceededStorage, c == 452:
		return errors.New("Auf dem Server ist kein Platz mehr")
	case c != 0:
		return fmt.Errorf("Der Server meldet: %w", err)
	}
	var ne net.Error
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.As(err, &ne) {
		return offline(err)
	}
	return err
}

// ftpDo runs a call on a connection of the pool.
func ftpDo[T any](ctx context.Context, f *ftpFS, p string, call func(c *ftpConn, full string) (T, error)) (T, error) {
	c, err := f.get(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	// Errors that do not come from the server itself say nothing about it.
	var own error
	v, err := within(ctx, func() { c.raw.Close() }, func() (T, error) {
		v, err := call(c, path.Join(c.root, p))
		var o ownError
		if errors.As(err, &o) {
			own = o.error
			err = nil
		}
		return v, err
	})
	f.put(c, err)
	if err == nil && own != nil {
		return v, own
	}
	return v, ftpErr(p, err)
}

type ownError struct{ error }

func ftpEntry(e *ftp.Entry) Entry {
	out := Entry{Name: e.Name, IsDir: e.Type == ftp.EntryTypeFolder, Size: int64(e.Size), Link: e.Type == ftp.EntryTypeLink}
	if out.IsDir {
		out.Size = 0
	}
	if e.Time.Unix() > 0 {
		out.MTime = e.Time.Unix()
	}
	return out
}

func (f *ftpFS) List(ctx context.Context, p string) ([]Entry, error) {
	return ftpDo(ctx, f, p, func(c *ftpConn, full string) ([]Entry, error) {
		list, err := c.List(full)
		if err != nil {
			return nil, err
		}
		out := make([]Entry, 0, len(list))
		for _, e := range list {
			// Some servers list whole paths.
			e.Name = path.Base(e.Name)
			if skipName(e.Name) {
				continue
			}
			entry := ftpEntry(e)
			if e.Type == ftp.EntryTypeLink {
				// Only entering it tells whether a link leads to a folder.
				entry.IsDir = c.ChangeDir(path.Join(full, e.Name)) == nil
			}
			out = append(out, entry)
		}
		return out, nil
	})
}

func (f *ftpFS) Stat(ctx context.Context, p string) (Entry, error) {
	if p == "/" {
		return ftpDo(ctx, f, p, func(c *ftpConn, full string) (Entry, error) {
			return Entry{Name: "/", IsDir: true}, c.ChangeDir(full)
		})
	}
	return ftpDo(ctx, f, p, func(c *ftpConn, full string) (Entry, error) { return ftpStat(c, full) })
}

func ftpStat(c *ftpConn, full string) (Entry, error) {
	name := path.Base(full)
	if e, err := c.GetEntry(full); err == nil && e.Type != ftp.EntryTypeLink {
		out := ftpEntry(e)
		out.Name = name
		return out, nil
	} else if err != nil && code(err) == 0 {
		return Entry{}, err
	} else if code(err) == ftp.StatusFileUnavailable {
		return Entry{}, ownError{notFound(full)}
	}
	list, err := c.List(path.Dir(full))
	if err != nil {
		return Entry{}, err
	}
	for _, e := range list {
		if path.Base(e.Name) != name {
			continue
		}
		out := ftpEntry(e)
		out.Name = name
		if e.Type == ftp.EntryTypeLink {
			out.IsDir = c.ChangeDir(full) == nil
			if n, err := c.FileSize(full); err == nil {
				out.Size = n
			}
		}
		return out, nil
	}
	return Entry{}, ownError{notFound(full)}
}

func (f *ftpFS) Read(ctx context.Context, p string, off int64) (io.ReadCloser, error) {
	c, err := f.get(ctx)
	if err != nil {
		return nil, err
	}
	res, err := within(ctx, func() { c.raw.Close() }, func() (*ftp.Response, error) {
		return c.RetrFrom(path.Join(c.root, p), uint64(off))
	})
	if err != nil {
		f.put(c, err)
		return nil, ftpErr(p, err)
	}
	r := &ftpReader{f: f, c: c, res: res}
	r.stop = context.AfterFunc(ctx, func() { res.SetDeadline(time.Unix(1, 0)) })
	return r, nil
}

// ftpReader holds its connection until it is closed.
type ftpReader struct {
	f    *ftpFS
	c    *ftpConn
	res  *ftp.Response
	stop func() bool
	once sync.Once
	eof  bool
}

func (r *ftpReader) Read(b []byte) (int, error) {
	n, err := r.res.Read(b)
	if err == io.EOF {
		r.eof = true
	}
	return n, err
}

func (r *ftpReader) Close() error {
	r.once.Do(func() {
		r.stop()
		if r.eof {
			r.f.put(r.c, r.res.Close())
			return
		}
		// Stopping halfway leaves answers behind that would confuse the next
		// command, and waiting for them would hold up the caller.
		r.c.raw.Close()
		go func() {
			r.res.Close()
			<-r.f.slots
		}()
	})
	return nil
}

func (f *ftpFS) Write(ctx context.Context, p string, r io.Reader, size, mtime int64) error {
	_, err := ftpDo(ctx, f, p, func(c *ftpConn, full string) (struct{}, error) {
		temp := path.Join(c.root, tempName(p))
		counted := &countReader{r: &ctxReader{ctx, r}}
		err := c.Stor(temp, counted)
		if counted.err != nil {
			// The source failed; what arrived must not pass for the whole file.
			c.Delete(temp)
			return struct{}{}, ownError{counted.err}
		}
		if err != nil {
			c.Delete(temp)
			return struct{}{}, err
		}
		if size >= 0 && counted.n != size {
			c.Delete(temp)
			return struct{}{}, ownError{wrongSize(counted.n, size)}
		}
		if got, err := c.FileSize(temp); err == nil && got != counted.n {
			c.Delete(temp)
			return struct{}{}, ownError{wrongSize(got, counted.n)}
		}
		if mtime > 0 && c.IsSetTimeSupported() {
			c.SetTime(temp, time.Unix(mtime, 0))
		}
		if err := c.Rename(temp, full); err != nil {
			// Not every server replaces a file while renaming.
			if e, serr := ftpStat(c, full); serr == nil && !e.IsDir {
				if derr := c.Delete(full); derr == nil {
					err = c.Rename(temp, full)
				}
			}
			if err != nil {
				c.Delete(temp)
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

type countReader struct {
	r    io.Reader
	size int64 // what is expected, or -1
	n    int64
	err  error
}

func (c *countReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n += int64(n)
	if err != nil && err != io.EOF {
		c.err = err
	}
	return n, err
}

func (f *ftpFS) Mkdir(ctx context.Context, p string) error {
	_, err := ftpDo(ctx, f, p, func(c *ftpConn, full string) (struct{}, error) {
		err := c.MakeDir(full)
		if err != nil && code(err) != 0 {
			if _, serr := ftpStat(c, full); serr == nil {
				return struct{}{}, ownError{errExists(p)}
			}
		}
		return struct{}{}, err
	})
	return err
}

func (f *ftpFS) Rename(ctx context.Context, from, to string) error {
	_, err := ftpDo(ctx, f, from, func(c *ftpConn, full string) (struct{}, error) {
		target := path.Join(c.root, to)
		if !strings.EqualFold(full, target) {
			if _, err := ftpStat(c, target); err == nil {
				return struct{}{}, ownError{errExists(to)}
			}
		}
		return struct{}{}, c.ServerConn.Rename(full, target)
	})
	return err
}

func (f *ftpFS) Remove(ctx context.Context, p string) error {
	_, err := ftpDo(ctx, f, p, func(c *ftpConn, full string) (struct{}, error) {
		// A file or a link goes with DELE, and never what a link points to.
		err := c.Delete(full)
		if err == nil || code(err) == 0 {
			return struct{}{}, err
		}
		if e, serr := ftpStat(c, full); serr != nil {
			return struct{}{}, serr
		} else if !e.IsDir {
			return struct{}{}, err
		}
		return struct{}{}, ftpRemove(ctx, c, full)
	})
	return err
}

func ftpRemove(ctx context.Context, c *ftpConn, dir string) error {
	list, err := c.List(dir)
	if err != nil {
		return err
	}
	for _, e := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := path.Base(e.Name)
		if name == "" || name == "." || name == ".." || name == "/" {
			continue
		}
		full := path.Join(dir, name)
		if e.Type == ftp.EntryTypeFolder {
			err = ftpRemove(ctx, c, full)
		} else {
			err = c.Delete(full)
		}
		if err != nil {
			return err
		}
	}
	// The server may refuse to remove the folder it is in.
	c.ChangeDir("/")
	return c.RemoveDir(dir)
}
