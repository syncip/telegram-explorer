package web

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"telegram-explorer/internal/auth"
	"telegram-explorer/internal/davd"
	"telegram-explorer/internal/sftpd"
	"telegram-explorer/internal/store"
	"telegram-explorer/internal/thumbs"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal(what)
}

func (e *env) logged(part string) bool {
	list, _ := e.engine.Store.Events("", "", 100)
	for _, ev := range list {
		if strings.Contains(ev.Message, part) {
			return true
		}
	}
	return false
}

func TestSecondFactorNeedsPassword(t *testing.T) {
	e := newEnv(t)
	e.setup()
	if res, _ := e.do("POST", "/api/settings/totp/begin", map[string]string{}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("without password: %d", res.StatusCode)
	}
	var out struct{ Secret, QR string }
	json.Unmarshal(e.must("POST", "/api/settings/totp/begin", map[string]string{"current": "kennwort123"}), &out)
	if out.Secret == "" || !strings.HasPrefix(out.QR, "data:image/png;base64,") {
		t.Fatalf("%+v", out)
	}
	u, _ := e.auth.User()
	u.TOTP = out.Secret
	e.auth.Save(u)
	if res, _ := e.do("POST", "/api/settings/totp/begin", map[string]string{"current": "kennwort123"}); res.StatusCode != http.StatusConflict {
		t.Fatalf("replacing an active factor: %d", res.StatusCode)
	}
	last := 0
	for range 7 {
		res, _ := e.do("POST", "/api/settings/totp/disable", map[string]string{"current": "falsch"})
		last = res.StatusCode
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("guessing the password: %d", last)
	}
}

func TestAbortedSFTPUpload(t *testing.T) {
	e := newEnv(t)
	e.setup()
	id := e.upload(store.RootID, "wichtig.bin", []byte("alter inhalt"), true)
	e.waitReady(id)

	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	e.must("POST", "/api/settings/sftp/keys", map[string]string{"current": "kennwort123", "keys": string(ssh.MarshalAuthorizedKey(signer.PublicKey()))})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := &sftpd.Server{Addr: freeAddr(t), Engine: e.engine, Auth: e.auth}
	go server.Run(ctx)
	var conn *ssh.Client
	dial := func(s ssh.Signer) (err error) {
		conn, err = ssh.Dial("tcp", server.Addr, &ssh.ClientConfig{User: "martin", Auth: []ssh.AuthMethod{ssh.PublicKeys(s)}, HostKeyCallback: ssh.InsecureIgnoreHostKey()})
		return err
	}
	eventually(t, "login with a key", func() bool { return dial(signer) == nil })
	client, err := sftp.NewClient(conn)
	if err != nil {
		t.Fatal(err)
	}
	f, err := client.Create("/wichtig.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("halb")); err != nil {
		t.Fatal(err)
	}
	server.Kick() // the connection breaks
	eventually(t, "abort is not logged", func() bool { return e.logged("SFTP-Upload „wichtig.bin“ abgebrochen") })
	if n, err := e.engine.Store.Child(store.RootID, "wichtig.bin"); err != nil || n.ID != id {
		t.Fatalf("the old file was replaced: %+v %v", n, err)
	}
	left, _ := filepath.Glob(filepath.Join(e.engine.Dir, "in-*"))
	if len(left) != 0 {
		t.Fatalf("stage files left: %v", left)
	}

	_, priv, _ = ed25519.GenerateKey(rand.Reader)
	other, _ := ssh.NewSignerFromKey(priv)
	if dial(other) == nil {
		t.Fatal("an unknown key got in")
	}
	// A complete upload still works.
	if err := dial(signer); err != nil {
		t.Fatal(err)
	}
	client, _ = sftp.NewClient(conn)
	f, _ = client.Create("/wichtig.bin")
	f.Write([]byte("neu"))
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if n, _ := e.engine.Store.Child(store.RootID, "wichtig.bin"); n.ID == id || n.Size != 3 {
		t.Fatalf("complete upload: %+v", n)
	}
}

