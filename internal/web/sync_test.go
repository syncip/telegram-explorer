package web

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"telegram-explorer/internal/sftpd"
	"telegram-explorer/internal/store"
)

// These tests act like the sync tools people point at the server: Obsidian
// plugins, sshfs, WinSCP and OpenSSH, partly while the web editor has the
// same file open.

func (e *env) sftp() func() *sftp.Client {
	e.t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	e.must("POST", "/api/settings/sftp/keys", map[string]string{"current": "kennwort123", "keys": string(ssh.MarshalAuthorizedKey(signer.PublicKey()))})
	ctx, cancel := context.WithCancel(context.Background())
	e.t.Cleanup(cancel)
	server := &sftpd.Server{Addr: freeAddr(e.t), Engine: e.engine, Auth: e.auth}
	go server.Run(ctx)
	e.sftpAddrs = append(e.sftpAddrs, server.Addr)
	return func() *sftp.Client {
		e.t.Helper()
		var conn *ssh.Client
		eventually(e.t, "SFTP login", func() (ok bool) {
			c, err := ssh.Dial("tcp", server.Addr, &ssh.ClientConfig{User: "martin", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: ssh.InsecureIgnoreHostKey()})
			conn = c
			return err == nil
		})
		c, err := sftp.NewClient(conn)
		if err != nil {
			e.t.Fatal(err)
		}
		e.t.Cleanup(func() { c.Close(); conn.Close() })
		return c
	}
}

