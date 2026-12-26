// Package sftpd exposes the file tree over SFTP.
package sftpd

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"telegram-explorer/internal/auth"
	"telegram-explorer/internal/files"
	"telegram-explorer/internal/store"
)

// Server is the SFTP endpoint.
type Server struct {
	Addr   string
	Engine *files.Engine
	Auth   *auth.Manager

	mu       sync.Mutex
	ctx      context.Context
	cfg      *ssh.ServerConfig
	listener net.Listener
	conns    map[net.Conn]struct{}
	waiting  map[string]int // connections per address that did not log in yet
	queue    int            // all of them together
}

// Connections cost memory before anyone logs in, so they are limited. Whoever
// is logged in does not count.
const (
	maxLoginsPerHost = 16
	maxLogins        = 256
)

// admit takes a place for a connection that still has to log in.
func (s *Server) admit(host string) (leave func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting[host] >= maxLoginsPerHost || s.queue >= maxLogins {
		return nil, false
	}
	if s.waiting == nil {
		s.waiting = map[string]int{}
	}
	s.waiting[host]++
	s.queue++
	return sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.queue--
		if s.waiting[host]--; s.waiting[host] == 0 {
			delete(s.waiting, host)
		}
	}), true
}

// hostKey loads the persistent key, so clients do not see a changed server
// after every restart. It is sealed because it identifies the server.
func (s *Server) hostKey() (ssh.Signer, error) {
	v := s.Engine.Vault()
	if v == nil {
		return nil, files.ErrLocked
	}
	sealed, err := s.Engine.Store.Setting("sftp_host_key")
	if err != nil {
		return nil, err
	}
	if sealed != nil {
		raw, err := v.Open("sftp-host-key", sealed)
		if err != nil {
			return nil, err
		}
		return ssh.ParsePrivateKey(raw)
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	raw := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if sealed, err = v.Seal("sftp-host-key", raw); err != nil {
		return nil, err
	}
	if err := s.Engine.Store.SetSetting("sftp_host_key", sealed); err != nil {
		return nil, err
	}
	return ssh.ParsePrivateKey(raw)
}

// Run serves until ctx ends. The port is only open while an SFTP password is
// set. The vault must be unlocked.
func (s *Server) Run(ctx context.Context) error {
	signer, err := s.hostKey()
	if err != nil {
		return fmt.Errorf("host key: %w", err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(meta ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			key := "sftp:" + auth.IPKey(hostOf(meta.RemoteAddr()))
			leave, wait := s.Auth.Limiter.Enter(key)
			if wait > 0 {
				return nil, errors.New("zu viele Fehlversuche")
			}
			defer leave()
			if !s.Auth.CheckSFTP(meta.User(), string(pass)) {
				s.Auth.Limiter.Fail(key)
				s.Engine.Store.Log(store.LevelWarn, store.KindLogin, "Fehlgeschlagene SFTP-Anmeldung von %s", hostOf(meta.RemoteAddr()))
				return nil, auth.ErrInvalid
			}
			s.Auth.Limiter.Success(key)
			s.Engine.Store.Log(store.LevelInfo, store.KindLogin, "SFTP-Anmeldung von %s", hostOf(meta.RemoteAddr()))
			return &ssh.Permissions{}, nil
		},
		// Clients offer keys before they prove to own them, so a login is only
		// logged once the handshake is through.
		PublicKeyCallback: func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if !s.Auth.CheckSFTPKey(meta.User(), key) {
				return nil, auth.ErrInvalid
			}
			return &ssh.Permissions{Extensions: map[string]string{"key": ssh.FingerprintSHA256(key)}}, nil
		},
	}
	cfg.AddHostKey(signer)
	s.mu.Lock()
	s.ctx, s.cfg, s.conns = ctx, cfg, map[net.Conn]struct{}{}
	s.mu.Unlock()
	if err := s.Sync(); err != nil {
		return err
	}
	<-ctx.Done()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stop()
	return nil
}

// Sync opens or closes the port to match the settings. Closing it also ends
// running sessions, so switching SFTP off takes effect at once.
func (s *Server) Sync() error {
	enabled := s.Auth.SFTPEnabled()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg == nil {
		return nil
	}
	if !enabled || s.ctx.Err() != nil {
		s.stop()
		return nil
	}
	if s.listener != nil {
		return nil
	}
	l, err := net.Listen("tcp", s.Addr)
	if err != nil {
		return err
	}
	s.listener = l
	log.Printf("SFTP lauscht auf %s", s.Addr)
	go s.accept(l)
	return nil
}

// Kick ends the running sessions, for example after the password changed.
func (s *Server) Kick() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for conn := range s.conns {
		conn.Close()
	}
}

