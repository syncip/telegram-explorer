package web

import (
	"archive/zip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"rsc.io/qr"

	"telegram-explorer/internal/auth"
	"telegram-explorer/internal/files"
	"telegram-explorer/internal/remote"
	"telegram-explorer/internal/store"
	"telegram-explorer/internal/thumbs"
)

// marked flags the nodes that have a preview.
func (s *Server) marked(list ...*store.Node) {
	for _, n := range list {
		n.Thumb = s.Thumbs.Supports(n)
	}
}

func (s *Server) thumb(w http.ResponseWriter, r *http.Request) error {
	n, err := s.liveNode(r)
	if err != nil {
		return err
	}
	data, err := s.Thumbs.Get(r.Context(), n)
	switch {
	case errors.Is(err, thumbs.ErrNone):
		return httpError{http.StatusNotFound, err.Error()}
	case errors.Is(err, thumbs.ErrLocked):
		return files.ErrLocked
	case err != nil:
		return err
	}
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("Cache-Control", "private, max-age=2592000")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	_, err = w.Write(data)
	return err
}

func (s *Server) getNode(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	chain, err := s.Engine.Store.Path(id)
	if err != nil {
		return err
	}
	encrypt, err := s.Engine.Store.EncryptByDefault(id)
	if err != nil && chain[len(chain)-1].IsDir {
		return err
	}
	s.marked(chain[len(chain)-1])
	return writeJSON(w, map[string]any{"node": chain[len(chain)-1], "path": chain, "encryptDefault": encrypt})
}

func (s *Server) children(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	list, err := s.Engine.Store.List(id)
	if err != nil {
		return err
	}
	s.marked(list...)
	return writeJSON(w, list)
}

// folder answers everything a client needs to show a folder at once.
func (s *Server) folder(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	chain, err := s.Engine.Store.Path(id)
	if err != nil {
		return err
	}
	n := chain[len(chain)-1]
	if !n.IsDir {
		return badRequest("ist kein Ordner")
	}
	encrypt, err := s.Engine.Store.EncryptByDefault(id)
	if err != nil {
		return err
	}
	list, err := s.Engine.Store.List(id)
	if err != nil {
		return err
	}
	s.marked(list...)
	uploads, err := s.Engine.Store.UploadsIn(id)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"node": n, "path": chain, "encryptDefault": encrypt, "children": list, "uploads": uploadList(uploads)})
}

// folders returns the whole tree of folders in one go.
func (s *Server) folders(w http.ResponseWriter, r *http.Request) error {
	list, err := s.Engine.Store.Folders()
	if err != nil {
		return err
	}
	return writeJSON(w, list)
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) error {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		return writeJSON(w, []*store.Node{})
	}
	list, err := s.Engine.Store.Search(q)
	if err != nil {
		return err
	}
	s.marked(list...)
	return writeJSON(w, list)
}

