package remote

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/net/webdav"
)

const testUser, testPass = "anna", "geheim"

// sftpServer serves a directory and returns what is needed to reach it.
func sftpServer(t *testing.T, dir string) Config {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	conf := &ssh.ServerConfig{PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
		if c.User() == testUser && string(pass) == testPass {
			return nil, nil
		}
		return nil, fmt.Errorf("denied")
	}}
	conf.AddHostKey(signer)
	l := listen(t)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(c, conf)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					ch, chReqs, err := nc.Accept()
					if err != nil {
						return
					}
					go func() {
						for r := range chReqs {
							r.Reply(r.Type == "subsystem", nil)
						}
					}()
					srv, err := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(filepath.ToSlash(dir)))
					if err != nil {
						return
					}
					go func() { srv.Serve(); ch.Close() }()
				}
			}()
		}
	}()
	host, port, _ := net.SplitHostPort(l.Addr().String())
	n, _ := strconv.Atoi(port)
	return Config{Kind: KindSFTP, Host: host, Port: n, User: testUser, Password: testPass, Path: sftpRoot(dir)}
}

// sftpRoot turns a Windows path into the form an SFTP server uses.
func sftpRoot(dir string) string {
	p := filepath.ToSlash(dir)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

func webdavServer(t *testing.T, dir string) Config {
	t.Helper()
	h := &webdav.Handler{Prefix: "/dav", FileSystem: webdav.Dir(dir), LockSystem: webdav.NewMemLS()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != testUser || p != testPass {
			w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return Config{Kind: KindWebDAV, URL: srv.URL + "/dav", User: testUser, Password: testPass}
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// ftpServer speaks just enough FTP to test the client.
func ftpServer(t *testing.T, dir string) Config { return startFTP(t, dir, nil) }

// ftpsServer is the same with TLS, for the commands and for the data.
func ftpsServer(t *testing.T, dir string) Config {
	web := httptest.NewTLSServer(http.NotFoundHandler())
	defer web.Close()
	c := startFTP(t, dir, &tls.Config{Certificates: web.TLS.Certificates})
	c.TLS = TLSExplicit
	return c
}

func startFTP(t *testing.T, dir string, secure *tls.Config) Config {
	t.Helper()
	l := listen(t)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
			go (&ftpSession{conn: c, dir: dir, cwd: "/", secure: secure}).serve()
		}
	}()
	host, port, _ := net.SplitHostPort(l.Addr().String())
	n, _ := strconv.Atoi(port)
	return Config{Kind: KindFTP, Host: host, Port: n, User: testUser, Password: testPass}
}

type ftpSession struct {
	conn     net.Conn
	dir, cwd string
	data     net.Listener
	from     string
	rest     int64
	user     string
	secure   *tls.Config
	// receiving is set while the data comes from the client.
	receiving bool
}

func (s *ftpSession) say(code int, text string) { fmt.Fprintf(s.conn, "%d %s\r\n", code, text) }

func (s *ftpSession) abs(p string) string {
	if !strings.HasPrefix(p, "/") {
		p = path.Join(s.cwd, p)
	}
	return path.Clean(p)
}

func (s *ftpSession) local(p string) string {
	return filepath.Join(s.dir, filepath.FromSlash(s.abs(p)))
}

func (s *ftpSession) done(err error, code int, text string) {
	if err != nil {
		s.say(550, "failed")
		return
	}
	s.say(code, text)
}

func facts(i os.FileInfo) string {
	kind := "file"
	if i.IsDir() {
		kind = "dir"
	}
	return fmt.Sprintf("type=%s;size=%d;modify=%s; %s", kind, i.Size(), i.ModTime().UTC().Format("20060102150405"), i.Name())
}

func (s *ftpSession) transfer(run func(c net.Conn) error) {
	if s.data == nil {
		s.say(425, "no data connection")
		return
	}
	s.say(150, "ok")
	c, err := s.data.Accept()
	s.data.Close()
	s.data = nil
	if err != nil {
		s.say(425, "failed")
		return
	}
	raw := c
	if s.secure != nil {
		c = tls.Server(c, s.secure)
	}
	err = run(c)
	if err == nil && s.receiving {
		// Real servers choke on a connection that is reset instead of closed.
		_, err = io.Copy(io.Discard, raw)
	}
	s.receiving = false
	c.Close()
	if err != nil {
		s.say(426, "aborted")
		return
	}
	s.say(226, "done")
}

func (s *ftpSession) serve() {
	defer s.conn.Close()
	s.say(220, "ready")
	in := bufio.NewScanner(s.conn)
	for in.Scan() {
		cmd, arg, _ := strings.Cut(in.Text(), " ")
		switch strings.ToUpper(cmd) {
		case "USER":
			s.user = arg
			s.say(331, "password")
		case "PASS":
			if s.user == testUser && arg == testPass {
				s.say(230, "welcome")
			} else {
				s.say(530, "denied")
			}
		case "FEAT":
			fmt.Fprint(s.conn, "211-Features\r\n MLST type*;size*;modify*;\r\n MFMT\r\n UTF8\r\n SIZE\r\n REST STREAM\r\n EPSV\r\n211 End\r\n")
		case "AUTH":
			s.say(234, "go on")
			s.conn = tls.Server(s.conn, s.secure)
			in = bufio.NewScanner(s.conn)
		case "TYPE", "OPTS", "NOOP", "PBSZ", "PROT":
			s.say(200, "ok")
		case "PWD":
			s.say(257, `"`+s.cwd+`"`)
		case "CWD":
			i, err := os.Stat(s.local(arg))
			if err == nil && !i.IsDir() {
				err = os.ErrInvalid
			}
			if err == nil {
				s.cwd = s.abs(arg)
			}
			s.done(err, 250, "ok")
		case "EPSV":
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				return
			}
			s.data = l
			_, port, _ := net.SplitHostPort(l.Addr().String())
			s.say(229, "Entering Extended Passive Mode (|||"+port+"|)")
		case "MLSD":
			list, err := os.ReadDir(s.local(arg))
			if err != nil {
				s.say(550, "failed")
				continue
			}
			s.transfer(func(c net.Conn) error {
				for _, e := range list {
					if i, err := e.Info(); err == nil {
						fmt.Fprint(c, facts(i)+"\r\n")
					}
				}
				return nil
			})
		case "MLST":
			i, err := os.Stat(s.local(arg))
			if err != nil {
				s.say(550, "not found")
				continue
			}
			fmt.Fprintf(s.conn, "250-Listing\r\n %s\r\n250 End\r\n", facts(i))
		case "SIZE":
			i, err := os.Stat(s.local(arg))
			if err != nil {
				s.say(550, "not found")
				continue
			}
			s.say(213, strconv.FormatInt(i.Size(), 10))
		case "REST":
			s.rest, _ = strconv.ParseInt(arg, 10, 64)
			s.say(350, "ok")
		case "RETR":
			f, err := os.Open(s.local(arg))
			if err != nil {
				s.say(550, "not found")
				continue
			}
			f.Seek(s.rest, io.SeekStart)
			s.rest = 0
			s.transfer(func(c net.Conn) error { _, err := io.Copy(c, f); return err })
			f.Close()
		case "STOR":
			f, err := os.Create(s.local(arg))
			if err != nil {
				s.say(550, "failed")
				continue
			}
			s.receiving = true
			s.transfer(func(c net.Conn) error { _, err := io.Copy(f, c); return err })
			f.Close()
		case "MFMT":
			stamp, name, _ := strings.Cut(arg, " ")
			at, err := time.Parse("20060102150405", stamp)
			if err == nil {
				err = os.Chtimes(s.local(name), at, at)
			}
			s.done(err, 213, "ok")
		case "RNFR":
			s.from = arg
			_, err := os.Stat(s.local(arg))
			s.done(err, 350, "ok")
		case "RNTO":
			s.done(os.Rename(s.local(s.from), s.local(arg)), 250, "ok")
		case "DELE":
			s.done(os.Remove(s.local(arg)), 250, "ok")
		case "RMD":
			s.done(os.Remove(s.local(arg)), 250, "ok")
		case "MKD":
			s.done(os.Mkdir(s.local(arg), 0o755), 257, "ok")
		case "QUIT":
			s.say(221, "bye")
			return
		default:
			s.say(502, "unknown")
		}
	}
}
