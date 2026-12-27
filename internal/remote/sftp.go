package remote

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// sftpFS shares one connection, SFTP answers many requests at once on it.
type sftpFS struct {
	c    Config
	auth []ssh.AuthMethod

	mu     sync.Mutex
	conn   *sftpConn
	closed bool
}

type sftpConn struct {
	ssh  *ssh.Client
	sftp *sftp.Client
	root string
	used time.Time
	dead chan struct{} // closed once the connection is gone
}

func (c *sftpConn) close() {
	c.sftp.Close()
	c.ssh.Close()
}

// keepAlive ends a connection whose server went away without a word, so that
// transfers on it fail instead of waiting forever.
func (c *sftpConn) keepAlive() {
	for {
		select {
		case <-c.dead:
			return
		case <-time.After(30 * time.Second):
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		within(ctx, c.close, func() (bool, error) {
			ok, _, err := c.ssh.SendRequest("keepalive@openssh.com", true, nil)
			return ok, err
		})
		cancel()
	}
}

func newSFTP(c Config) (*sftpFS, error) {
	f := &sftpFS{c: c}
	if c.Key != "" {
		var signer ssh.Signer
		var err error
		if c.KeyPassphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(c.Key), []byte(c.KeyPassphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(c.Key))
		}
		var missing *ssh.PassphraseMissingError
		if errors.As(err, &missing) {
			return nil, errors.New("Der private Schlüssel ist geschützt, bitte seine Passphrase eingeben")
		}
		if err != nil {
			return nil, errors.New("Der private Schlüssel ist nicht lesbar. Erwartet wird das OpenSSH- oder PEM-Format")
		}
		f.auth = append(f.auth, ssh.PublicKeys(signer))
	}
	if c.Password != "" {
		f.auth = append(f.auth, ssh.Password(c.Password),
			// Some servers only ask for the password this way.
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = c.Password
				}
				return answers, nil
			}))
	}
	return f, nil
}

func (f *sftpFS) dial(ctx context.Context) (*sftpConn, error) {
	addr := net.JoinHostPort(f.c.Host, strconv.Itoa(f.c.Port))
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	raw, err := (&net.Dialer{KeepAlive: 15 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, offline(err)
	}
	var trust *TrustError
	config := &ssh.ClientConfig{User: f.c.User, Auth: f.auth, HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
		got := key.Type() + " " + sshFingerprint(key.Marshal())
		if got == f.c.Trust {
			return nil
		}
		// Refusing here ends the handshake before any password is sent.
		trust = &TrustError{Fingerprint: got, Changed: f.c.Trust != ""}
		return trust
	}}
	// A server has several keys, so ask for the kind that was confirmed.
	if kind, _, ok := strings.Cut(f.c.Trust, " "); ok {
		config.HostKeyAlgorithms = []string{kind}
		if kind == ssh.KeyAlgoRSA {
			config.HostKeyAlgorithms = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoRSA}
		}
	}
	conn, err := within(ctx, func() { raw.Close() }, func() (*sftpConn, error) {
		sc, chans, reqs, err := ssh.NewClientConn(raw, addr, config)
		if err != nil {
			return nil, err
		}
		client := ssh.NewClient(sc, chans, reqs)
		s, err := sftp.NewClient(client, sftp.UseConcurrentWrites(true), sftp.MaxConcurrentRequestsPerFile(128))
		if err != nil {
			client.Close()
			return nil, fmt.Errorf("Der Server bietet kein SFTP an: %w", err)
		}
		root := f.c.Path
		if !strings.HasPrefix(root, "/") {
			home, err := s.RealPath(".")
			if err != nil {
				client.Close()
				return nil, err
			}
			root = path.Join(home, root)
		}
		return &sftpConn{ssh: client, sftp: s, root: root, used: time.Now(), dead: make(chan struct{})}, nil
	})
	if err != nil {
		raw.Close()
		if trust != nil {
			return nil, trust
		}
		if strings.Contains(err.Error(), "unable to authenticate") {
			return nil, ErrAuth
		}
		return nil, offline(err)
	}
	go func() {
		conn.sftp.Wait()
		close(conn.dead)
		conn.ssh.Close()
	}()
	go conn.keepAlive()
	return conn, nil
}