func TestAbortedWebDAVUploadAndCertificate(t *testing.T) {
	e := newEnv(t)
	e.setup()
	id := e.upload(store.RootID, "wichtig.bin", []byte("alter inhalt"), true)
	u, _ := e.auth.User()
	u.WebDAV, _ = auth.HashPassword("dav-kennwort")
	e.auth.Save(u)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := &davd.Server{Addr: freeAddr(t), Hosts: "nas.example.com", Engine: e.engine, Auth: e.auth}
	e.server.WebDAV = server
	go server.Run(ctx)

	var conn *tls.Conn
	eventually(t, "connect", func() (ok bool) {
		var err error
		conn, err = tls.Dial("tcp", server.Addr, &tls.Config{InsecureSkipVerify: true})
		return err == nil
	})
	fmt.Fprintf(conn, "PUT /wichtig.bin HTTP/1.1\r\nHost: x\r\nAuthorization: Basic %s\r\nContent-Length: 1000\r\n\r\nhalb",
		base64.StdEncoding.EncodeToString([]byte("martin:dav-kennwort")))
	conn.Close()
	eventually(t, "abort is not logged", func() bool { return e.logged("WebDAV-Upload „wichtig.bin“ abgebrochen") })
	if n, err := e.engine.Store.Child(store.RootID, "wichtig.bin"); err != nil || n.ID != id {
		t.Fatalf("the old file was replaced: %+v %v", n, err)
	}

	info, err := server.Cert()
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(info.PEM)
	cert, _ := x509.ParseCertificate(block.Bytes)
	if !cert.PermittedDNSDomainsCritical || len(cert.PermittedDNSDomains) != 2 || len(cert.ExcludedIPRanges) != 2 || !cert.MaxPathLenZero {
		t.Fatalf("certificate is not limited to its names: %+v", cert.PermittedDNSDomains)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	for host, want := range map[string]bool{"nas.example.com": true, "localhost": true, "example.org": false} {
		if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: host}); (err == nil) != want {
			t.Errorf("%s: %v", host, err)
		}
	}
	e.must("POST", "/api/settings/webdav/cert", nil)
	if fresh, _ := server.Cert(); fresh.Fingerprint == info.Fingerprint {
		t.Fatal("certificate was not replaced")
	}
}

func TestZipKeepsSameNames(t *testing.T) {
	e := newEnv(t)
	e.setup()
	a, _ := e.engine.Store.Mkdir(store.RootID, "a")
	b, _ := e.engine.Store.Mkdir(store.RootID, "b")
	sub1, _ := e.engine.Store.Mkdir(a.ID, "Bilder")
	sub2, _ := e.engine.Store.Mkdir(b.ID, "Bilder")
	ids := []int64{
		e.upload(a.ID, "notiz.txt", []byte("eins"), true),
		e.upload(b.ID, "notiz.txt", []byte("zwei"), true),
		sub1.ID, sub2.ID,
	}
	e.upload(sub1.ID, "x.txt", []byte("drei"), true)
	e.upload(sub2.ID, "x.txt", []byte("vier"), true)
	path := "/api/zip?ids=" + strings.Trim(strings.Join(strings.Fields(fmt.Sprint(ids)), ","), "[]")
	data := e.must("GET", path, nil)
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		r, _ := f.Open()
		raw, _ := io.ReadAll(r)
		got[f.Name] = string(raw)
	}
	want := map[string]string{"notiz.txt": "eins", "notiz (2).txt": "zwei", "Bilder/x.txt": "drei", "Bilder (2)/x.txt": "vier"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v", got)
	}
}

func TestHeadOfSharedFolder(t *testing.T) {
	e := newEnv(t)
	e.setup()
	dir, _ := e.engine.Store.Mkdir(store.RootID, "ordner")
	n, err := e.engine.Store.InsertFile(&store.Node{ParentID: dir.ID, Name: "fehlt.bin", Size: 5, State: store.StateReady}, false)
	if err != nil {
		t.Fatal(err)
	}
	var share struct{ Token string }
	json.Unmarshal(e.must("POST", "/api/shares", map[string]any{"nodeId": dir.ID}), &share)
	// The file cannot be read, so building the archive would log an error.
	if res, _ := e.do("HEAD", "/s/"+share.Token+"/dl", nil); res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("head: %d", res.StatusCode)
	}
	if e.logged("ZIP abgebrochen bei „" + n.Name) {
		t.Fatal("HEAD read the files")
	}
}