func (s *Server) stop() {
	if s.listener == nil {
		return
	}
	s.listener.Close()
	s.listener = nil
	for conn := range s.conns {
		conn.Close()
	}
	log.Print("SFTP beendet")
}

func (s *Server) accept(l net.Listener) {
	for {
		conn, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			log.Printf("SFTP: %v", err)
			return
		}
		s.mu.Lock()
		if s.listener != l {
			s.mu.Unlock()
			conn.Close()
			return
		}
		s.conns[conn] = struct{}{}
		ctx, cfg := s.ctx, s.cfg
		s.mu.Unlock()
		go func() {
			s.serve(ctx, conn, cfg)
			s.mu.Lock()
			delete(s.conns, conn)
			s.mu.Unlock()
		}()
	}
}

func hostOf(a net.Addr) string {
	host, _, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String()
	}
	return host
}

func (s *Server) serve(ctx context.Context, conn net.Conn, cfg *ssh.ServerConfig) {
	defer conn.Close()
	leave, ok := s.admit(auth.IPKey(hostOf(conn.RemoteAddr())))
	if !ok {
		return
	}
	defer leave()
	conn.SetDeadline(time.Now().Add(30 * time.Second))
	sc, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	leave()
	conn.SetDeadline(time.Time{})
	if sc.Permissions != nil && sc.Permissions.Extensions["key"] != "" {
		s.Engine.Store.Log(store.LevelInfo, store.KindLogin, "SFTP-Anmeldung mit Schlüssel von %s", hostOf(conn.RemoteAddr()))
	}
	go ssh.DiscardRequests(reqs)
	for ch := range chans {
		if ch.ChannelType() != "session" {
			ch.Reject(ssh.UnknownChannelType, "nur SFTP")
			continue
		}
		channel, requests, err := ch.Accept()
		if err != nil {
			return
		}
		go func() {
			for req := range requests {
				ok := req.Type == "subsystem" && len(req.Payload) > 4 && string(req.Payload[4:]) == "sftp"
				req.Reply(ok, nil)
				if ok {
					s.session(ctx, channel, hostOf(conn.RemoteAddr())+" "+string(sc.ClientVersion()))
					return
				}
			}
		}()
	}
}

func (s *Server) session(ctx context.Context, channel ssh.Channel, client string) {
	defer channel.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	h := &handler{e: s.Engine, ctx: ctx, client: "sftp " + client, writers: map[string]*writer{}, readers: map[string]*reader{}}
	srv := sftp.NewRequestServer(channel, sftp.Handlers{FileGet: h, FilePut: h, FileCmd: h, FileList: h})
	defer srv.Close()
	if err := srv.Serve(); err != nil && !errors.Is(err, io.EOF) {
		log.Printf("sftp: %v", err)
	}
}

// handler serves one SFTP session.
type handler struct {
	e      *files.Engine
	ctx    context.Context
	client string // tells sync clients apart

	// The library turns requests on an open handle into requests on its path.
	// These maps lead back to what is open there.
	mu      sync.Mutex
	writers map[string]*writer
	readers map[string]*reader
}

func (h *handler) writerAt(p string) *writer {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.writers[path.Clean("/"+p)]
}

func (h *handler) readerAt(p string) *reader {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.readers[path.Clean("/"+p)]
}

// current finds a file after the live editor has stored what it holds of it.
func (h *handler) current(p string) (*store.Node, error) {
	n, err := h.resolve(p)
	if err == nil && !n.IsDir && h.e.Editing.Fresh(n.ParentID) {
		return h.resolve(p)
	}
	return n, err
}

// resolve walks an absolute path.
func (h *handler) resolve(p string) (*store.Node, error) {
	cur, err := h.e.Store.Get(store.RootID)
	if err != nil {
		return nil, err
	}
	for _, part := range strings.Split(path.Clean("/"+p), "/") {
		if part == "" {
			continue
		}
		if cur, err = h.e.Store.Child(cur.ID, part); err != nil {
			return nil, os.ErrNotExist
		}
	}
	return cur, nil
}