func (s *Server) mkdir(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	var in struct{ Name string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := files.ValidName(in.Name); err != nil {
		return badRequest(err.Error())
	}
	n, err := s.Engine.Store.Mkdir(id, in.Name)
	if err != nil {
		return err
	}
	return writeJSON(w, n)
}

func (s *Server) patchNode(w http.ResponseWriter, r *http.Request) error {
	n, err := s.liveNode(r)
	if err != nil {
		return err
	}
	var in struct {
		Name   *string
		Policy *int
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.Name != nil {
		if err := files.ValidName(*in.Name); err != nil {
			return badRequest(err.Error())
		}
		if err := s.Engine.Store.Move(n.ID, n.ParentID, *in.Name); err != nil {
			return err
		}
	}
	if in.Policy != nil {
		if *in.Policy < store.PolicyInherit || *in.Policy > store.PolicyPlain || (n.ID == store.RootID && *in.Policy == store.PolicyInherit) {
			return badRequest("ungültige Einstellung")
		}
		if err := s.Engine.Store.SetPolicy(n.ID, *in.Policy); err != nil {
			return err
		}
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) move(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		IDs    []int64
		Target int64
	}
	if err := readBulk(r, &in); err != nil {
		return err
	}
	for _, id := range in.IDs {
		n, err := s.Engine.Store.Get(id)
		if err != nil {
			return err
		}
		if err := s.Engine.Store.Move(id, in.Target, n.Name); err != nil {
			return fmt.Errorf("%s: %w", n.Name, err)
		}
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) deleteNodes(w http.ResponseWriter, r *http.Request) error {
	var in struct{ IDs []int64 }
	if err := readBulk(r, &in); err != nil {
		return err
	}
	for _, id := range in.IDs {
		if err := s.Engine.Delete(id); err != nil {
			return err
		}
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) trash(w http.ResponseWriter, r *http.Request) error {
	list, err := s.Engine.Store.ListTrash()
	if err != nil {
		return err
	}
	return writeJSON(w, list)
}

func (s *Server) restore(w http.ResponseWriter, r *http.Request) error {
	var in struct{ IDs []int64 }
	if err := readBulk(r, &in); err != nil {
		return err
	}
	for _, id := range in.IDs {
		if err := s.Engine.Store.Restore(id); err != nil {
			return err
		}
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) purge(w http.ResponseWriter, r *http.Request) error {
	var in struct{ IDs []int64 }
	if err := readBulk(r, &in); err != nil {
		return err
	}
	for _, id := range in.IDs {
		n, err := s.Engine.Store.Get(id)
		if err != nil {
			return err
		}
		if n.TrashedAt == 0 {
			return badRequest("nur Einträge aus dem Papierkorb können endgültig gelöscht werden")
		}
		if err := s.Engine.Purge(id); err != nil {
			return err
		}
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) startVerify(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		IDs  []int64
		Deep bool
	}
	if err := readBulk(r, &in); err != nil {
		return err
	}
	added, err := s.Engine.EnqueueVerify(in.IDs, in.Deep)
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]int{"added": added})
}

func (s *Server) verifyState(w http.ResponseWriter, r *http.Request) error {
	return writeJSON(w, s.Engine.VerifyState())
}

func (s *Server) clearVerify(w http.ResponseWriter, r *http.Request) error {
	s.Engine.ClearVerify()
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) stats(w http.ResponseWriter, r *http.Request) error {
	st, err := s.Engine.Store.Stats()
	if err != nil {
		return err
	}
	return writeJSON(w, struct {
		*store.Stats
		Speed files.Speed `json:"speed"`
	}{st, s.Engine.Speed()})
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	list, err := s.Engine.Store.Events(q.Get("level"), q.Get("kind"), 1000)
	if err != nil {
		return err
	}
	return writeJSON(w, list)
}

func (s *Server) clearLogs(w http.ResponseWriter, r *http.Request) error {
	if err := s.Engine.Store.ClearEvents(); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) endSharesOf(w http.ResponseWriter, r *http.Request) error {
	n, err := s.liveNode(r)
	if err != nil {
		return err
	}
	count, err := s.Engine.Store.DeleteSharesOf(n.ID)
	if err != nil {
		return err
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindShare, "Freigabe für „%s“ beendet (%d Link(s))", n.Name, count)
	return writeJSON(w, map[string]int64{"ended": count})
}

// logDownload records a download once: players and resuming clients send many
// range requests for what is a single download to the person watching the log.
func (s *Server) logDownload(r *http.Request, who, name string) {
	if r.Method != http.MethodGet {
		return
	}
	if rng := r.Header.Get("Range"); rng != "" && !strings.HasPrefix(rng, "bytes=0-") {
		return
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindDownload, "„%s“ %s", name, who)
}

func (s *Server) retry(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.Engine.Store.RetryNow(id); err != nil {
		return err
	}
	s.Engine.Wake()
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) jobs(w http.ResponseWriter, r *http.Request) error {
	list, err := s.Engine.Jobs()
	if err != nil {
		return err
	}
	return writeJSON(w, list)
}

// inlineTypes may render on our origin. Everything else, above all HTML and SVG,
// is forced to download, so a stored file cannot run script in the UI's origin.
func inlineAllowed(t string) bool {
	switch {
	case strings.HasPrefix(t, "video/"), strings.HasPrefix(t, "audio/"), t == "application/pdf":
		return true
	case t == "image/png", t == "image/jpeg", t == "image/gif", t == "image/webp":
		return true
	}
	return strings.HasPrefix(t, "text/plain")
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, n *store.Node, inline bool) error {
	reader, err := s.Engine.Open(r.Context(), n)
	if err != nil {
		return err
	}
	defer reader.Close()
	serveContent(w, r, served{name: n.Name, mime: n.Mime, etag: n.SHA256, mtime: n.MTime}, reader, inline)
	return nil
}

func (s *Server) content(w http.ResponseWriter, r *http.Request) error {
	n, err := s.liveNode(r)
	if err != nil {
		return err
	}
	if n.IsDir {
		return badRequest("ist ein Ordner")
	}
	inline := r.URL.Query().Get("inline") == "1"
	if !inline && r.Header.Get("Range") == "" {
		s.logDownload(r, "heruntergeladen", n.Name)
	}
	return s.serveFile(w, r, n, inline)
}

func (s *Server) zipDownload(w http.ResponseWriter, r *http.Request) error {
	entries := map[string]zipItem{}
	list := r.URL.Query().Get("ids")
	if ticket := r.URL.Query().Get("ticket"); ticket != "" {
		pick, err := s.picked(ticket)
		if err != nil {
			return err
		}
		if pick.remote != 0 {
			return s.sendRemoteZip(w, r, pick.remote, pick.paths)
		}
		list = pick.ids
	}
	for _, raw := range strings.Split(list, ",") {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return badRequest("ungültige ID")
		}
		if err := s.collect(id, entries); err != nil {
			return err
		}
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindDownload, "ZIP mit %d Datei(en) heruntergeladen", len(entries))
	return s.writeZip(w, r, "Telegram Explorer.zip", entries)
}

// pick is a selection for an archive that is too long for an address.
type pick struct {
	ids     string
	remote  int64
	paths   []string
	expires time.Time
}

const pickTTL = 5 * time.Minute

func (s *Server) pickForZip(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		IDs    []int64
		Remote int64
		Paths  []string
	}
	if err := readBulk(r, &in); err != nil {
		return err
	}
	p := pick{remote: in.Remote, expires: time.Now().Add(pickTTL)}
	if in.Remote != 0 {
		paths, err := cleanPaths(in.Paths)
		if err != nil {
			return err
		}
		p.paths = paths
	} else {
		ids := make([]string, len(in.IDs))
		for i, id := range in.IDs {
			ids[i] = strconv.FormatInt(id, 10)
		}
		p.ids = strings.Join(ids, ",")
	}
	s.picks.Range(func(k, v any) bool {
		if time.Now().After(v.(pick).expires) {
			s.picks.Delete(k)
		}
		return true
	})
	ticket := auth.Token(18)
	s.picks.Store(ticket, p)
	return writeJSON(w, map[string]string{"ticket": ticket})
}

func (s *Server) picked(ticket string) (pick, error) {
	v, ok := s.picks.Load(ticket)
	if !ok || time.Now().After(v.(pick).expires) {
		return pick{}, httpError{http.StatusGone, "Die Auswahl ist abgelaufen, bitte noch einmal herunterladen."}
	}
	return v.(pick), nil
}

// zipItem is a file of an archive.
type zipItem struct {
	name  string
	mtime int64
	open  func(ctx context.Context) (io.ReadCloser, error)
}

func (s *Server) nodeItem(n *store.Node) zipItem {
	return zipItem{n.Name, n.MTime, func(ctx context.Context) (io.ReadCloser, error) { return s.Engine.Open(ctx, n) }}
}

func (s *Server) collect(id int64, entries map[string]zipItem) error {
	n, err := s.Engine.Store.Get(id)
	if err != nil {
		return err
	}
	// A search lists entries of different folders, so names can repeat.
	if !n.IsDir {
		entries[freeName(n.Name, false, entries)] = s.nodeItem(n)
		return nil
	}
	prefix := n.Name
	if prefix != "" {
		prefix = freeName(prefix, true, entries) + "/"
	}
	sub, err := s.Engine.Store.Descendants(id, prefix)
	if err != nil {
		return err
	}
	for k, v := range sub {
		entries[k] = s.nodeItem(v)
	}
	return nil
}

// freeName numbers a top-level name that the archive already has.
func freeName(name string, dir bool, entries map[string]zipItem) string {
	taken := func(name string) bool {
		for k := range entries {
			if strings.EqualFold(k, name) || len(k) > len(name) && k[len(name)] == '/' && strings.EqualFold(k[:len(name)], name) {
				return true
			}
		}
		return false
	}
	ext := ""
	if i := strings.LastIndexByte(name, '.'); i > 0 && !dir {
		ext = name[i:]
	}
	out := name
	for i := 2; taken(out); i++ {
		out = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), i, ext)
	}
	return out
}

