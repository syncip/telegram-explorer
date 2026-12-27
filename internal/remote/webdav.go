package remote

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

type davFS struct {
	c      Config
	base   *url.URL // without a slash at the end of the path
	client *http.Client
}

func newWebDAV(c Config) (*davFS, error) {
	base, err := url.Parse(c.URL)
	if err != nil {
		return nil, err
	}
	base = base.JoinPath(c.Path)
	base.Path = strings.TrimRight(base.Path, "/")
	base.RawPath = ""
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 15 * time.Second}
	return &davFS{c: c, base: base, client: &http.Client{
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				conn, err := dialer.DialContext(ctx, network, addr)
				if err != nil {
					return nil, err
				}
				return davConn{conn}, nil
			},
			TLSClientConfig:     tlsConfig(base.Hostname(), c.Trust),
			TLSHandshakeTimeout: dialTimeout,
			MaxIdleConnsPerHost: 8,
			IdleConnTimeout:     90 * time.Second,
			// A server that refuses the login says so before the data is sent.
			ExpectContinueTimeout: 2 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if via[0].Method != http.MethodGet || len(via) > 5 {
				return http.ErrUseLastResponse
			}
			return nil
		},
	}}, nil
}

// davConn only watches writes: a server may take its time to answer, but data on
// its way has to move.
type davConn struct{ net.Conn }

func (c davConn) Write(b []byte) (int, error) {
	c.Conn.SetWriteDeadline(time.Now().Add(stall))
	return c.Conn.Write(b)
}

func (f *davFS) url(p string, dir bool) *url.URL {
	u := *f.base
	u.Path = strings.TrimRight(u.Path+path.Clean("/"+p), "/")
	if dir || u.Path == "" {
		u.Path += "/"
	}
	return &u
}

func (f *davFS) request(ctx context.Context, method string, u *url.URL, body io.Reader, header map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	if f.c.User != "" {
		req.SetBasicAuth(f.c.User, f.c.Password)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	if up, ok := body.(*countReader); ok {
		req.Header.Set("Expect", "100-continue")
		req.ContentLength = up.size
		if up.size == 0 {
			req.Body = http.NoBody
		}
	}
	res, err := f.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the address in front
		}
		if ctx.Err() == context.Canceled {
			return nil, context.Canceled
		}
		return nil, offline(err)
	}
	return res, nil
}

// do sends a request whose answer has no body worth reading.
func (f *davFS) do(ctx context.Context, method, p string, dir bool, body io.Reader, header map[string]string) error {
	res, err := f.request(ctx, method, f.url(p, dir), body, header)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 1<<16))
	if res.StatusCode == http.StatusMultiStatus {
		// DELETE and MOVE report parts that failed this way.
		return errors.New("Der Server konnte nicht alles ändern")
	}
	return davErr(p, res)
}

func davErr(p string, res *http.Response) error {
	switch c := res.StatusCode; {
	case c >= 200 && c < 300:
		return nil
	case c >= 300 && c < 400:
		return fmt.Errorf("Die Adresse leitet weiter nach %s, bitte diese eintragen", res.Header.Get("Location"))
	case c == http.StatusUnauthorized:
		if auth := res.Header.Get("WWW-Authenticate"); auth != "" && !strings.Contains(strings.ToLower(strings.Join(res.Header.Values("WWW-Authenticate"), ",")), "basic") {
			return errors.New("Der Server verlangt eine Anmeldung, die nicht unterstützt wird (nur Basic)")
		}
		return ErrAuth
	case c == http.StatusForbidden, c == http.StatusLocked:
		return fmt.Errorf("„%s“: %w", path.Base(p), ErrPermission)
	case c == http.StatusNotFound, c == http.StatusGone:
		return notFound(p)
	case c == http.StatusInsufficientStorage:
		return errors.New("Auf dem Server ist kein Platz mehr")
	case c == http.StatusMethodNotAllowed, c == http.StatusNotImplemented:
		return errors.New("Die Adresse ist kein WebDAV-Ordner (der Server lehnt den Zugriff ab)")
	default:
		return fmt.Errorf("Der Server meldet: %s", res.Status)
	}
}

type davStatus struct {
	Responses []struct {
		Href  string `xml:"DAV: href"`
		Stats []struct {
			Status string `xml:"DAV: status"`
			Prop   struct {
				Type struct {
					Collection *struct{} `xml:"DAV: collection"`
				} `xml:"DAV: resourcetype"`
				Length   string `xml:"DAV: getcontentlength"`
				Modified string `xml:"DAV: getlastmodified"`
			} `xml:"DAV: prop"`
		} `xml:"DAV: propstat"`
	} `xml:"DAV: response"`
}

const propfind = `<?xml version="1.0" encoding="utf-8"?><propfind xmlns="DAV:"><prop><resourcetype/><getcontentlength/><getlastmodified/></prop></propfind>`

