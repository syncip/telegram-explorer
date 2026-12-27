package web

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"telegram-explorer/internal/files"
	"telegram-explorer/internal/remote"
	"telegram-explorer/internal/store"
)

const (
	// callTimeout ends requests to a storage that does not answer, before a
	// proxy in front of this server gives up.
	callTimeout   = 40 * time.Second
	searchTimeout = 25 * time.Second
	searchLimit   = 500
)

// remoteNode is an entry of another storage. It looks like a node, only that
// the ids are Refs.
type remoteNode struct {
	ID       string `json:"id"`
	ParentID string `json:"parentId"`
	Remote   int64  `json:"remote"`
	Path     string `json:"path"`
	Name     string `json:"name"`
	IsDir    bool   `json:"isDir"`
	Size     int64  `json:"size"`
	Mime     string `json:"mime"`
	State    string `json:"state"`
	MTime    int64  `json:"mtime"`
	Shared   bool   `json:"shared"`
	Link     bool   `json:"link,omitempty"`
}

func refID(id int64, p string) string { return remote.Ref{Remote: id, Path: p}.String() }

func newRemoteNode(id int64, p string, e remote.Entry, shared map[string]bool) remoteNode {
	n := remoteNode{ID: refID(id, p), ParentID: refID(id, path.Dir(p)), Remote: id, Path: p, Name: path.Base(p), IsDir: e.IsDir, Size: e.Size,
		State: store.StateReady, MTime: e.MTime, Shared: shared[p], Link: e.Link}
	if !e.IsDir {
		n.Mime = files.MimeOf(n.Name)
	}
	return n
}

// remoteChain lists the folders from the root of a storage to a path.
func remoteChain(info remote.Info, p string) []remoteNode {
	root := newRemoteNode(info.ID, "/", remote.Entry{IsDir: true}, nil)
	root.Name, root.ParentID = info.Name, ""
	out := []remoteNode{root}
	at := "/"
	for name := range strings.SplitSeq(strings.Trim(p, "/"), "/") {
		if name != "" {
			at = path.Join(at, name)
			out = append(out, newRemoteNode(info.ID, at, remote.Entry{IsDir: true}, nil))
		}
	}
	return out
}

// remoteCode maps errors of other storages to a status. 424 instead of 502:
// proxies like Cloudflare replace the latter with a page of their own.
func remoteCode(err error) int {
	var trust *remote.TrustError
	switch {
	case errors.Is(err, remote.ErrRejected):
		return http.StatusBadRequest
	case errors.Is(err, remote.ErrPermission):
		return http.StatusForbidden
	case errors.Is(err, remote.ErrOffline), errors.Is(err, remote.ErrAuth), errors.As(err, &trust), errors.Is(err, context.DeadlineExceeded):
		return http.StatusFailedDependency
	}
	return 0
}

// remoteCall resolves the storage and the path of a request.
func (s *Server) remoteCall(w http.ResponseWriter, r *http.Request, raw string) (ctx context.Context, cancel context.CancelFunc, ref remote.Ref, f remote.FS, err error) {
	id, err := pathID(r, "id")
	if err != nil {
		return
	}
	p, err := remote.Clean(raw)
	if err != nil {
		return nil, nil, ref, nil, badRequest(err.Error())
	}
	if f, err = s.Remotes.FS(id); err != nil {
		return
	}
	ctx, cancel = context.WithTimeout(r.Context(), callTimeout)
	return ctx, cancel, remote.Ref{Remote: id, Path: p}, f, nil
}

// failed keeps errors that a server sent from ending up as internal errors in
// the log of this one.
func failed(err error) error {
	if err == nil || remoteCode(err) != 0 || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrExists) || errors.Is(err, store.ErrCycle) ||
		errors.Is(err, context.Canceled) || errors.Is(err, files.ErrLocked) {
		return err
	}
	return httpError{http.StatusFailedDependency, err.Error()}
}

func (s *Server) listRemotes(w http.ResponseWriter, r *http.Request) error {
	list, err := s.Remotes.List()
	if err != nil {
		return err
	}
	return writeJSON(w, list)
}

func (s *Server) saveRemote(save func(r *http.Request, in remote.Input) (remote.Info, error)) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		var in remote.Input
		if err := readJSON(r, &in); err != nil {
			return err
		}
		info, err := save(r, in)
		var trust *remote.TrustError
		if errors.As(err, &trust) {
			return writeJSON(w, map[string]any{"trust": trust.Fingerprint, "changed": trust.Changed})
		}
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, files.ErrLocked) {
			return err
		}
		if err != nil {
			return badRequest(err.Error())
		}
		return writeJSON(w, map[string]any{"remote": info})
	}
}