// writeZip streams without compression: most large files do not compress, and a
// stream needs no space on the server.
func (s *Server) writeZip(w http.ResponseWriter, r *http.Request, name string, entries map[string]zipItem) error {
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	if r.Method == http.MethodHead {
		return nil // Building it would fetch everything from Telegram for nothing.
	}
	zw := zip.NewWriter(w)
	names := make([]string, 0, len(entries))
	for k := range entries {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, rel := range names {
		n := entries[rel]
		fw, err := zw.CreateHeader(&zip.FileHeader{Name: rel, Method: zip.Store, Modified: time.Unix(n.mtime, 0)})
		if err != nil {
			return nil
		}
		if err := copyItem(r.Context(), fw, n); err != nil {
			if !errors.Is(err, context.Canceled) {
				s.Engine.Store.Log(store.LevelError, store.KindDownload, "ZIP abgebrochen bei „%s“: %v", n.name, err)
			}
			// Headers are gone; aborting is the only way to signal the failure,
			// and without the central directory the archive is visibly invalid.
			panic(http.ErrAbortHandler)
		}
	}
	return zw.Close()
}

func copyItem(ctx context.Context, w io.Writer, n zipItem) error {
	reader, err := n.open(ctx)
	if err != nil {
		return err
	}
	defer reader.Close()
	_, err = io.Copy(w, reader)
	return err
}

type uploadRequest struct {
	ParentID  int64
	Name      string
	Size      int64
	Encrypted *bool
	Overwrite bool
	MTime     int64
	// Target is a folder on another storage, instead of ParentID.
	Target string
}

func (s *Server) createUpload(w http.ResponseWriter, r *http.Request) error {
	var in uploadRequest
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := files.ValidName(in.Name); err != nil {
		return badRequest(err.Error())
	}
	if in.Size < 0 {
		return badRequest("ungültige Größe")
	}
	if in.Target != "" {
		return s.createRemoteUpload(w, r, in)
	}
	if s.NoTelegram {
		return badRequest(noTelegram)
	}
	parent, err := s.Engine.Store.Get(in.ParentID)
	if err != nil {
		return err
	}
	if !parent.IsDir {
		return badRequest("Ziel ist kein Ordner")
	}
	if !s.Engine.Store.Alive(parent) {
		return badRequest("der Zielordner liegt im Papierkorb")
	}
	if err := s.Engine.CheckSpace(in.Size); err != nil {
		return err
	}
	if existing, err := s.Engine.Store.Child(in.ParentID, in.Name); err == nil && (!in.Overwrite || existing.IsDir) {
		return store.ErrExists
	}
	encrypted, err := s.Engine.Store.EncryptByDefault(in.ParentID)
	if err != nil {
		return err
	}
	if in.Encrypted != nil {
		encrypted = *in.Encrypted
	}
	u := &store.Upload{ID: auth.Token(16), ParentID: in.ParentID, Name: in.Name, Size: in.Size,
		Encrypted: encrypted, Overwrite: in.Overwrite, MTime: in.MTime}
	return s.beginUpload(w, u)
}

// createRemoteUpload takes a file for another storage. It arrives here first,
// so a slow or restarting server there does not hold up the browser.
func (s *Server) createRemoteUpload(w http.ResponseWriter, r *http.Request, in uploadRequest) error {
	ref, err := remote.ParseRef(in.Target)
	if err != nil || ref.Remote == 0 {
		return badRequest("ungültiges Ziel")
	}
	if err := s.Engine.CheckSpace(in.Size); err != nil {
		return err
	}
	f, err := s.Remotes.FS(ref.Remote)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
	defer cancel()
	existing, err := f.Stat(ctx, path.Join(ref.Path, in.Name))
	if err == nil && (!in.Overwrite || existing.IsDir) {
		return store.ErrExists
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return failed(err)
	}
	return s.beginUpload(w, &store.Upload{ID: auth.Token(16), ParentID: store.RootID, Target: ref.String(), Name: in.Name, Size: in.Size,
		Overwrite: in.Overwrite, MTime: in.MTime})
}

func (s *Server) beginUpload(w http.ResponseWriter, u *store.Upload) error {
	f, err := os.OpenFile(s.Engine.StagePath(u.ID), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	if err := s.Engine.Store.CreateUpload(u); err != nil {
		os.Remove(f.Name())
		return err
	}
	return writeJSON(w, map[string]any{"id": u.ID, "received": 0})
}

func (s *Server) uploadStatus(w http.ResponseWriter, r *http.Request) error {
	u, err := s.Engine.Store.Upload(r.PathValue("id"))
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]any{"id": u.ID, "received": u.Received, "size": u.Size})
}