func (h *handler) parentOf(p string) (*store.Node, string, error) {
	clean := path.Clean("/" + p)
	parent, err := h.resolve(path.Dir(clean))
	if err != nil {
		return nil, "", err
	}
	if !parent.IsDir {
		return nil, "", os.ErrInvalid
	}
	return parent, path.Base(clean), nil
}

// Fileread implements sftp.FileReader.
func (h *handler) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	n, err := h.current(r.Filepath)
	if err != nil {
		return nil, err
	}
	f, err := h.e.Open(h.ctx, n)
	if err != nil {
		return nil, err
	}
	h.e.Editing.Fetched(n.ID, h.client)
	h.e.Store.Log(store.LevelInfo, store.KindDownload, "„%s“ per SFTP geöffnet", n.Name)
	out := &reader{Reader: f, h: h, n: n, path: path.Clean("/" + r.Filepath)}
	h.mu.Lock()
	h.readers[out.path] = out
	h.mu.Unlock()
	return out, nil
}

// reader stays on the version it was opened with, even if the file is replaced.
type reader struct {
	*files.Reader
	h    *handler
	n    *store.Node
	path string
}

func (r *reader) Close() error {
	r.h.mu.Lock()
	if r.h.readers[r.path] == r {
		delete(r.h.readers, r.path)
	}
	r.h.mu.Unlock()
	return r.Reader.Close()
}

// Filewrite implements sftp.FileWriter.
func (h *handler) Filewrite(r *sftp.Request) (io.WriterAt, error) { return h.openWrite(r) }

// OpenFile implements sftp.OpenFileWriter, for handles that read and write.
func (h *handler) OpenFile(r *sftp.Request) (sftp.WriterAtReaderAt, error) { return h.openWrite(r) }

// openWrite opens a file for writing. Telegram blobs are immutable, so data is
// collected on disk and committed as a new version when the client closes.
func (h *handler) openWrite(r *sftp.Request) (*writer, error) {
	flags := r.Pflags()
	parent, name, err := h.parentOf(r.Filepath)
	if err != nil {
		return nil, err
	}
	if err := files.ValidName(name); err != nil {
		return nil, err
	}
	existing, err := h.e.Store.Child(parent.ID, name)
	switch {
	case errors.Is(err, store.ErrNotFound):
		existing = nil
		if !flags.Creat {
			return nil, os.ErrNotExist
		}
	case err != nil:
		return nil, err
	case existing.IsDir:
		return nil, os.ErrInvalid
	case flags.Creat && flags.Excl:
		return nil, os.ErrExist
	}
	encrypted, err := h.e.Store.EncryptByDefault(parent.ID)
	if err != nil {
		return nil, err
	}
	w := &writer{h: h, path: path.Clean("/" + r.Filepath), parent: parent.ID, name: name, encrypted: encrypted, changed: true}
	if existing != nil {
		// Whoever encrypted this file on purpose must not lose that by a sync.
		w.encrypted = encrypted || existing.Encrypted
	}
	if w.File, err = h.e.NewStageFile(); err != nil {
		return nil, err
	}
	if existing != nil && !flags.Trunc {
		// Only parts may be written, so the rest has to be there already.
		if err := h.preload(w, parent.ID, name); err != nil {
			w.File.Close()
			os.Remove(w.File.Name())
			return nil, err
		}
		w.changed = false
		if flags.Append {
			w.appendTo = w.loaded
		}
	}
	h.mu.Lock()
	h.writers[w.path] = w
	h.mu.Unlock()
	return w, nil
}

func (h *handler) preload(w *writer, parent int64, name string) error {
	h.e.Editing.Fresh(parent)
	n, err := h.e.Store.Child(parent, name)
	if err != nil {
		return err
	}
	if err := h.e.CheckSpace(n.Size); err != nil {
		return err
	}
	f, err := h.e.Open(h.ctx, n)
	if err != nil {
		return err
	}
	defer f.Close()
	h.e.Editing.Fetched(n.ID, h.client)
	w.loaded, err = io.Copy(w.File, f)
	return err
}