func (s *Server) addRemote(w http.ResponseWriter, r *http.Request) error {
	return s.saveRemote(func(r *http.Request, in remote.Input) (remote.Info, error) {
		info, err := s.Remotes.Add(r.Context(), in)
		if err == nil {
			s.Engine.Store.Log(store.LevelInfo, store.KindStorage, "Speicher „%s“ hinzugefügt (%s)", info.Name, info.Kind)
		}
		return info, err
	})(w, r)
}

func (s *Server) updateRemote(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	return s.saveRemote(func(r *http.Request, in remote.Input) (remote.Info, error) {
		info, err := s.Remotes.Update(r.Context(), id, in)
		if err == nil {
			s.Engine.Store.Log(store.LevelInfo, store.KindStorage, "Speicher „%s“ geändert", info.Name)
		}
		return info, err
	})(w, r)
}

func (s *Server) deleteRemote(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	info, err := s.Remotes.Info(id)
	if err != nil {
		return err
	}
	if err := s.Remotes.Delete(id); err != nil {
		return err
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindStorage, "Speicher „%s“ entfernt", info.Name)
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) remoteFolder(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel, ref, f, err := s.remoteCall(w, r, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	defer cancel()
	info, err := s.Remotes.Info(ref.Remote)
	if err != nil {
		return err
	}
	list, err := f.List(ctx, ref.Path)
	if err != nil {
		return failed(err)
	}
	shared, err := s.Engine.Store.SharedPaths(ref.Remote)
	if err != nil {
		return err
	}
	children := make([]remoteNode, len(list))
	for i, e := range list {
		children[i] = newRemoteNode(ref.Remote, path.Join(ref.Path, e.Name), e, shared)
	}
	uploads, err := s.Engine.Store.UploadsTo(ref.String())
	if err != nil {
		return err
	}
	chain := remoteChain(info, ref.Path)
	return writeJSON(w, map[string]any{"node": chain[len(chain)-1], "path": chain, "children": children, "uploads": uploadList(uploads)})
}

func (s *Server) remoteSearch(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel, ref, f, err := s.remoteCall(w, r, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	defer cancel()
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	out := []remoteNode{}
	if q == "" {
		return writeJSON(w, map[string]any{"items": out, "complete": true})
	}
	shared, err := s.Engine.Store.SharedPaths(ref.Remote)
	if err != nil {
		return err
	}
	ctx, stop := context.WithTimeout(ctx, searchTimeout)
	defer stop()
	complete := true
	err = remote.Walk(ctx, f, ref.Path, func(p string, e remote.Entry) bool {
		if strings.Contains(strings.ToLower(e.Name), q) {
			out = append(out, newRemoteNode(ref.Remote, p, e, shared))
		}
		complete = len(out) < searchLimit
		return complete
	})
	if err != nil {
		if r.Context().Err() != nil {
			return r.Context().Err()
		}
		// What was found so far is more useful than an error.
		if ctx.Err() == nil && len(out) == 0 {
			return failed(err)
		}
		complete = false
	}
	return writeJSON(w, map[string]any{"items": out, "complete": complete})
}

// remoteSize adds up a folder, which other storages cannot tell on their own.
func (s *Server) remoteSize(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel, ref, f, err := s.remoteCall(w, r, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	defer cancel()
	var out struct {
		Files    int64 `json:"files"`
		Folders  int64 `json:"folders"`
		Size     int64 `json:"size"`
		Complete bool  `json:"complete"`
	}
	err = remote.Walk(ctx, f, ref.Path, func(_ string, e remote.Entry) bool {
		if e.IsDir {
			out.Folders++
		} else {
			out.Files++
			out.Size += e.Size
		}
		return true
	})
	if err != nil && ctx.Err() == nil {
		return failed(err)
	}
	out.Complete = err == nil
	return writeJSON(w, out)
}

func (s *Server) remoteContent(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel, ref, f, err := s.remoteCall(w, r, r.URL.Query().Get("path"))
	if err != nil {
		return err
	}
	defer cancel()
	e, err := f.Stat(ctx, ref.Path)
	if err != nil {
		return failed(err)
	}
	if e.IsDir {
		return badRequest("ist ein Ordner")
	}
	inline := r.URL.Query().Get("inline") == "1"
	if !inline {
		s.logDownload(r, "heruntergeladen", e.Name)
	}
	return s.serveRemote(w, r, f, ref.Path, e, inline)
}

func (s *Server) serveRemote(w http.ResponseWriter, r *http.Request, f remote.FS, p string, e remote.Entry, inline bool) error {
	reader := s.Remotes.Open(r.Context(), f, p, e.Size)
	defer reader.Close()
	if r.Method == http.MethodGet {
		// The headers cannot be taken back once data flows, so find out first
		// whether the server hands the file over.
		if start, ok := rangeStart(r.Header.Get("Range"), e.Size); ok {
			reader.Seek(start, io.SeekStart)
			if err := reader.Prepare(); err != nil {
				return failed(err)
			}
		}
	}
	serveContent(w, r, served{name: path.Base(p), mime: files.MimeOf(path.Base(p)), mtime: e.MTime}, reader, inline)
	return nil
}

type served struct {
	name, mime, etag string
	mtime            int64
}

func serveContent(w http.ResponseWriter, r *http.Request, f served, reader io.ReadSeeker, inline bool) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; sandbox")
	switch {
	case f.mime == "application/pdf":
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	case strings.HasPrefix(f.mime, "video/"), strings.HasPrefix(f.mime, "audio/"):
		// The browser's own player does not load inside a sandbox.
		h.Set("Content-Security-Policy", "default-src 'none'; media-src 'self'; style-src 'unsafe-inline'")
	}
	disposition := "attachment"
	if inline && inlineAllowed(f.mime) {
		disposition = "inline"
		h.Set("Content-Type", f.mime)
	} else {
		h.Set("Content-Type", "application/octet-stream")
	}
	h.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": f.name}))
	if f.etag != "" {
		h.Set("ETag", `"`+f.etag+`"`)
	}
	http.ServeContent(w, r, "", time.Unix(f.mtime, 0), reader)
}

// remoteItems collects the files below some paths for an archive.
func (s *Server) remoteItems(ctx context.Context, f remote.FS, paths []string, entries map[string]zipItem) error {
	add := func(rel, p string, mtime int64, size int64) {
		entries[rel] = zipItem{name: path.Base(p), mtime: mtime, open: func(ctx context.Context) (io.ReadCloser, error) {
			return s.Remotes.Open(ctx, f, p, size), nil
		}}
	}
	for _, p := range paths {
		e, err := f.Stat(ctx, p)
		if err != nil {
			return failed(err)
		}
		if !e.IsDir {
			add(freeName(path.Base(p), false, entries), p, e.MTime, e.Size)
			continue
		}
		prefix := ""
		if p != "/" {
			prefix = freeName(path.Base(p), true, entries) + "/"
		}
		err = remote.Walk(ctx, f, p, func(sub string, e remote.Entry) bool {
			if !e.IsDir {
				add(prefix+strings.TrimPrefix(strings.TrimPrefix(sub, p), "/"), sub, e.MTime, e.Size)
			}
			return true
		})
		if err != nil {
			return failed(err)
		}
	}
	return nil
}

func (s *Server) remoteZip(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	paths, err := cleanPaths(r.URL.Query()["path"])
	if err != nil {
		return err
	}
	return s.sendRemoteZip(w, r, id, paths)
}

func (s *Server) sendRemoteZip(w http.ResponseWriter, r *http.Request, id int64, paths []string) error {
	f, err := s.Remotes.FS(id)
	if err != nil {
		return err
	}
	info, err := s.Remotes.Info(id)
	if err != nil {
		return err
	}
	entries := map[string]zipItem{}
	if err := s.remoteItems(r.Context(), f, paths, entries); err != nil {
		return err
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindDownload, "ZIP mit %d Datei(en) von „%s“ heruntergeladen", len(entries), info.Name)
	return s.writeZip(w, r, info.Name+".zip", entries)
}

func cleanPaths(raw []string) ([]string, error) {
	out := make([]string, len(raw))
	for i, p := range raw {
		c, err := remote.Clean(p)
		if err != nil {
			return nil, badRequest(err.Error())
		}
		out[i] = c
	}
	if len(out) == 0 {
		return nil, badRequest("nichts ausgewählt")
	}
	return out, nil
}

func (s *Server) remoteMkdir(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Path, Name string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := files.ValidName(in.Name); err != nil {
		return badRequest(err.Error())
	}
	ctx, cancel, ref, f, err := s.remoteCall(w, r, in.Path)
	if err != nil {
		return err
	}
	defer cancel()
	p := path.Join(ref.Path, in.Name)
	if err := f.Mkdir(ctx, p); err != nil {
		return failed(err)
	}
	s.Remotes.Changed(ref.Remote)
	return writeJSON(w, newRemoteNode(ref.Remote, p, remote.Entry{IsDir: true, MTime: time.Now().Unix()}, nil))
}

func (s *Server) remoteRename(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Path, Name string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := files.ValidName(in.Name); err != nil {
		return badRequest(err.Error())
	}
	ctx, cancel, ref, f, err := s.remoteCall(w, r, in.Path)
	if err != nil {
		return err
	}
	defer cancel()
	if ref.Path == "/" {
		return badRequest("der Name des Speichers steht in den Einstellungen")
	}
	if err := s.relocate(ctx, f, ref, path.Join(path.Dir(ref.Path), in.Name)); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

// relocate renames an entry and takes its links along.
func (s *Server) relocate(ctx context.Context, f remote.FS, ref remote.Ref, to string) error {
	if to == ref.Path {
		return nil
	}
	if strings.HasPrefix(to, ref.Path+"/") {
		return store.ErrCycle
	}
	if err := f.Rename(ctx, ref.Path, to); err != nil {
		return failed(err)
	}
	s.Remotes.Changed(ref.Remote)
	return s.Engine.Store.MoveRemoteShares(ref.Remote, ref.Path, to)
}

func (s *Server) remoteMove(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Paths  []string
		Target string
	}
	if err := readBulk(r, &in); err != nil {
		return err
	}
	paths, err := cleanPaths(in.Paths)
	if err != nil {
		return err
	}
	if slices.Contains(paths, "/") {
		return badRequest("ein ganzer Speicher lässt sich nicht verschieben")
	}
	_, cancel, ref, f, err := s.remoteCall(w, r, in.Target)
	if err != nil {
		return err
	}
	cancel()
	for _, p := range paths {
		if err := r.Context().Err(); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
		err := s.relocate(ctx, f, remote.Ref{Remote: ref.Remote, Path: p}, path.Join(ref.Path, path.Base(p)))
		cancel()
		if err != nil {
			return err
		}
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) remoteDelete(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Paths []string }
	if err := readBulk(r, &in); err != nil {
		return err
	}
	paths, err := cleanPaths(in.Paths)
	if err != nil {
		return err
	}
	if slices.Contains(paths, "/") {
		return badRequest("ein ganzer Speicher lässt sich nicht löschen")
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	f, err := s.Remotes.FS(id)
	if err != nil {
		return err
	}
	info, err := s.Remotes.Info(id)
	if err != nil {
		return err
	}
	defer s.Remotes.Changed(id)
	for _, p := range paths {
		// Large folders take a while, so only the request itself ends this.
		if err := f.Remove(r.Context(), p); err != nil && !errors.Is(err, store.ErrNotFound) {
			return failed(err)
		}
		s.Engine.Store.Log(store.LevelInfo, store.KindDelete, "„%s“ auf „%s“ gelöscht", path.Base(p), info.Name)
		if _, err := s.Engine.Store.DeleteRemoteShares(id, p, true); err != nil {
			return err
		}
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) endRemoteShares(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	p, err := remote.Clean(r.URL.Query().Get("path"))
	if err != nil {
		return badRequest(err.Error())
	}
	count, err := s.Engine.Store.DeleteRemoteShares(id, p, false)
	if err != nil {
		return err
	}
	s.Remotes.Changed(id)
	s.Engine.Store.Log(store.LevelInfo, store.KindShare, "Freigabe für „%s“ beendet (%d Link(s))", path.Base(p), count)
	return writeJSON(w, map[string]int64{"ended": count})
}

func (s *Server) listTransfers(w http.ResponseWriter, r *http.Request) error {
	list, err := s.Remotes.Transfers()
	if err != nil {
		return err
	}
	return writeJSON(w, list)
}

func (s *Server) startTransfer(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Sources []string
		Target  string
		Move    bool
	}
	if err := readBulk(r, &in); err != nil {
		return err
	}
	target, err := remote.ParseRef(in.Target)
	if err != nil {
		return badRequest(err.Error())
	}
	if target.Remote == 0 && s.NoTelegram {
		return badRequest(noTelegram)
	}
	if len(in.Sources) == 0 {
		return badRequest("nichts ausgewählt")
	}
	srcs := make([]remote.Ref, len(in.Sources))
	for i, raw := range in.Sources {
		if srcs[i], err = remote.ParseRef(raw); err != nil {
			return badRequest(err.Error())
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
	defer cancel()
	list, err := s.Remotes.Send(ctx, srcs, target, in.Move)
	if err != nil {
		return failed(err)
	}
	return writeJSON(w, map[string]int{"queued": len(list)})
}

func (s *Server) cancelTransfer(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.Remotes.CancelTransfer(id); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) retryTransfer(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.Remotes.RetryTransfer(id); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

// rangeStart returns where the first byte range of a request begins. It reports
// false for ranges only http.ServeContent can judge.
func rangeStart(h string, size int64) (int64, bool) {
	if h == "" {
		return 0, true
	}
	from, _, ok := strings.Cut(strings.TrimPrefix(h, "bytes="), "-")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(from), 10, 64)
	return n, err == nil && n >= 0 && n < size
}