func (s *Server) folderUploads(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	list, err := s.Engine.Store.UploadsIn(id)
	if err != nil {
		return err
	}
	return writeJSON(w, uploadList(list))
}

func uploadList(list []*store.Upload) []map[string]any {
	out := make([]map[string]any, len(list))
	for i, u := range list {
		out[i] = map[string]any{"id": u.ID, "parentId": u.ParentID, "name": u.Name, "size": u.Size,
			"received": u.Received, "encrypted": u.Encrypted, "mtime": u.MTime}
		if u.Target != "" {
			out[i]["parentId"] = u.Target
		}
	}
	return out
}

func (s *Server) uploadChunk(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	lock, _ := s.uploadLocks.LoadOrStore(id, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	if !mu.TryLock() {
		return httpError{http.StatusConflict, "Upload läuft bereits"}
	}
	defer mu.Unlock()

	u, err := s.Engine.Store.Upload(id)
	if err != nil {
		return err
	}
	offset, err := strconv.ParseInt(r.Header.Get("X-Upload-Offset"), 10, 64)
	if err != nil || offset != u.Received {
		w.Header().Set("X-Upload-Offset", strconv.FormatInt(u.Received, 10))
		return httpError{http.StatusConflict, "falscher Offset"}
	}
	limit := min(u.Size-offset, maxChunk)
	// Several uploads can each fit on their own but not together.
	if err := s.Engine.CheckSpace(limit); err != nil {
		return err
	}
	f, err := os.OpenFile(s.Engine.StagePath(id), os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	n, copyErr := io.Copy(f, io.LimitReader(r.Body, limit))
	// Whatever arrived counts, so an interrupted chunk is not sent twice.
	if err := f.Sync(); err != nil {
		return err
	}
	if err := s.Engine.Store.SetUploadReceived(id, offset+n); err != nil {
		return err
	}
	if copyErr != nil {
		return copyErr
	}
	if offset+n < u.Size {
		return writeJSON(w, map[string]any{"received": offset + n})
	}
	f.Close()
	if u.Target != "" {
		return s.finishRemoteUpload(w, u)
	}
	node, err := s.Engine.Commit(u.ParentID, u.Name, s.Engine.StagePath(id), u.Encrypted, u.MTime, u.Overwrite)
	if err != nil {
		return err
	}
	if node.StagePath != "" {
		s.Thumbs.FromFile(node, node.StagePath)
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindUpload, "„%s“ im Browser hochgeladen (%d Bytes)", u.Name, u.Size)
	s.Engine.Store.DeleteUpload(id)
	s.uploadLocks.Delete(id)
	return writeJSON(w, map[string]any{"received": u.Size, "node": node})
}

func (s *Server) finishRemoteUpload(w http.ResponseWriter, u *store.Upload) error {
	ref, err := remote.ParseRef(u.Target)
	if err != nil {
		return err
	}
	t, err := s.Remotes.SendUpload(s.Engine.StagePath(u.ID), ref, u.Name, u.Size, u.MTime, u.Overwrite)
	if err != nil {
		return err
	}
	s.Engine.Store.DeleteUpload(u.ID)
	s.uploadLocks.Delete(u.ID)
	return writeJSON(w, map[string]any{"received": u.Size, "transfer": t.ID})
}

func (s *Server) cancelUpload(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if _, err := s.Engine.Store.Upload(id); err != nil {
		return err
	}
	if err := s.Engine.Store.DeleteUpload(id); err != nil {
		return err
	}
	os.Remove(s.Engine.StagePath(id))
	s.uploadLocks.Delete(id)
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) listShares(w http.ResponseWriter, r *http.Request) error {
	list, err := s.Engine.Store.Shares()
	if err != nil {
		return err
	}
	return writeJSON(w, list)
}

// maxShareMinutes is 100 years.
const maxShareMinutes = 100 * 365 * 24 * 60

func (s *Server) createShare(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		NodeID int64
		// Ref names an entry on another storage instead.
		Ref            string
		Captcha        bool
		Password       string
		ExpiresMinutes int
		MaxDownloads   int
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.ExpiresMinutes < 0 || in.ExpiresMinutes > maxShareMinutes || in.MaxDownloads < 0 {
		return badRequest("ungültige Werte")
	}
	sh := &store.Share{Token: auth.Token(24), NodeID: in.NodeID, MaxDownloads: in.MaxDownloads, Captcha: in.Captcha}
	if in.Ref != "" {
		if err := s.shareRemote(r, sh, in.Ref); err != nil {
			return err
		}
	} else {
		if in.NodeID == store.RootID {
			return badRequest("der Stammordner kann nicht geteilt werden")
		}
		target, err := s.Engine.Store.Get(in.NodeID)
		if err != nil {
			return err
		}
		sh.Name = target.Name
	}
	if in.ExpiresMinutes > 0 {
		sh.ExpiresAt = time.Now().Add(time.Duration(in.ExpiresMinutes) * time.Minute).Unix()
	}
	if in.Password != "" {
		hash, err := auth.HashPassword(in.Password)
		if err != nil {
			return err
		}
		sh.PasswordHash = hash
	}
	if err := s.Engine.Store.CreateShare(sh); err != nil {
		return err
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindShare, "Freigabe für „%s“ erstellt", sh.Name)
	return writeJSON(w, map[string]string{"token": sh.Token})
}

// shareRemote points a share at an entry of another storage.
func (s *Server) shareRemote(r *http.Request, sh *store.Share, raw string) error {
	ref, err := remote.ParseRef(raw)
	if err != nil || ref.Remote == 0 {
		return badRequest("ungültige Angabe")
	}
	if ref.Path == "/" {
		return badRequest("ein ganzer Speicher kann nicht geteilt werden")
	}
	f, err := s.Remotes.FS(ref.Remote)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
	defer cancel()
	e, err := f.Stat(ctx, ref.Path)
	if err != nil {
		return failed(err)
	}
	sh.NodeID, sh.RemoteID, sh.Path, sh.IsDir, sh.Name = 0, ref.Remote, ref.Path, e.IsDir, path.Base(ref.Path)
	s.Remotes.Changed(ref.Remote)
	return nil
}

// updateShare changes a link. Fields left out stay as they are, a lifetime
// counts from now and an empty password removes it.
func (s *Server) updateShare(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Password       *string
		ExpiresMinutes *int
		MaxDownloads   *int
		NewLink        bool
		Captcha        *bool
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	token := r.PathValue("token")
	sh, err := s.Engine.Store.Share(token)
	if err != nil {
		return err
	}
	if in.ExpiresMinutes != nil {
		if *in.ExpiresMinutes < 0 || *in.ExpiresMinutes > maxShareMinutes {
			return badRequest("ungültige Werte")
		}
		sh.ExpiresAt = 0
		if *in.ExpiresMinutes > 0 {
			sh.ExpiresAt = time.Now().Add(time.Duration(*in.ExpiresMinutes) * time.Minute).Unix()
		}
	}
	if in.MaxDownloads != nil {
		if *in.MaxDownloads < 0 {
			return badRequest("ungültige Werte")
		}
		sh.MaxDownloads = *in.MaxDownloads
	}
	if in.Password != nil {
		sh.PasswordHash = ""
		if *in.Password != "" {
			if sh.PasswordHash, err = auth.HashPassword(*in.Password); err != nil {
				return err
			}
		}
	}
	if in.Captcha != nil {
		sh.Captcha = *in.Captcha
	}
	if in.NewLink {
		sh.Token = auth.Token(24)
	}
	if err := s.Engine.Store.UpdateShare(token, sh); err != nil {
		return err
	}
	if in.Password != nil {
		// Whoever unlocked the link with the old password has to ask again.
		s.grants.Range(func(key, _ any) bool {
			if strings.HasPrefix(key.(string), token+":") {
				s.grants.Delete(key)
			}
			return true
		})
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindShare, "Freigabe für „%s“ geändert", sh.Name)
	return writeJSON(w, map[string]string{"token": sh.Token})
}

func (s *Server) deleteShare(w http.ResponseWriter, r *http.Request) error {
	token := r.PathValue("token")
	name := "unbekannt"
	if list, err := s.Engine.Store.Shares(); err == nil {
		for _, sh := range list {
			if sh.Token == token {
				name = sh.Name
			}
		}
	}
	if err := s.Engine.Store.DeleteShare(token); err != nil {
		return err
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindShare, "Freigabe für „%s“ beendet", name)
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) error {
	u, err := s.Auth.User()
	if err != nil {
		return err
	}
	backup, _ := s.Engine.Store.Setting("backup_at")
	speed := s.Engine.Speed()
	out := map[string]any{"username": u.Username, "sftpEnabled": u.SFTP != "" || u.SFTPKeys != "", "totpEnabled": u.TOTP != "", "backupAt": string(backup), "blockMiB": s.Engine.BlockMiB(),
		"limitUp": speed.LimitUp, "limitDown": speed.LimitDown, "webdavEnabled": u.WebDAV != "", "bots": s.Bots != nil,
		"sftpPassword": u.SFTP != "", "sftpKeys": u.SFTPKeys, "recoveryLeft": len(u.Recovery), "canLock": s.OnLock != nil,
		"autoLock": s.Engine.AutoLock(), "autoVerify": s.Engine.AutoVerify(), "autoVerifyAt": s.Engine.AutoVerifyAt(),
		"canNotify": s.Engine.CanNotify(), "notify": s.Engine.Notifying(), "diskFree": s.Engine.FreeSpace()}
	if s.WebDAV != nil {
		_, port, _ := net.SplitHostPort(s.WebDAV.Addr)
		out["webdavPort"] = port
		if cert, err := s.WebDAV.Cert(); err == nil {
			out["webdavCert"] = cert
		} else {
			out["webdavError"] = err.Error()
		}
	}
	return writeJSON(w, out)
}

// confirmPassword is required for every change to the credentials, so an
// unattended session cannot lock the owner out.
func (s *Server) confirmPassword(r *http.Request, u *auth.User, password string) error {
	key := "confirm:" + session(r).ID
	leave, err := s.attempt(key)
	if err != nil {
		return err
	}
	defer leave()
	if !auth.CheckHash(u.Password, password) {
		s.Auth.Limiter.Fail(key)
		return httpError{http.StatusForbidden, "aktuelles Kennwort ist falsch"}
	}
	s.Auth.Limiter.Success(key)
	return nil
}

func (s *Server) setPassword(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Current, Password string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	u, err := s.Auth.User()
	if err != nil {
		return err
	}
	if err := s.confirmPassword(r, u, in.Current); err != nil {
		return err
	}
	if len(in.Password) < minPassword {
		return badRequest("Kennwort braucht mindestens 8 Zeichen")
	}
	if u.Password, err = auth.HashPassword(in.Password); err != nil {
		return err
	}
	if err := s.Auth.Save(u); err != nil {
		return err
	}
	// Every other browser and app has to log in with the new password.
	if err := s.Auth.LogoutAll(session(r).ID); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) setPassphrase(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Current, Passphrase string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	u, err := s.Auth.User()
	if err != nil {
		return err
	}
	if err := s.confirmPassword(r, u, in.Current); err != nil {
		return err
	}
	if len(in.Passphrase) < minPassphrase {
		return badRequest("Passphrase braucht mindestens 10 Zeichen")
	}
	header, err := s.Engine.Vault().Header(in.Passphrase)
	if err != nil {
		return err
	}
	if err := s.Engine.Store.SetSetting("vault", header); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) setSFTP(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Current, Password string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	u, err := s.Auth.User()
	if err != nil {
		return err
	}
	if err := s.confirmPassword(r, u, in.Current); err != nil {
		return err
	}
	if in.Password == "" {
		u.SFTP = ""
	} else {
		if len(in.Password) < minPassword {
			return badRequest("Kennwort braucht mindestens 8 Zeichen")
		}
		if u.SFTP, err = auth.HashPassword(in.Password); err != nil {
			return err
		}
	}
	if err := s.Auth.Save(u); err != nil {
		return err
	}
	if in.Password == "" && u.SFTPKeys != "" {
		s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "SFTP-Kennwort entfernt")
	} else if in.Password == "" {
		s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "SFTP abgeschaltet")
	} else {
		s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "SFTP-Kennwort gesetzt")
	}
	if s.OnSFTPChange != nil {
		if err := s.OnSFTPChange(); err != nil {
			return err
		}
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) setWebDAV(w http.ResponseWriter, r *http.Request) error {
	if s.WebDAV == nil {
		return httpError{http.StatusNotFound, "WebDAV ist nicht verfügbar"}
	}
	var in struct{ Current, Password string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	u, err := s.Auth.User()
	if err != nil {
		return err
	}
	if err := s.confirmPassword(r, u, in.Current); err != nil {
		return err
	}
	if in.Password == "" {
		u.WebDAV = ""
	} else {
		if len(in.Password) < minPassword {
			return badRequest("Kennwort braucht mindestens 8 Zeichen")
		}
		if u.WebDAV, err = auth.HashPassword(in.Password); err != nil {
			return err
		}
	}
	if err := s.Auth.Save(u); err != nil {
		return err
	}
	s.WebDAV.Forget()
	if in.Password == "" {
		s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "WebDAV abgeschaltet")
	} else {
		s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "WebDAV-Kennwort gesetzt")
	}
	if err := s.WebDAV.Sync(); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) webdavCert(w http.ResponseWriter, r *http.Request) error {
	if s.WebDAV == nil {
		return httpError{http.StatusNotFound, "WebDAV ist nicht verfügbar"}
	}
	cert, err := s.WebDAV.Cert()
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	w.Header().Set("Content-Disposition", `attachment; filename="telegram-explorer-webdav.crt"`)
	_, err = w.Write(cert.PEM)
	return err
}