func put(t *testing.T, c *sftp.Client, path, text string) {
	t.Helper()
	f, err := c.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, c *sftp.Client, path string) string {
	t.Helper()
	f, err := c.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (e *env) share(id int64) string {
	var share struct{ Token string }
	json.Unmarshal(e.must("POST", "/api/shares", map[string]any{"nodeId": id}), &share)
	return share.Token
}

// editor is a client of the live editor that applies what the server sends.
type editor struct {
	e       *env
	id      int64
	name    string
	epoch   string
	version int
	text    []uint16
}

func (e *env) editor(id int64, name string) *editor {
	e.t.Helper()
	j := e.liveJoin(id, name)
	return &editor{e: e, id: id, name: name, epoch: j.Epoch, version: j.Version, text: u16(j.Doc)}
}

func (d *editor) pull() livePulled {
	d.e.t.Helper()
	p := d.e.livePull(d.id, d.epoch, d.name, d.version, -1)
	for _, u := range p.Updates {
		c, err := parseChanges(u.Changes)
		if err == nil {
			d.text, err = c.apply(d.text)
		}
		if err != nil {
			d.e.t.Fatalf("change %s: %v", u.Changes, err)
		}
	}
	d.version += len(p.Updates)
	return p
}

func (d *editor) String() string { return s16(d.text) }

// insert types text in front of what follows before.
func (d *editor) insert(before, text string) {
	d.e.t.Helper()
	for range 50 {
		at := strings.Index(d.String(), before)
		if at < 0 {
			d.e.t.Fatalf("%q not in %q", before, d.String())
		}
		at = len(u16(d.String()[:at]))
		parts := []any{at, append([]any{0}, lines(text)...), len(d.text) - at}
		if parts[2] == 0 {
			parts = parts[:2]
		}
		if at == 0 {
			parts = parts[1:]
		}
		raw, _ := json.Marshal(parts)
		if d.e.livePush(d.id, d.epoch, d.name, d.version, string(raw)) {
			d.pull()
			return
		}
		d.pull()
	}
	d.e.t.Fatal("push never accepted")
}

func lines(s string) (out []any) {
	for _, l := range strings.Split(s, "\n") {
		out = append(out, l)
	}
	return out
}

func (d *editor) leave() {
	d.e.t.Helper()
	d.e.must("POST", fmt.Sprintf("/api/live/%d/leave", d.id), map[string]string{"epoch": d.epoch, "clientID": d.name})
}

func (d *editor) shows(want string) {
	d.e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if d.pull(); d.String() == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	d.e.t.Fatalf("editor shows %q, want %q", d.String(), want)
}

func TestSFTPReplaceByRename(t *testing.T) {
	e := newEnv(t)
	e.setup()
	id := e.upload(store.RootID, "n.md", []byte("alt"), true)
	token := e.share(id)
	c := e.sftp()()
	put(t, c, "/n.md.tmp.1", "neu")
	if err := c.PosixRename("/n.md.tmp.1", "/n.md"); err != nil {
		t.Fatalf("posix-rename onto an existing file: %v", err)
	}
	if got := get(t, c, "/n.md"); got != "neu" {
		t.Fatalf("content: %q", got)
	}
	if got := string(e.must("GET", "/s/"+token+"/dl", nil)); got != "neu" {
		t.Fatalf("share: %q", got)
	}
	if old, _ := e.engine.Store.Get(id); old.TrashedAt == 0 {
		t.Fatal("the old version is not in the trash")
	}
	// A plain rename must not replace anything, and a refused one changes nothing.
	put(t, c, "/x.md", "x")
	if err := c.Rename("/x.md", "/n.md"); err == nil {
		t.Fatal("plain rename replaced a file")
	}
	c.Mkdir("/ordner")
	if err := c.PosixRename("/ordner", "/n.md"); err == nil {
		t.Fatal("a folder replaced a file")
	}
	if got := get(t, c, "/n.md"); got != "neu" {
		t.Fatalf("after refused renames: %q", got)
	}
}

func TestSFTPOverwriteKeepsShareAndEncryption(t *testing.T) {
	e := newEnv(t)
	e.setup()
	plain, _ := e.engine.Store.Mkdir(store.RootID, "offen")
	e.engine.Store.SetPolicy(plain.ID, store.PolicyPlain)
	id := e.upload(plain.ID, "geheim.md", []byte("alt"), true)
	token := e.share(id)
	c := e.sftp()()
	put(t, c, "/offen/geheim.md", "neu")
	n, _ := e.engine.Store.Child(plain.ID, "geheim.md")
	if !n.Encrypted {
		t.Error("an encrypted file became readable for Telegram")
	}
	if res, got := e.do("GET", "/s/"+token+"/dl", nil); string(got) != "neu" {
		t.Errorf("share: %d %q", res.StatusCode, got)
	}
}

func TestSFTPPartialWrites(t *testing.T) {
	e := newEnv(t)
	e.setup()
	c := e.sftp()()
	put(t, c, "/a.txt", "0123456789")
	write := func(flags int, at int64, text string) error {
		f, err := c.OpenFile("/a.txt", flags)
		if err != nil {
			return err
		}
		if _, err := f.WriteAt([]byte(text), at); err != nil {
			return err
		}
		return f.Close()
	}
	if err := write(os.O_WRONLY, 3, "abc"); err != nil {
		t.Fatal(err)
	}
	if got := get(t, c, "/a.txt"); got != "012abc6789" {
		t.Errorf("write in the middle: %q", got)
	}
	put(t, c, "/a.txt", "0123")
	if err := write(os.O_WRONLY|os.O_APPEND, 4, "45"); err != nil {
		t.Fatal(err)
	}
	if got := get(t, c, "/a.txt"); got != "012345" {
		t.Errorf("append: %q", got)
	}
	if err := write(os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0, "x"); err == nil {
		t.Error("exclusive create replaced a file")
	}
	// Reading and writing through one handle.
	f, err := c.OpenFile("/a.txt", os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 6)
	if _, err := f.ReadAt(buf, 0); err != nil || string(buf) != "012345" {
		t.Errorf("read from a read-write handle: %q %v", buf, err)
	}
	if err := f.Truncate(2); err != nil {
		t.Error(err)
	}
	f.Close()
	if got := get(t, c, "/a.txt"); got != "01" {
		t.Errorf("truncate: %q", got)
	}
}

func TestSFTPModificationTime(t *testing.T) {
	e := newEnv(t)
	e.setup()
	c := e.sftp()()
	put(t, c, "/a.txt", "alt")
	want := time.Unix(1700000000, 0)
	// OpenSSH's "put -p" sets the time through the open handle.
	f, _ := c.Create("/a.txt")
	f.Write([]byte("neu"))
	if err := c.Chtimes("/a.txt", want, want); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if st, _ := c.Stat("/a.txt"); !st.ModTime().Equal(want) {
		t.Errorf("time set before closing: %v", st.ModTime())
	}
	// Two versions never carry the same time, or a client cannot tell them apart.
	put(t, c, "/b.txt", "1")
	a, _ := c.Stat("/b.txt")
	put(t, c, "/b.txt", "2")
	b, _ := c.Stat("/b.txt")
	if !b.ModTime().After(a.ModTime()) {
		t.Errorf("same time for two versions: %v %v", a.ModTime(), b.ModTime())
	}
}

func TestSFTPReadWhileReplaced(t *testing.T) {
	e := newEnv(t)
	e.setup()
	dial := e.sftp()
	a, b := dial(), dial()
	long := strings.Repeat("lang ", 20000)
	put(t, a, "/a.txt", long)
	f, err := a.Open("/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	put(t, b, "/a.txt", "kurz")
	// The handle stays on its version, so the size it reports has to match.
	if st, err := f.Stat(); err != nil || st.Size() != int64(len(long)) {
		t.Errorf("size of the open file: %v %v", st.Size(), err)
	}
	var out bytes.Buffer
	if _, err := f.WriteTo(&out); err != nil || out.String() != long {
		t.Errorf("read %d bytes: %v", out.Len(), err)
	}
	f.Close()
	if got := get(t, a, "/a.txt"); got != "kurz" {
		t.Errorf("afterwards: %q", got)
	}
}

func TestUploadIntoDeletedFolder(t *testing.T) {
	e := newEnv(t)
	e.setup()
	c := e.sftp()()
	c.Mkdir("/weg")
	f, err := c.Create("/weg/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("text"))
	folder, _ := e.engine.Store.Child(store.RootID, "weg")
	e.engine.Delete(folder.ID)
	if err := f.Close(); err == nil {
		t.Fatal("the upload vanished in a deleted folder without an error")
	}
}

func TestEditorGetsSFTPChanges(t *testing.T) {
	e := newEnv(t)
	e.setup()
	c := e.sftp()()
	put(t, c, "/n.md", "eins\nzwei\ndrei\n")
	n, _ := e.engine.Store.Child(store.RootID, "n.md")
	ed := e.editor(n.ID, "A")

	// Nothing unsaved: the editor just shows the new text.
	put(t, c, "/n.md", "eins\nzwei\ndrei 👋\n")
	ed.shows("eins\nzwei\ndrei 👋\n")
	if p := ed.pull(); p.State.Pending {
		t.Fatal("taking over a change must not store the file again")
	}

	// Both sides changed something: both changes survive, also in the file.
	ed.insert("eins", "null\n")
	put(t, c, "/n.md", "eins\nzwei\ndrei 👋\nvier\n")
	ed.shows("null\neins\nzwei\ndrei 👋\nvier\n")
	ed.leave()
	eventually(t, "merged text in the file", func() bool { return get(t, c, "/n.md") == "null\neins\nzwei\ndrei 👋\nvier\n" })
}

func TestSecondEditorJoinsSameSession(t *testing.T) {
	e := newEnv(t)
	e.setup()
	c := e.sftp()()
	put(t, c, "/n.md", "a\n")
	n, _ := e.engine.Store.Child(store.RootID, "n.md")
	first := e.editor(n.ID, "A")
	put(t, c, "/n.md", "a\nb\n")
	n, _ = e.engine.Store.Child(store.RootID, "n.md")
	second := e.editor(n.ID, "B")
	if first.epoch != second.epoch {
		t.Fatal("two sessions for one file overwrite each other")
	}
	if second.String() != "a\nb\n" {
		t.Fatalf("second editor: %q", second.String())
	}
}

// A sync client that has not fetched the editor's latest version uploads its
// own: what the editor stored in the meantime must survive.
func TestStaleClientKeepsEditorText(t *testing.T) {
	e := newEnv(t)
	e.setup()
	c := e.sftp()()
	put(t, c, "/n.md", "eins\nzwei\n")
	n, _ := e.engine.Store.Child(store.RootID, "n.md")
	ed := e.editor(n.ID, "A")
	ed.insert("eins", "Editor\n")
	e.server.FlushLive()
	put(t, c, "/n.md", "eins\nzwei\nObsidian\n")
	ed.shows("Editor\neins\nzwei\nObsidian\n")

	// Once the client has fetched the version, a deletion is meant that way.
	e.server.FlushLive()
	if got := get(t, c, "/n.md"); got != "Editor\neins\nzwei\nObsidian\n" {
		t.Fatalf("file: %q", got)
	}
	put(t, c, "/n.md", "eins\nzwei\nObsidian\n")
	ed.shows("eins\nzwei\nObsidian\n")
}

func TestListingShowsEditorText(t *testing.T) {
	e := newEnv(t)
	e.setup()
	c := e.sftp()()
	put(t, c, "/n.md", "a")
	n, _ := e.engine.Store.Child(store.RootID, "n.md")
	ed := e.editor(n.ID, "A")
	ed.insert("a", "neu ")
	list, err := c.ReadDir("/")
	if err != nil || len(list) != 1 || list[0].Size() != 5 {
		t.Fatalf("listing: %v %v", list, err)
	}
	if got := get(t, c, "/n.md"); got != "neu a" {
		t.Fatalf("file: %q", got)
	}
}

// Tools without posix-rename delete the file and rename the new one into place.
func TestEditorSurvivesDeleteAndRename(t *testing.T) {
	e := newEnv(t)
	e.setup()
	c := e.sftp()()
	put(t, c, "/n.md", "a\n")
	n, _ := e.engine.Store.Child(store.RootID, "n.md")
	ed := e.editor(n.ID, "A")
	ed.insert("a", "Editor\n")
	put(t, c, "/n.md.tmp", "a\nObsidian\n")
	c.Remove("/n.md")
	time.Sleep(1200 * time.Millisecond) // the session notices the gap
	c.Rename("/n.md.tmp", "/n.md")
	ed.shows("Editor\na\nObsidian\n")
	if p := ed.pull(); p.State.Gone {
		t.Fatal("the session gave up")
	}
	// A renamed note stays the same session.
	c.Rename("/n.md", "/anders.md")
	ed.insert("a", "noch da\n")
	ed.leave()
	eventually(t, "renamed file has the text", func() bool {
		_, err := e.engine.Store.Child(store.RootID, "n.md")
		return err != nil && get(t, c, "/anders.md") == "Editor\nnoch da\na\nObsidian\n"
	})
}

func TestRestoreVersionWhileOpen(t *testing.T) {
	e := newEnv(t)
	e.setup()
	c := e.sftp()()
	put(t, c, "/n.md", "alt\n")
	first, _ := e.engine.Store.Child(store.RootID, "n.md")
	put(t, c, "/n.md", "neu\n")
	n, _ := e.engine.Store.Child(store.RootID, "n.md")
	ed := e.editor(n.ID, "A")
	ed.insert("neu", "getippt\n")
	e.must("POST", fmt.Sprintf("/api/nodes/%d/versions/%d", n.ID, first.ID), nil)
	ed.shows("alt\n")
	if got := get(t, c, "/n.md"); got != "alt\n" {
		t.Fatalf("file: %q", got)
	}
	cur, _ := e.engine.Store.Child(store.RootID, "n.md")
	if list, _ := e.engine.Store.Versions(cur); len(list) != 2 || list[0].Size != int64(len("getippt\nneu\n")) {
		t.Fatalf("typed text is no version: %+v", list)
	}
	if cur.MTime <= n.MTime {
		t.Fatal("a sync client would take the restored version for outdated")
	}
}

func TestRecreateDeletedFile(t *testing.T) {
	old := liveGoneWait
	t.Cleanup(func() { liveGoneWait = old })
	liveGoneWait = 0
	e := newEnv(t)
	e.setup()
	c := e.sftp()()
	put(t, c, "/n.md", "a\n")
	n, _ := e.engine.Store.Child(store.RootID, "n.md")
	ed := e.editor(n.ID, "A")
	c.Remove("/n.md")
	eventually(t, "the editor is not told", func() bool { return ed.pull().State.Gone })
	e.must("POST", fmt.Sprintf("/api/live/%d/recreate", n.ID), map[string]string{"epoch": ed.epoch})
	if ed.pull().State.Gone || get(t, c, "/n.md") != "a\n" {
		t.Fatal("not recreated")
	}
	// A file that is no text ends the session instead of being mangled.
	put(t, c, "/n.md", "\xff\xfe\x00")
	eventually(t, "binary file accepted", func() bool { return ed.pull().State.Gone })
	if get(t, c, "/n.md") != "\xff\xfe\x00" {
		t.Fatal("binary file changed")
	}
}

func TestDraftDoesNotReplaceNewerFile(t *testing.T) {
	e := newEnv(t)
	e.setup()
	c := e.sftp()()
	put(t, c, "/n.md", "a")
	n, _ := e.engine.Store.Child(store.RootID, "n.md")
	e.server.liveInit()
	os.MkdirAll(e.server.draftDir(), 0o700)
	e.server.liveDraft(&liveDoc{epoch: "e1", node: n, text: u16("Entwurf")})
	put(t, c, "/n.md", "von Obsidian")
	e.server.liveRecover()
	if got := get(t, c, "/n.md"); got != "von Obsidian" {
		t.Fatalf("file: %q", got)
	}
	if got := get(t, c, "/n (Entwurf).md"); got != "Entwurf" {
		t.Fatalf("draft: %q", got)
	}
}

// Two editors and a sync client that fetches, changes and uploads, all at once.
func TestConcurrentEditing(t *testing.T) {
	e := newEnv(t)
	e.setup()
	dial := e.sftp()
	c := dial()
	put(t, c, "/n.md", "ENDE A\nENDE B\nENDE C\n")
	n, _ := e.engine.Store.Child(store.RootID, "n.md")
	const rounds = 15
	var wg sync.WaitGroup
	for _, name := range []string{"A", "B"} {
		ed := e.editor(n.ID, name)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range rounds {
				ed.insert("ENDE "+name, fmt.Sprintf("%s%d\n", name, i))
				time.Sleep(15 * time.Millisecond)
			}
			ed.leave()
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range rounds {
			text := get(t, c, "/n.md")
			time.Sleep(10 * time.Millisecond)
			put(t, c, "/n.md.tmp", strings.Replace(text, "ENDE C", fmt.Sprintf("C%d\nENDE C", i), 1))
			if err := c.PosixRename("/n.md.tmp", "/n.md"); err != nil {
				t.Error(err)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	wg.Wait()
	var want strings.Builder
	for _, name := range []string{"A", "B", "C"} {
		for i := range rounds {
			fmt.Fprintf(&want, "%s%d\n", name, i)
		}
		want.WriteString("ENDE " + name + "\n")
	}
	last := ""
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if last = get(t, c, "/n.md"); last == want.String() {
			return
		}
	}
	t.Fatalf("lost changes:\n%s", last)
}

// A picture uploaded under a temporary name is a picture afterwards.
func TestTypeFollowsName(t *testing.T) {
	e := newEnv(t)
	e.setup()
	c := e.sftp()()
	f, err := c.Create("/bild.png.tmp.1")
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("x"))
	f.Close()
	if err := c.PosixRename("/bild.png.tmp.1", "/bild.png"); err != nil {
		t.Fatal(err)
	}
	n, err := e.engine.Store.Child(store.RootID, "bild.png")
	if err != nil || n.Mime != "image/png" {
		t.Fatalf("got %+v, %v", n, err)
	}
}

// An editor that has not typed yet gets an empty list, not null.
func TestPullWithoutUpdates(t *testing.T) {
	e := newEnv(t)
	e.setup()
	id := e.upload(store.RootID, "n.md", []byte("a\n"), false)
	j := e.liveJoin(id, "A")
	body := e.must("GET", fmt.Sprintf("/api/live/%d/pull?epoch=%s&clientID=A&version=0&rev=-1", id, j.Epoch), nil)
	if !strings.Contains(string(body), `"updates":[]`) {
		t.Fatalf("got %s", body)
	}
}
