// Package remote connects other storages next to Telegram: SFTP, FTP and WebDAV
// servers. Their files stay as they are on the server, nothing is split or
// encrypted.
package remote

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"telegram-explorer/internal/store"
)

// Kinds of storages.
const (
	KindSFTP   = "sftp"
	KindFTP    = "ftp"
	KindWebDAV = "webdav"
)

// Encryption of an FTP connection.
const (
	TLSNone     = ""
	TLSExplicit = "explicit"
	TLSImplicit = "implicit"
)

const (
	dialTimeout = 15 * time.Second
	// stall ends a connection on which nothing moves anymore.
	stall = 90 * time.Second
	// idlePing is how long a connection may rest before it is checked again.
	idlePing = 20 * time.Second
)

var (
	ErrAuth       = errors.New("Anmeldung abgelehnt, bitte Benutzername und Kennwort prüfen")
	ErrPermission = errors.New("keine Berechtigung auf dem Server")
	ErrOffline    = errors.New("Server ist nicht erreichbar")
)

// TrustError is returned when a server shows a key or certificate that nobody
// has confirmed yet, or another one than before.
type TrustError struct {
	Fingerprint string
	// Changed is set when another one was confirmed earlier.
	Changed bool
}

func (e *TrustError) Error() string {
	if e.Changed {
		return "Der Server weist sich mit einem anderen Schlüssel aus als bisher (" + e.Fingerprint + "). Wenn du das nicht erwartest, könnte jemand die Verbindung abfangen."
	}
	return "Der Schlüssel des Servers ist noch nicht bestätigt: " + e.Fingerprint
}

// Config is what is needed to reach a storage. It is stored encrypted.
type Config struct {
	Kind          string `json:"kind"`
	Host          string `json:"host,omitempty"`
	Port          int    `json:"port,omitempty"`
	URL           string `json:"url,omitempty"` // WebDAV
	User          string `json:"user,omitempty"`
	Password      string `json:"password,omitempty"`
	Key           string `json:"key,omitempty"` // SFTP, a private key
	KeyPassphrase string `json:"keyPassphrase,omitempty"`
	// Path is the folder shown as the root. Empty means where the login starts.
	Path string `json:"path,omitempty"`
	TLS  string `json:"tls,omitempty"` // FTP
	// Trust is the confirmed fingerprint of the host key or certificate.
	Trust string `json:"trust,omitempty"`
}

// Validate checks the values and fills in defaults.
func (c *Config) Validate() error {
	c.Host, c.URL, c.User, c.Path = strings.TrimSpace(c.Host), strings.TrimSpace(c.URL), strings.TrimSpace(c.User), strings.TrimSpace(c.Path)
	for _, v := range []string{c.Host, c.URL, c.User, c.Path, c.Password} {
		if strings.ContainsAny(v, "\r\n\x00") {
			return errors.New("ungültige Zeichen in den Angaben")
		}
	}
	switch c.Kind {
	case KindSFTP, KindFTP:
		c.URL = ""
		if c.Host == "" || strings.ContainsAny(c.Host, "/ @") {
			return errors.New("Server fehlt oder ist ungültig, zum Beispiel nas.example.com")
		}
		c.Host = strings.Trim(c.Host, "[]")
		if c.Port == 0 {
			c.Port = map[bool]int{true: 22, false: 21}[c.Kind == KindSFTP]
			if c.TLS == TLSImplicit {
				c.Port = 990
			}
		}
		if c.Port < 1 || c.Port > 65535 {
			return errors.New("ungültiger Port")
		}
	case KindWebDAV:
		c.Host, c.Port = "", 0
		if !strings.Contains(c.URL, "://") {
			c.URL = "https://" + c.URL
		}
		u, err := url.Parse(c.URL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return errors.New("ungültige Adresse, zum Beispiel https://cloud.example.com/remote.php/dav/files/name")
		}
		if u.User != nil {
			return errors.New("Benutzername und Kennwort gehören in die eigenen Felder, nicht in die Adresse")
		}
		u.RawQuery, u.Fragment = "", ""
		c.URL = strings.TrimRight(u.String(), "/")
	default:
		return errors.New("unbekannte Art von Speicher")
	}
	if c.Kind != KindSFTP {
		c.Key, c.KeyPassphrase = "", ""
	}
	if c.Kind != KindFTP {
		c.TLS = ""
	} else if c.TLS != TLSNone && c.TLS != TLSExplicit && c.TLS != TLSImplicit {
		return errors.New("unbekannte Verschlüsselung")
	}
	if c.Kind == KindSFTP && c.User == "" {
		return errors.New("Benutzername fehlt")
	}
	return nil
}

// Address is the server for people to read.
func (c *Config) Address() string {
	if c.Kind == KindWebDAV {
		return c.URL
	}
	return net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
}

// Entry is a file or folder on a storage.
type Entry struct {
	Name  string
	IsDir bool
	Size  int64
	MTime int64
	// Link marks a symbolic link. Walks do not follow linked folders, which
	// could lead in circles.
	Link bool
}