func TestVersions(t *testing.T) {
	e := newEnv(t)
	e.setup()
	first := e.upload(store.RootID, "a.txt", []byte("eins"), true)
	var share struct{ Token string }
	json.Unmarshal(e.must("POST", "/api/shares", map[string]any{"nodeId": first}), &share)
	var second struct{ ID int64 }
	json.Unmarshal(e.must("PUT", fmt.Sprintf("/api/nodes/%d/content", first), []byte("zwei")), &second)
	other := e.upload(store.RootID, "b.txt", []byte("fremd"), true)
	e.must("POST", "/api/delete", map[string]any{"ids": []int64{other}})

	var list []struct{ ID int64 }
	json.Unmarshal(e.must("GET", fmt.Sprintf("/api/nodes/%d/versions", second.ID), nil), &list)
	if len(list) != 1 || list[0].ID != first {
		t.Fatalf("versions: %+v", list)
	}
	if res, _ := e.do("POST", fmt.Sprintf("/api/nodes/%d/versions/%d", second.ID, other), nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("version of another file: %d", res.StatusCode)
	}
	if n, _ := e.engine.Store.Get(second.ID); n.TrashedAt != 0 {
		t.Fatal("a refused restore changed the file")
	}
	e.must("POST", fmt.Sprintf("/api/nodes/%d/versions/%d", second.ID, first), nil)
	if n, _ := e.engine.Store.Child(store.RootID, "a.txt"); n.ID != first {
		t.Fatalf("current: %+v", n)
	}
	if got := e.must("GET", "/s/"+share.Token, nil); string(got) != "eins" {
		t.Fatalf("share after restore: %q", got)
	}
}

func TestPurgeRemovesPreviews(t *testing.T) {
	e := newEnv(t)
	dir := t.TempDir()
	e.server.Thumbs = &thumbs.Maker{Dir: dir, Vault: e.engine.Vault,
		Open: func(ctx context.Context, n *store.Node) (thumbs.Source, error) { return e.engine.Open(ctx, n) }}
	e.setup()
	folder, _ := e.engine.Store.Mkdir(store.RootID, "fotos")
	id := e.upload(folder.ID, "foto.jpg", testJPEG(t, 600, 400), false)
	e.must("GET", fmt.Sprintf("/api/nodes/%d/thumb", id), nil)
	count := func() int { list, _ := os.ReadDir(dir); return len(list) }
	if count() == 0 {
		t.Fatal("no preview was made")
	}
	e.waitReady(id)
	// The janitor purges through the engine, without the web handlers.
	e.engine.Delete(folder.ID)
	if err := e.engine.Purge(folder.ID); err != nil {
		t.Fatal(err)
	}
	if count() != 0 {
		t.Fatal("the preview is still there")
	}
}

func TestDraftsAreEncrypted(t *testing.T) {
	e := newEnv(t)
	e.setup()
	id := e.upload(store.RootID, "geheim.txt", []byte("alt"), true)
	n, _ := e.engine.Store.Get(id)
	d := &liveDoc{epoch: "e1", node: n, text: []uint16{'n', 'e', 'u'}}
	if err := os.MkdirAll(e.server.draftDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	e.server.liveDraft(d)
	raw, err := os.ReadFile(e.server.draftPath(d))
	if err != nil || bytes.Contains(raw, []byte("geheim")) || bytes.Contains(raw, []byte("content")) {
		t.Fatalf("draft is readable: %v", err)
	}
	e.server.liveRecover()
	cur, _ := e.engine.Store.Child(store.RootID, "geheim.txt")
	if got := e.must("GET", fmt.Sprintf("/api/nodes/%d/content", cur.ID), nil); string(got) != "neu" {
		t.Fatalf("recovered %q", got)
	}
	// Drafts of older versions are plain JSON.
	old, _ := json.Marshal(draft{Node: cur.ID, Parent: store.RootID, Name: "geheim.txt", Content: []byte("noch älter")})
	os.WriteFile(filepath.Join(e.server.draftDir(), "e2.json"), old, 0o600)
	e.server.liveRecover()
	cur, _ = e.engine.Store.Child(store.RootID, "geheim.txt")
	if got := e.must("GET", fmt.Sprintf("/api/nodes/%d/content", cur.ID), nil); string(got) != "noch älter" {
		t.Fatalf("recovered %q", got)
	}
}

func TestLockRoute(t *testing.T) {
	e := newEnv(t)
	e.setup()
	if res, _ := e.do("POST", "/api/lock", nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("not wired up: %d", res.StatusCode)
	}
	locked := make(chan struct{})
	e.server.OnLock = func() { close(locked) }
	e.must("POST", "/api/lock", nil)
	select {
	case <-locked:
	case <-time.After(5 * time.Second):
		t.Fatal("not locked")
	}
}

func TestStaticFiles(t *testing.T) {
	big := strings.Repeat("console.log(1);", 1000)
	h := static(fstest.MapFS{"index.html": {Data: []byte("ui")}, "assets/a-1.js": {Data: []byte(big)}})
	e := newEnv(t)
	e.srv.Config.Handler = h

	res, body := e.do("GET", "/assets/a-1.js", nil, "Accept-Encoding", "gzip")
	if res.Header.Get("Content-Encoding") != "gzip" || !strings.Contains(res.Header.Get("Cache-Control"), "immutable") || !strings.Contains(res.Header.Get("Content-Type"), "javascript") {
		t.Fatalf("headers: %v", res.Header)
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(zr); string(got) != big {
		t.Fatal("wrong content")
	}
	if res, body = e.do("GET", "/assets/a-1.js", nil, "Accept-Encoding", "identity"); res.Header.Get("Content-Encoding") != "" || string(body) != big {
		t.Fatal("uncompressed request")
	}
	res, body = e.do("GET", "/", nil)
	if string(body) != "ui" || res.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("index: %q %v", body, res.Header)
	}
	if res, _ = e.do("GET", "/", nil, "If-None-Match", res.Header.Get("ETag")); res.StatusCode != http.StatusNotModified {
		t.Fatalf("unchanged index: %d", res.StatusCode)
	}
	for _, p := range []string{"/fehlt.js", "/assets/", "/../main.go"} {
		if res, _ = e.do("GET", p, nil); res.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: %d", p, res.StatusCode)
		}
	}
}

