package web

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/webdav"

	"telegram-explorer/internal/remote"
)

// addDAV connects a WebDAV server that shows a directory.
func (e *env) addDAV(name string) (id int64, dir string) {
	e.t.Helper()
	dir = e.t.TempDir()
	h := &webdav.Handler{FileSystem: webdav.Dir(dir), LockSystem: webdav.NewMemLS()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, p, _ := r.BasicAuth(); p != "davpass" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	e.t.Cleanup(srv.Close)
	var out struct{ Remote remote.Info }
	raw := e.must("POST", "/api/remotes", map[string]any{"name": name, "kind": "webdav", "url": srv.URL, "user": "u", "password": "davpass"})
	json.Unmarshal(raw, &out)
	if out.Remote.ID == 0 {
		e.t.Fatalf("add: %s", raw)
	}
	return out.Remote.ID, dir
}

type listing struct {
	Node     remoteNode
	Path     []remoteNode
	Children []remoteNode
	Uploads  []map[string]any
}

func (e *env) remoteList(id int64, p string) (out listing) {
	e.t.Helper()
	json.Unmarshal(e.must("GET", fmt.Sprintf("/api/remotes/%d/folder?path=%s", id, url.QueryEscape(p)), nil), &out)
	return out
}

func (e *env) drain() {
	e.t.Helper()
	for range 400 {
		list, err := e.server.Remotes.Transfers()
		if err != nil {
			e.t.Fatal(err)
		}
		if len(list) == 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	e.t.Fatalf("transfers left: %s", e.must("GET", "/api/transfers", nil))
}

func TestRemoteAPI(t *testing.T) {
	e := newEnv(t)
	e.setup()
	if res, body := e.do("POST", "/api/remotes", map[string]any{"name": "x", "kind": "webdav", "url": "http://127.0.0.1:1"}); res.StatusCode != http.StatusBadRequest {
		t.Fatalf("an unreachable server was accepted: %d %s", res.StatusCode, body)
	}
	id, dir := e.addDAV("Wolke")
	e.server.Remotes.Start(t.Context())
	if raw := string(e.must("GET", "/api/remotes", nil)); strings.Contains(raw, "davpass") || !strings.Contains(raw, `"hasPassword":true`) {
		t.Errorf("list: %s", raw)
	}
	base := fmt.Sprintf("/api/remotes/%d", id)
	ref := func(p string) string { return fmt.Sprintf("r%d:%s", id, p) }

	e.must("POST", base+"/mkdir", map[string]string{"path": "/", "name": "Bilder"})
	if res, _ := e.do("POST", base+"/mkdir", map[string]string{"path": "/", "name": "Bilder"}); res.StatusCode != http.StatusConflict {
		t.Errorf("a folder twice: %d", res.StatusCode)
	}
	if res, _ := e.do("POST", base+"/mkdir", map[string]string{"path": "/", "name": "../x"}); res.StatusCode != http.StatusBadRequest {
		t.Errorf("a path as name: %d", res.StatusCode)
	}

	// Upload in two parts.
	data := bytes.Repeat([]byte("0123456789"), 5000)
	var up struct{ ID string }
	json.Unmarshal(e.must("POST", "/api/uploads", map[string]any{"target": ref("/Bilder"), "name": "a.txt", "size": len(data)}), &up)
	e.must("PATCH", "/api/uploads/"+up.ID, data[:100], "X-Upload-Offset", "0")
	if l := e.remoteList(id, "/Bilder"); len(l.Uploads) != 1 || l.Uploads[0]["parentId"] != ref("/Bilder") {
		t.Errorf("open uploads: %+v", l.Uploads)
	}
	if raw := e.must("GET", "/api/nodes/1/uploads", nil); strings.TrimSpace(string(raw)) != "[]" {
		t.Errorf("the upload shows in the Telegram storage: %s", raw)
	}
	e.must("PATCH", "/api/uploads/"+up.ID, data[100:], "X-Upload-Offset", "100")
	e.drain()
	if got, _ := os.ReadFile(filepath.Join(dir, "Bilder", "a.txt")); !bytes.Equal(got, data) {
		t.Fatalf("%d bytes arrived", len(got))
	}
	if res, _ := e.do("POST", "/api/uploads", map[string]any{"target": ref("/Bilder"), "name": "a.txt", "size": 1}); res.StatusCode != http.StatusConflict {
		t.Errorf("an existing name without overwriting: %d", res.StatusCode)
	}

	l := e.remoteList(id, "/Bilder")
	if len(l.Children) != 1 || l.Children[0].ID != ref("/Bilder/a.txt") || l.Children[0].ParentID != ref("/Bilder") || l.Children[0].Size != int64(len(data)) {
		t.Fatalf("%+v", l.Children)
	}
	if len(l.Path) != 2 || l.Path[0].Name != "Wolke" || l.Path[1].Name != "Bilder" {
		t.Errorf("path: %+v", l.Path)
	}

	content := base + "/content?path=" + url.QueryEscape("/Bilder/a.txt")
	if res, got := e.do("GET", content, nil, "Range", "bytes=10-19"); res.StatusCode != http.StatusPartialContent || string(got) != "0123456789" {
		t.Errorf("range: %d %q", res.StatusCode, got)
	}
	if res, _ := e.do("GET", base+"/content?path=/fehlt", nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("missing file: %d", res.StatusCode)
	}

	// A link follows its file, also through a renamed folder.
	link := e.shared(map[string]any{"ref": ref("/Bilder/a.txt")})
	e.must("POST", base+"/rename", map[string]string{"path": "/Bilder", "name": "Fotos"})
	if _, got := e.visitor(link, browserUA).ask("GET", "/dl", nil); !bytes.Equal(got, data) {
		t.Errorf("shared file after renaming: %d bytes", len(got))
	}
	if l := e.remoteList(id, "/Fotos"); !l.Children[0].Shared {
		t.Error("the file is not marked as shared")
	}
	folder := e.shared(map[string]any{"ref": ref("/Fotos")})
	_, raw := e.visitor(folder, browserUA).ask("GET", "/dl", nil)
	if z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw))); err != nil || len(z.File) != 1 || z.File[0].Name != "Fotos/a.txt" {
		t.Errorf("shared folder: %v", err)
	}

	var found struct {
		Items    []remoteNode
		Complete bool
	}
	json.Unmarshal(e.must("GET", base+"/search?path=/&q=A.T", nil), &found)
	if len(found.Items) != 1 || !found.Complete {
		t.Errorf("search: %+v", found)
	}

	// To Telegram and back.
	e.must("POST", "/api/transfers", map[string]any{"sources": []string{ref("/Fotos")}, "target": "1"})
	e.drain()
	n, err := e.engine.Store.Child(1, "Fotos")
	if err != nil {
		t.Fatal(err)
	}
	e.must("POST", base+"/mkdir", map[string]string{"path": "/", "name": "Ziel"})
	e.must("POST", "/api/transfers", map[string]any{"sources": []string{fmt.Sprint(n.ID)}, "target": ref("/Ziel"), "move": true})
	e.drain()
	if got, _ := os.ReadFile(filepath.Join(dir, "Ziel", "Fotos", "a.txt")); !bytes.Equal(got, data) {
		t.Errorf("back from Telegram: %d bytes", len(got))
	}
	if _, err := e.engine.Store.Child(1, "Fotos"); err == nil {
		t.Error("the original of a move is still there")
	}

	if res, _ := e.do("POST", base+"/move", map[string]any{"paths": []string{"/Ziel/Fotos"}, "target": "/"}); res.StatusCode != http.StatusConflict {
		t.Errorf("moving onto a taken name: %d", res.StatusCode)
	}
	e.must("POST", base+"/move", map[string]any{"paths": []string{"/Fotos/a.txt"}, "target": "/Ziel"})
	if _, err := os.Stat(filepath.Join(dir, "Ziel", "a.txt")); err != nil {
		t.Error(err)
	}
}