// get returns the shared connection and makes sure that it still works.
func (f *sftpFS) get(ctx context.Context) (*sftpConn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil, errors.New("Speicher wurde getrennt")
	}
	if c := f.conn; c != nil {
		select {
		case <-c.dead:
			f.conn = nil
		default:
			if time.Since(c.used) < idlePing {
				c.used = time.Now()
				return c, nil
			}
			ping, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := within(ping, c.close, func() (string, error) { return c.sftp.RealPath(".") })
			cancel()
			if err == nil {
				c.used = time.Now()
				return c, nil
			}
			c.close()
			f.conn = nil
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
	}
	c, err := f.dial(ctx)
	if err != nil {
		return nil, err
	}
	f.conn = c
	return c, nil
}

func (f *sftpFS) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	if f.conn != nil {
		f.conn.close()
		f.conn = nil
	}
	return nil
}

func sftpErr(p string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, os.ErrNotExist):
		return notFound(p)
	case errors.Is(err, os.ErrPermission):
		return fmt.Errorf("„%s“: %w", path.Base(p), ErrPermission)
	case errors.Is(err, sftp.ErrSSHFxConnectionLost), errors.Is(err, io.EOF), errors.Is(err, net.ErrClosed):
		return offline(err)
	}
	return err
}

// sftpDo runs a request on the shared connection.
func sftpDo[T any](ctx context.Context, f *sftpFS, p string, call func(c *sftpConn, full string) (T, error)) (T, error) {
	c, err := f.get(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	v, err := within(ctx, c.close, func() (T, error) { return call(c, path.Join(c.root, p)) })
	return v, sftpErr(p, err)
}

func (f *sftpFS) List(ctx context.Context, p string) ([]Entry, error) {
	return sftpDo(ctx, f, p, func(c *sftpConn, full string) ([]Entry, error) {
		infos, err := c.sftp.ReadDirContext(ctx, full)
		if err != nil {
			return nil, err
		}
		out := make([]Entry, 0, len(infos))
		var links []int
		for _, info := range infos {
			if skipName(info.Name()) {
				continue
			}
			if info.Mode()&os.ModeSymlink != 0 {
				links = append(links, len(out))
			}
			out = append(out, sftpEntry(info))
		}
		// A link shows what it points to.
		var wg sync.WaitGroup
		slots := make(chan struct{}, 16)
		for _, i := range links {
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				if target, err := c.sftp.Stat(path.Join(full, out[i].Name)); err == nil {
					name := out[i].Name
					out[i] = sftpEntry(target)
					out[i].Name = name
				}
				out[i].Link = true
			})
		}
		wg.Wait()
		return out, nil
	})
}

func sftpEntry(info os.FileInfo) Entry {
	e := Entry{Name: info.Name(), IsDir: info.IsDir(), Size: info.Size(), MTime: info.ModTime().Unix()}
	if e.IsDir {
		e.Size = 0
	}
	return e
}

func (f *sftpFS) Stat(ctx context.Context, p string) (Entry, error) {
	return sftpDo(ctx, f, p, func(c *sftpConn, full string) (Entry, error) {
		info, err := c.sftp.Stat(full)
		if err != nil {
			return Entry{}, err
		}
		e := sftpEntry(info)
		e.Name = path.Base(p)
		return e, nil
	})
}

func (f *sftpFS) Read(ctx context.Context, p string, off int64) (io.ReadCloser, error) {
	file, err := sftpDo(ctx, f, p, func(c *sftpConn, full string) (*sftp.File, error) {
		file, err := c.sftp.Open(full)
		if err != nil {
			return nil, err
		}
		if _, err := file.Seek(off, io.SeekStart); err != nil {
			file.Close()
			return nil, err
		}
		return file, nil
	})
	if err != nil {
		return nil, err
	}
	// WriteTo asks for many pieces at once, which Read does not.
	pr, pw := io.Pipe()
	stop := context.AfterFunc(ctx, func() { pr.CloseWithError(ctx.Err()) })
	go func() {
		_, err := file.WriteTo(pw)
		file.Close()
		stop()
		pw.CloseWithError(sftpErr(p, err))
	}()
	return pr, nil
}