func (s *Server) setBlocks(w http.ResponseWriter, r *http.Request) error {
	var in struct{ MiB int }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.MiB < files.MinBlockMiB || in.MiB > files.MaxBlockMiB {
		return badRequest(fmt.Sprintf("Segmentgröße muss zwischen %d und %d MiB liegen", files.MinBlockMiB, files.MaxBlockMiB))
	}
	if err := s.Engine.SetBlockMiB(in.MiB); err != nil {
		return err
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "Segmentgröße auf %d MiB gesetzt", in.MiB)
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) setLimits(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Up, Down int64 }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.Up < 0 || in.Down < 0 {
		return badRequest("ungültige Werte")
	}
	if err := s.Engine.SetLimits(in.Up, in.Down); err != nil {
		return err
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "Geschwindigkeit begrenzt: Upload %s, Download %s", limitText(in.Up), limitText(in.Down))
	return writeJSON(w, map[string]bool{"ok": true})
}

func limitText(rate int64) string {
	if rate == 0 {
		return "unbegrenzt"
	}
	return humanSize(rate) + "/s"
}

func (s *Server) totpBegin(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Current string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	u, err := s.Auth.User()
	if err != nil {
		return err
	}
	if err := s.confirmPassword(r, u, in.Current); err != nil {
		return err
	}
	if u.TOTP != "" {
		return httpError{http.StatusConflict, "ist bereits aktiv, zum Wechseln zuerst abschalten"}
	}
	secret, uri, err := s.Auth.BeginTOTP()
	if err != nil {
		return err
	}
	out := map[string]string{"secret": secret, "uri": uri}
	if code, err := qr.Encode(uri, qr.M); err == nil {
		out["qr"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG())
	}
	return writeJSON(w, out)
}

func (s *Server) totpConfirm(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Code string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	codes, err := s.Auth.ConfirmTOTP(strings.TrimSpace(in.Code))
	if err != nil {
		return badRequest(err.Error())
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindLogin, "Zwei-Faktor-Anmeldung eingeschaltet")
	return writeJSON(w, map[string]any{"ok": true, "recovery": codes})
}

func (s *Server) totpDisable(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Current string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	u, err := s.Auth.User()
	if err != nil {
		return err
	}
	if err := s.confirmPassword(r, u, in.Current); err != nil {
		return err
	}
	u.TOTP, u.Recovery = "", nil
	if err := s.Auth.Save(u); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) backupNow(w http.ResponseWriter, r *http.Request) error {
	if err := s.Engine.Backup(r.Context()); err != nil {
		if errors.Is(err, files.ErrNotReady) {
			return err
		}
		return fmt.Errorf("Backup: %w", err)
	}
	return writeJSON(w, map[string]bool{"ok": true})
}