func TestRemoteDelete(t *testing.T) {
	e := newEnv(t)
	e.setup()
	id, dir := e.addDAV("Wolke")
	base := fmt.Sprintf("/api/remotes/%d", id)
	os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755)
	os.WriteFile(filepath.Join(dir, "a", "b", "c"), []byte("x"), 0o644)
	link := e.shared(map[string]any{"ref": fmt.Sprintf("r%d:/a/b/c", id)})
	for _, p := range []string{"/", "", "/..", "/a/.."} {
		if res, _ := e.do("POST", base+"/delete", map[string]any{"paths": []string{p}}); res.StatusCode != http.StatusBadRequest {
			t.Errorf("deleting %q: %d", p, res.StatusCode)
		}
	}
	e.must("POST", base+"/delete", map[string]any{"paths": []string{"/a"}})
	if _, err := os.Stat(filepath.Join(dir, "a")); !os.IsNotExist(err) {
		t.Error("the folder is still there")
	}
	if res, _ := e.visitor(link, browserUA).ask("GET", "", nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("link to a deleted file: %d", res.StatusCode)
	}
	os.WriteFile(filepath.Join(dir, "bleibt"), []byte("x"), 0o644)
	e.must("DELETE", base, nil)
	if _, err := os.Stat(filepath.Join(dir, "bleibt")); err != nil {
		t.Error("removing a storage must leave its files alone")
	}
	if res, _ := e.do("GET", base+"/folder?path=/", nil); res.StatusCode != http.StatusNotFound {
		t.Errorf("removed storage: %d", res.StatusCode)
	}
}