type writer struct {
	*os.File
	h         *handler
	path      string
	parent    int64
	name      string
	encrypted bool
	loaded    int64 // size of the old content
	appendTo  int64 // with the append flag: where new data starts
	once      sync.Once
	err       error
	failed    atomic.Pointer[error]

	mu      sync.Mutex
	changed bool
	mtime   int64
}

func (w *writer) WriteAt(p []byte, off int64) (int, error) {
	if off < w.appendTo {
		// Clients that rely on the append flag count from zero.
		off += w.appendTo
	}
	w.mu.Lock()
	w.changed = true
	w.mu.Unlock()
	n, err := w.File.WriteAt(p, off)
	if err != nil {
		w.TransferError(err)
	}
	return n, err
}

// setstat applies attributes to the file while it is still open.
func (w *writer) setstat(flags sftp.FileAttrFlags, attrs *sftp.FileStat) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if flags.Size {
		if attrs.Size > math.MaxInt64 {
			return os.ErrInvalid
		}
		if err := w.h.e.CheckSpace(int64(attrs.Size)); err != nil {
			return err
		}
		if err := w.File.Truncate(int64(attrs.Size)); err != nil {
			return err
		}
		w.changed = true
	}
	if flags.Acmodtime {
		w.mtime = int64(attrs.Mtime)
	}
	return nil
}

// info describes the file as it will be.
func (w *writer) info() (os.FileInfo, error) {
	st, err := w.File.Stat()
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	n := &store.Node{Name: w.name, Size: st.Size(), MTime: w.mtime}
	if n.MTime == 0 {
		n.MTime = st.ModTime().Unix()
	}
	return info{n}, nil
}

// TransferError is called when the connection ends before the client closed the
// file. Such a file is incomplete and must not replace anything.
func (w *writer) TransferError(err error) { w.failed.Store(&err) }

// Close commits the file exactly once.
func (w *writer) Close() error {
	w.once.Do(func() {
		w.h.mu.Lock()
		if w.h.writers[w.path] == w {
			delete(w.h.writers, w.path)
		}
		w.h.mu.Unlock()
		if failed := w.failed.Load(); failed != nil {
			w.File.Close()
			os.Remove(w.File.Name())
			w.err = *failed
			w.h.e.Store.Log(store.LevelWarn, store.KindUpload, "SFTP-Upload „%s“ abgebrochen und verworfen: %v", w.name, *failed)
			return
		}
		if w.err = w.File.Close(); w.err != nil {
			os.Remove(w.File.Name())
			return
		}
		w.mu.Lock()
		changed, mtime := w.changed, w.mtime
		w.mu.Unlock()
		if !changed {
			os.Remove(w.File.Name())
			if mtime != 0 {
				if n, err := w.h.e.Store.Child(w.parent, w.name); err == nil {
					w.err = w.h.e.Store.SetMTime(n.ID, mtime)
				}
			}
			return
		}
		var n *store.Node
		n, w.err = w.h.e.Commit(w.parent, w.name, w.File.Name(), w.encrypted, mtime, true)
		if w.err != nil {
			os.Remove(w.File.Name())
			w.h.e.Store.Log(store.LevelError, store.KindUpload, "SFTP-Upload „%s“ fehlgeschlagen: %v", w.name, w.err)
			return
		}
		w.h.e.Store.Log(store.LevelInfo, store.KindUpload, "„%s“ per SFTP hochgeladen", w.name)
		w.h.e.Editing.Stored(n.ID, w.h.client)
	})
	return w.err
}

// Filecmd implements sftp.FileCmder.
func (h *handler) Filecmd(r *sftp.Request) error {
	switch r.Method {
	case "Setstat":
		return h.setstat(r)
	case "Mkdir":
		parent, name, err := h.parentOf(r.Filepath)
		if err != nil {
			return err
		}
		if err := files.ValidName(name); err != nil {
			return err
		}
		_, err = h.e.Store.Mkdir(parent.ID, name)
		return mapErr(err)
	case "Rename":
		_, err := h.rename(r, h.e.Store.Move)
		return err
	case "Remove":
		n, err := h.resolve(r.Filepath)
		if err != nil {
			return err
		}
		if n.IsDir {
			return os.ErrInvalid
		}
		return h.e.Delete(n.ID)
	case "Rmdir":
		n, err := h.resolve(r.Filepath)
		if err != nil {
			return err
		}
		children, err := h.e.Store.List(n.ID)
		if err != nil {
			return err
		}
		if len(children) > 0 {
			return store.ErrNotEmpty
		}
		return h.e.Delete(n.ID)
	}
	return sftp.ErrSSHFxOpUnsupported
}