func (f *sftpFS) Write(ctx context.Context, p string, r io.Reader, size, mtime int64) error {
	c, err := f.get(ctx)
	if err != nil {
		return err
	}
	full, temp := path.Join(c.root, p), path.Join(c.root, tempName(p))
	_, err = within(ctx, func() {}, func() (struct{}, error) {
		file, err := c.sftp.Create(temp)
		if err != nil {
			return struct{}{}, err
		}
		n, err := file.ReadFromWithConcurrency(&ctxReader{ctx, r}, 64)
		if cerr := file.Close(); err == nil {
			err = cerr
		}
		if err == nil && size >= 0 && n != size {
			err = wrongSize(n, size)
		}
		if err == nil {
			var info os.FileInfo
			if info, err = c.sftp.Stat(temp); err == nil && info.Size() != n {
				err = wrongSize(info.Size(), n)
			}
		}
		if err == nil && mtime > 0 {
			t := time.Unix(mtime, 0)
			c.sftp.Chtimes(temp, t, t) // some servers do not allow it
		}
		if err == nil {
			err = sftpReplace(c.sftp, temp, full)
		}
		if err != nil {
			c.sftp.Remove(temp)
		}
		return struct{}{}, err
	})
	return sftpErr(p, err)
}

// sftpReplace puts a finished file into place, in one step where possible.
func sftpReplace(c *sftp.Client, temp, full string) error {
	if _, ok := c.HasExtension("posix-rename@openssh.com"); ok {
		return c.PosixRename(temp, full)
	}
	if info, err := c.Stat(full); err == nil {
		if info.IsDir() {
			return errExists(full)
		}
		if err := c.Remove(full); err != nil {
			return err
		}
	}
	return c.Rename(temp, full)
}

func (f *sftpFS) Mkdir(ctx context.Context, p string) error {
	_, err := sftpDo(ctx, f, p, func(c *sftpConn, full string) (struct{}, error) {
		err := c.sftp.Mkdir(full)
		if err != nil {
			if _, serr := c.sftp.Lstat(full); serr == nil {
				err = errExists(p)
			}
		}
		return struct{}{}, err
	})
	return err
}

func (f *sftpFS) Rename(ctx context.Context, from, to string) error {
	_, err := sftpDo(ctx, f, from, func(c *sftpConn, full string) (struct{}, error) {
		target := path.Join(c.root, to)
		if a, err := c.sftp.Lstat(target); err == nil {
			// On a server that ignores case, "a" and "A" are the same file.
			b, err := c.sftp.Lstat(full)
			if err != nil || !strings.EqualFold(full, target) || a.Size() != b.Size() || !a.ModTime().Equal(b.ModTime()) {
				return struct{}{}, errExists(to)
			}
		}
		return struct{}{}, c.sftp.Rename(full, target)
	})
	return err
}

func (f *sftpFS) Remove(ctx context.Context, p string) error {
	_, err := sftpDo(ctx, f, p, func(c *sftpConn, full string) (struct{}, error) {
		info, err := c.sftp.Lstat(full)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, sftpRemove(ctx, c.sftp, full, info)
	})
	return err
}

// sftpRemove deletes a tree. A link is removed, never what it points to.
func sftpRemove(ctx context.Context, c *sftp.Client, full string, info os.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !info.IsDir() {
		return c.Remove(full)
	}
	list, err := c.ReadDirContext(ctx, full)
	if err != nil {
		return err
	}
	for _, sub := range list {
		if err := sftpRemove(ctx, c, path.Join(full, sub.Name()), sub); err != nil {
			return err
		}
	}
	return c.RemoveDirectory(full)
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}