// FS is a storage. Paths are absolute, with slashes, and start at the folder the
// storage was set up with. All methods may be called at the same time.
type FS interface {
	List(ctx context.Context, p string) ([]Entry, error)
	Stat(ctx context.Context, p string) (Entry, error)
	// Read streams a file from an offset on. The context has to live as long as
	// the reader.
	Read(ctx context.Context, p string, off int64) (io.ReadCloser, error)
	// Write stores a file and replaces an existing one once all data arrived.
	Write(ctx context.Context, p string, r io.Reader, size, mtime int64) error
	Mkdir(ctx context.Context, p string) error
	// Rename moves an entry. The target must not exist.
	Rename(ctx context.Context, from, to string) error
	// Remove deletes a file, or a folder with everything in it.
	Remove(ctx context.Context, p string) error
	Close() error
}

// Dial prepares a storage. It connects with the first operation.
func Dial(c Config) (FS, error) {
	switch c.Kind {
	case KindSFTP:
		return newSFTP(c)
	case KindFTP:
		return newFTP(c), nil
	case KindWebDAV:
		return newWebDAV(c)
	}
	return nil, errors.New("unbekannte Art von Speicher")
}

// Clean makes a path from a client safe: absolute and without "..".
func Clean(p string) (string, error) {
	if strings.ContainsAny(p, "\x00\r\n") {
		return "", errors.New("ungültiger Pfad")
	}
	return path.Clean("/" + p), nil
}

// Unfinished uploads carry a name of their own and stay hidden.
const (
	tempPrefix = ".telex-"
	tempSuffix = ".part"
)

func tempName(p string) string {
	return path.Join(path.Dir(p), tempPrefix+randomHex(8)+tempSuffix)
}

func isTemp(name string) bool {
	return strings.HasPrefix(name, tempPrefix) && strings.HasSuffix(name, tempSuffix)
}

func skipName(name string) bool {
	return name == "" || name == "." || name == ".." || strings.Contains(name, "/") || isTemp(name)
}

// wrongSize reports an upload that did not arrive completely.
func wrongSize(got, want int64) error {
	return fmt.Errorf("Übertragung unvollständig, %d statt %d Bytes", got, want)
}

// offline describes a failed connection without losing the cause.
func offline(err error) error {
	var trust *TrustError
	if err == nil || errors.As(err, &trust) || errors.Is(err, ErrAuth) || errors.Is(err, context.Canceled) {
		return err
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return fmt.Errorf("%w: „%s“ wurde nicht gefunden", ErrOffline, dns.Name)
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout() {
		return fmt.Errorf("%w: keine Antwort", ErrOffline)
	}
	return fmt.Errorf("%w: %v", ErrOffline, err)
}

// within runs a call that knows no context. When the context ends first, abort
// has to make the call return.
func within[T any](ctx context.Context, abort func(), call func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	go func() {
		v, err := call()
		done <- result{v, err}
	}()
	select {
	case r := <-done:
		return r.v, r.err
	case <-ctx.Done():
		abort()
		var zero T
		return zero, ctx.Err()
	}
}

// deadlineConn gives up when nothing moves for a while.
type deadlineConn struct{ net.Conn }

func (c deadlineConn) Read(b []byte) (int, error) {
	c.Conn.SetReadDeadline(time.Now().Add(stall))
	return c.Conn.Read(b)
}

func (c deadlineConn) Write(b []byte) (int, error) {
	c.Conn.SetWriteDeadline(time.Now().Add(stall))
	return c.Conn.Write(b)
}

// SetDeadline is only called from outside, to end a transfer. The next Read
// would push a deadline back, so a past one closes the connection.
func (c deadlineConn) SetDeadline(t time.Time) error {
	if !t.IsZero() && t.Before(time.Now()) {
		return c.Conn.Close()
	}
	return nil
}

// tlsConfig accepts certificates the system trusts, and the confirmed one.
func tlsConfig(host, trust string) *tls.Config {
	return &tls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
		// Many FTP servers only accept a data connection that resumes the
		// session of the control connection.
		ClientSessionCache: tls.NewLRUClientSessionCache(8),
		// VerifyConnection below does the check, or the confirmed certificate
		// would never be looked at.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("Server hat kein Zertifikat gesendet")
			}
			leaf := cs.PeerCertificates[0]
			sum := sha256.Sum256(leaf.Raw)
			got := strings.ToUpper(hex.EncodeToString(sum[:]))
			if trust != "" && trust == got {
				return nil
			}
			chain := x509.NewCertPool()
			for _, c := range cs.PeerCertificates[1:] {
				chain.AddCert(c)
			}
			if _, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Intermediates: chain}); err == nil {
				return nil
			}
			return &TrustError{Fingerprint: got, Changed: trust != ""}
		},
	}
}

func sshFingerprint(key []byte) string {
	sum := sha256.Sum256(key)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// notFound marks an error as a missing file for the callers above.
func notFound(p string) error {
	return fmt.Errorf("„%s“: %w", path.Base(p), store.ErrNotFound)
}

func errExists(p string) error {
	return fmt.Errorf("„%s“: %w", path.Base(p), store.ErrExists)
}