// find asks for an entry (depth 0) or for a folder and what is in it (depth 1).
// The entry itself is returned apart from the others.
func (f *davFS) find(ctx context.Context, p, depth string) (self *Entry, list []Entry, err error) {
	u := f.url(p, depth == "1")
	res, err := f.request(ctx, "PROPFIND", u, strings.NewReader(propfind), map[string]string{"Depth": depth, "Content-Type": "application/xml; charset=utf-8"})
	if err != nil {
		return nil, nil, err
	}
	if loc := res.Header.Get("Location"); res.StatusCode/100 == 3 && depth == "0" {
		// Folders without a slash at the end are often sent on to one with it.
		if to, err := u.Parse(loc); err == nil && to.Host == u.Host && to.Scheme == u.Scheme && to.Path == u.Path+"/" {
			res.Body.Close()
			if res, err = f.request(ctx, "PROPFIND", to, strings.NewReader(propfind), map[string]string{"Depth": depth, "Content-Type": "application/xml; charset=utf-8"}); err != nil {
				return nil, nil, err
			}
		}
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusMultiStatus {
		if err := davErr(p, res); err != nil {
			return nil, nil, err
		}
		return nil, nil, errors.New("Die Adresse ist kein WebDAV-Ordner")
	}
	var ms davStatus
	if err := xml.NewDecoder(io.LimitReader(res.Body, 256<<20)).Decode(&ms); err != nil {
		return nil, nil, fmt.Errorf("Antwort des Servers nicht lesbar: %w", err)
	}
	own := strings.TrimRight(u.Path, "/")
	for _, r := range ms.Responses {
		href, err := url.Parse(strings.TrimSpace(r.Href))
		if err != nil {
			continue
		}
		full := strings.TrimRight(href.Path, "/")
		e := Entry{Name: path.Base(full)}
		for _, st := range r.Stats {
			if st.Status != "" && !strings.Contains(st.Status, " 200") {
				continue
			}
			if st.Prop.Type.Collection != nil {
				e.IsDir = true
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(st.Prop.Length), 10, 64); err == nil {
				e.Size = n
			}
			if t, err := http.ParseTime(strings.TrimSpace(st.Prop.Modified)); err == nil {
				e.MTime = t.Unix()
			}
		}
		if e.IsDir {
			e.Size = 0
		}
		if full == own || depth == "0" {
			self = &e
			continue
		}
		list = append(list, e)
	}
	return self, list, nil
}

func (f *davFS) List(ctx context.Context, p string) ([]Entry, error) {
	self, list, err := f.find(ctx, p, "1")
	if err != nil {
		return nil, err
	}
	if self != nil && !self.IsDir {
		return nil, errors.New("ist kein Ordner")
	}
	out := make([]Entry, 0, len(list))
	for _, e := range list {
		if !skipName(e.Name) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *davFS) Stat(ctx context.Context, p string) (Entry, error) {
	self, _, err := f.find(ctx, p, "0")
	if err != nil {
		return Entry{}, err
	}
	if self == nil {
		return Entry{}, notFound(p)
	}
	self.Name = path.Base(p)
	return *self, nil
}

func (f *davFS) Read(ctx context.Context, p string, off int64) (io.ReadCloser, error) {
	header := map[string]string{"Accept-Encoding": "identity"}
	if off > 0 {
		header["Range"] = fmt.Sprintf("bytes=%d-", off)
	}
	res, err := f.request(ctx, http.MethodGet, f.url(p, false), nil, header)
	if err != nil {
		return nil, err
	}
	if err := davErr(p, res); err != nil {
		res.Body.Close()
		return nil, err
	}
	if off > 0 && res.StatusCode != http.StatusPartialContent {
		// The server ignores ranges, so skip to the place.
		if _, err := io.CopyN(io.Discard, res.Body, off); err != nil {
			res.Body.Close()
			return nil, offline(err)
		}
	}
	return res.Body, nil
}

func (f *davFS) Write(ctx context.Context, p string, r io.Reader, size, mtime int64) error {
	temp := tempName(p)
	header := map[string]string{"Content-Type": "application/octet-stream"}
	if mtime > 0 {
		header["X-OC-Mtime"] = strconv.FormatInt(mtime, 10) // Nextcloud and ownCloud
	}
	counted := &countReader{r: r, size: size}
	err := f.do(ctx, http.MethodPut, temp, false, counted, header)
	if err == nil && size >= 0 {
		// Some servers keep what arrived when a connection breaks.
		var e Entry
		if e, err = f.Stat(ctx, temp); err == nil && e.Size != size {
			err = wrongSize(e.Size, size)
		}
	}
	if err == nil {
		err = f.move(ctx, temp, p, false, true)
	}
	if err != nil {
		clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		// The server may still be busy with the broken upload: the file is
		// locked, or only appears after the first try.
		for wait := 100 * time.Millisecond; f.do(clean, http.MethodDelete, temp, false, nil, nil) != nil && wait < time.Second; wait *= 3 {
			time.Sleep(wait)
		}
		if counted.err != nil {
			return counted.err
		}
	}
	return err
}

func (f *davFS) move(ctx context.Context, from, to string, dir, overwrite bool) error {
	header := map[string]string{"Destination": f.url(to, dir).String(), "Overwrite": "F"}
	if overwrite {
		header["Overwrite"] = "T"
	}
	res, err := f.request(ctx, "MOVE", f.url(from, dir), nil, header)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusPreconditionFailed {
		return errExists(to)
	}
	if res.StatusCode == http.StatusMultiStatus {
		return errors.New("Der Server konnte nicht alles verschieben")
	}
	return davErr(from, res)
}

func (f *davFS) Mkdir(ctx context.Context, p string) error {
	res, err := f.request(ctx, "MKCOL", f.url(p, true), nil, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusMethodNotAllowed {
		return errExists(p)
	}
	if res.StatusCode == http.StatusConflict {
		return notFound(path.Dir(p))
	}
	return davErr(p, res)
}

// Some servers insist on a slash after the names of folders, so both of these
// look first.
func (f *davFS) Rename(ctx context.Context, from, to string) error {
	e, err := f.Stat(ctx, from)
	if err != nil {
		return err
	}
	return f.move(ctx, from, to, e.IsDir, false)
}

func (f *davFS) Remove(ctx context.Context, p string) error {
	e, err := f.Stat(ctx, p)
	if err != nil {
		return err
	}
	return f.do(ctx, http.MethodDelete, p, e.IsDir, nil, nil)
}

func (f *davFS) Close() error {
	f.client.CloseIdleConnections()
	return nil
}