func TestFolderAnswers(t *testing.T) {
	e := newEnv(t)
	e.setup()
	for i := range 60 {
		e.must("POST", "/api/nodes/1/mkdir", map[string]string{"name": fmt.Sprintf("Ordner %02d", i)})
	}
	req, _ := http.NewRequest("GET", e.srv.URL+"/api/nodes/1/folder", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.Header.Get("Content-Encoding") != "gzip" {
		t.Fatal("a long answer is not compressed")
	}
	z, err := gzip.NewReader(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(z)
	var out struct {
		Children       []map[string]any
		Path           []map[string]any
		EncryptDefault bool
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Children) != 60 || len(out.Path) != 1 || !out.EncryptDefault {
		t.Errorf("%v %s", err, raw)
	}
	var tree []map[string]any
	json.Unmarshal(e.must("GET", "/api/folders", nil), &tree)
	if len(tree) != 61 {
		t.Errorf("%d folders in the tree", len(tree))
	}
	// More ids than fit into an ordinary request.
	ids := make([]int, 20000)
	for i := range ids {
		ids[i] = 100000 + i
	}
	if res, body := e.do("POST", "/api/delete", map[string]any{"ids": ids}); res.StatusCode != http.StatusNotFound {
		t.Errorf("a long list was cut off: %d %s", res.StatusCode, body)
	}
}

func TestNoTelegram(t *testing.T) {
	e := newEnv(t)
	e.server.NoTelegram = true
	e.setup()
	if raw := string(e.must("GET", "/api/state", nil)); !strings.Contains(raw, `"step":"off"`) {
		t.Errorf("state: %s", raw)
	}
	if res, _ := e.do("POST", "/api/uploads", map[string]any{"parentId": 1, "name": "a", "size": 1}); res.StatusCode != http.StatusBadRequest {
		t.Errorf("upload: %d", res.StatusCode)
	}
	id, _ := e.addDAV("Wolke")
	if res, _ := e.do("POST", "/api/transfers", map[string]any{"sources": []string{fmt.Sprintf("r%d:/a", id)}, "target": "1"}); res.StatusCode != http.StatusBadRequest {
		t.Errorf("copy to Telegram: %d", res.StatusCode)
	}
}

// A long selection does not fit into an address, so it is handed over first.
func TestZipTicket(t *testing.T) {
	e := newEnv(t)
	e.setup()
	a := e.upload(1, "a.txt", []byte("aaa"), true)
	e.upload(1, "b.txt", []byte("bbb"), true)
	e.waitReady(a)
	id, dir := e.addDAV("Wolke")
	for _, name := range []string{"eins.txt", "zwei.txt", "drei.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	load := func(body map[string]any) string {
		t.Helper()
		var out struct{ Ticket string }
		json.Unmarshal(e.must("POST", "/api/zip", body), &out)
		raw := e.must("GET", "/api/zip?ticket="+url.QueryEscape(out.Ticket), nil)
		z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, f := range z.File {
			names = append(names, f.Name)
		}
		return strings.Join(names, " ")
	}
	if got := load(map[string]any{"ids": []int64{a}}); got != "a.txt" {
		t.Errorf("Telegram: %q", got)
	}
	if got := load(map[string]any{"remote": id, "paths": []string{"/eins.txt", "/zwei.txt"}}); got != "eins.txt zwei.txt" {
		t.Errorf("remote: %q", got)
	}
	if res, _ := e.do("GET", "/api/zip?ticket=unknown", nil); res.StatusCode != http.StatusGone {
		t.Errorf("unknown ticket: %d", res.StatusCode)
	}
	if res, _ := e.do("POST", "/api/zip", map[string]any{"remote": id, "paths": []string{"/../../x", ""}}); res.StatusCode == http.StatusInternalServerError {
		t.Errorf("bad paths: %d", res.StatusCode)
	}
}