// PosixRename implements sftp.PosixRenameFileCmder: a rename that replaces an
// existing file in one step. Sync tools upload to a temporary name and rely on
// it, so nobody ever sees half a file.
func (h *handler) PosixRename(r *sftp.Request) error {
	n, err := h.rename(r, h.e.Store.MoveOver)
	if err == nil && !n.IsDir {
		h.e.Editing.Stored(n.ID, h.client)
	}
	return err
}

func (h *handler) rename(r *sftp.Request, move func(id, parent int64, name string) error) (*store.Node, error) {
	n, err := h.resolve(r.Filepath)
	if err != nil {
		return nil, err
	}
	parent, name, err := h.parentOf(r.Target)
	if err != nil {
		return nil, err
	}
	if err := files.ValidName(name); err != nil {
		return nil, err
	}
	return n, mapErr(move(n.ID, parent.ID, name))
}

func (h *handler) setstat(r *sftp.Request) error {
	flags, attrs := r.AttrFlags(), r.Attributes()
	if attrs == nil {
		return os.ErrInvalid
	}
	if w := h.writerAt(r.Filepath); w != nil {
		return w.setstat(flags, attrs)
	}
	n, err := h.resolve(r.Filepath)
	if err != nil {
		return err
	}
	if flags.Size && int64(attrs.Size) != n.Size {
		if n.IsDir {
			return os.ErrInvalid
		}
		if err := h.resize(r.Filepath, flags, attrs); err != nil {
			return err
		}
		return nil
	}
	if flags.Acmodtime {
		return h.e.Store.SetMTime(n.ID, int64(attrs.Mtime))
	}
	return nil
}

// resize changes the size of a file that is not open.
func (h *handler) resize(p string, flags sftp.FileAttrFlags, attrs *sftp.FileStat) error {
	open := sftp.NewRequest("Open", p)
	open.Flags = 0x02 // write, keeping the content
	w, err := h.openWrite(open)
	if err != nil {
		return err
	}
	if err := w.setstat(flags, attrs); err != nil {
		w.TransferError(err)
	}
	return w.Close()
}

func mapErr(err error) error {
	if errors.Is(err, store.ErrExists) {
		return os.ErrExist
	}
	return err
}

// Filelist implements sftp.FileLister.
func (h *handler) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	switch r.Method {
	case "List":
		n, err := h.resolve(r.Filepath)
		if err != nil {
			return nil, err
		}
		h.e.Editing.Fresh(n.ID)
		children, err := h.e.Store.List(n.ID)
		if err != nil {
			return nil, err
		}
		out := make(listAt, len(children))
		for i, c := range children {
			out[i] = info{c}
		}
		return out, nil
	case "Stat":
		if w := h.writerAt(r.Filepath); w != nil {
			i, err := w.info()
			return listAt{i}, err
		}
		if f := h.readerAt(r.Filepath); f != nil {
			return listAt{info{f.n}}, nil
		}
		n, err := h.current(r.Filepath)
		if err != nil {
			return nil, err
		}
		return listAt{info{n}}, nil
	case "Readlink":
		return nil, sftp.ErrSSHFxOpUnsupported
	}
	return nil, sftp.ErrSSHFxOpUnsupported
}

type listAt []os.FileInfo

func (l listAt) ListAt(dst []os.FileInfo, off int64) (int, error) {
	if off >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(dst, l[off:])
	if n+int(off) >= len(l) {
		return n, io.EOF
	}
	return n, nil
}

type info struct{ n *store.Node }

func (i info) Name() string {
	if i.n.Name == "" {
		return "/"
	}
	return i.n.Name
}
func (i info) Size() int64        { return i.n.Size }
func (i info) ModTime() time.Time { return time.Unix(i.n.MTime, 0) }
func (i info) IsDir() bool        { return i.n.IsDir }
func (i info) Sys() any           { return nil }
func (i info) Mode() os.FileMode {
	if i.n.IsDir {
		return os.ModeDir | 0o755
	}
	return 0o644
}