// A picture or link in a note can send any GET with the reader's session, so
// that alone must not shut the server down.
func TestMoveNeedsTicket(t *testing.T) {
	e := newEnv(t)
	e.setup()
	moved := make(chan struct{}, 1)
	e.server.OnMoved = func() { moved <- struct{}{} }
	for _, q := range []string{"1", "falsch"} {
		if res, _ := e.do("GET", "/api/backup/full?move="+q, nil); res.StatusCode != http.StatusForbidden {
			t.Fatalf("move=%s: %d", q, res.StatusCode)
		}
	}
	if e.server.movedAt() != "" {
		t.Fatal("the server was put out of service")
	}
	if res, _ := e.do("POST", "/api/backup/move", nil, "X-Telex", ""); res.StatusCode != http.StatusForbidden {
		t.Fatalf("ticket without the header: %d", res.StatusCode)
	}
	var out struct{ Ticket string }
	json.Unmarshal(e.must("POST", "/api/backup/move", nil), &out)
	e.must("GET", "/api/backup/full?move="+out.Ticket, nil)
	if e.server.movedAt() == "" {
		t.Fatal("the move did not happen")
	}
	if res, _ := e.do("GET", "/api/backup/full?move="+out.Ticket, nil); res.StatusCode != http.StatusForbidden {
		t.Fatalf("ticket used twice: %d", res.StatusCode)
	}
	<-moved
}

// Whoever sends the password form of a share slowly must not hold up others.
func TestSlowShareFormBlocksNobody(t *testing.T) {
	e := newEnv(t)
	e.setup()
	id := e.upload(store.RootID, "a.txt", []byte("a"), false)
	var share struct{ Token string }
	json.Unmarshal(e.must("POST", "/api/shares", map[string]any{"nodeId": id, "password": "geheim"}), &share)
	conn, err := net.Dial("tcp", strings.TrimPrefix(e.srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST /s/%s HTTP/1.1\r\nHost: x\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 100\r\n\r\npass", share.Token)
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	res, err := e.client.PostForm(e.srv.URL+"/s/"+share.Token, url.Values{"password": {"geheim"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther || time.Since(start) > 5*time.Second {
		t.Fatalf("got %d after %s", res.StatusCode, time.Since(start))
	}
}

// Connections that never log in are limited; the place is free again after.
func TestSFTPLimitsWaitingConnections(t *testing.T) {
	e := newEnv(t)
	e.setup()
	dial := e.sftp()
	dial() // logged in, does not count
	var addr string
	for _, c := range e.sftpAddrs {
		addr = c
	}
	var conns []net.Conn
	greeted := func() bool {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		conns = append(conns, c)
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, _ := c.Read(make([]byte, 4))
		return n > 0
	}
	open := 0
	for range 20 {
		if greeted() {
			open++
		}
	}
	if open != 16 {
		t.Fatalf("%d connections may wait, want 16", open)
	}
	for _, c := range conns {
		c.Close()
	}
	eventually(t, "login works again", greeted)
}
