package web

import (
	"errors"
	"io"
	"net/http"
	"os"

	"telegram-explorer/internal/files"
	"telegram-explorer/internal/store"
)

// maxEdit is the largest text the editor saves in one request.
const maxEdit = 10 << 20

// saveContent stores an edited file as a new version. The old version moves to
// the trash, like an overwrite over SFTP, and its share links move along.
//
// The request names the version it was edited from. If that version is no
// longer the live file (saved elsewhere, overwritten, deleted), the save is
// refused with 409 and the id of the current file, unless ?force=1 asks to
// replace whatever has the name now.
func (s *Server) saveContent(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}
	n, err := s.Engine.Store.Get(id)
	if err != nil {
		return err
	}
	if n.IsDir {
		return badRequest("ist ein Ordner")
	}
	if r.ContentLength > maxEdit {
		return httpError{http.StatusRequestEntityTooLarge, "Die Datei ist zu groß für den Editor (höchstens 10 MB)."}
	}
	parent, err := s.Engine.Store.Get(n.ParentID)
	if err != nil || !s.Engine.Store.Alive(parent) {
		return httpError{http.StatusConflict, "Der Ordner der Datei wurde gelöscht."}
	}
	force := r.URL.Query().Get("force") == "1"
	conflict := func() error {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		out := map[string]any{"error": "Die Datei wurde inzwischen woanders geändert oder gelöscht."}
		if cur, err := s.Engine.Store.Child(n.ParentID, n.Name); err == nil && !cur.IsDir {
			out["current"] = cur.ID
		}
		return writeJSON(w, out)
	}
	if !s.Engine.Store.Alive(n) && !force {
		return conflict()
	}
	if s.Engine.Vault() == nil {
		return files.ErrLocked
	}

	data, err := io.ReadAll(io.LimitReader(r.Body, maxEdit+1))
	if err != nil {
		return err
	}
	if len(data) > maxEdit {
		return httpError{http.StatusRequestEntityTooLarge, "Die Datei ist zu groß für den Editor (höchstens 10 MB)."}
	}
	var node *store.Node
	for range 5 {
		// Forced, it replaces whatever has the name now.
		old := n
		if cur, cerr := s.Engine.Store.Child(n.ParentID, n.Name); force && cerr == nil && !cur.IsDir {
			old = cur
		}
		if node, err = s.storeText(old, data); !force || !errors.Is(err, store.ErrChanged) {
			break
		}
	}
	if errors.Is(err, store.ErrChanged) {
		return conflict()
	}
	if err != nil {
		return err
	}
	s.Stored(node.ID, "")
	s.Engine.Store.Log(store.LevelInfo, store.KindUpload, "„%s“ im Editor gespeichert (%d Bytes)", n.Name, len(data))
	return writeJSON(w, node)
}

// storeText stores data as the new version of old, in the folder and under the
// name old has. The old version moves to the trash and its share links to the
// new one. If old is no longer the current version, it returns store.ErrChanged;
// if old is in the trash, the name must be free.
func (s *Server) storeText(old *store.Node, data []byte) (*store.Node, error) {
	f, err := s.Engine.NewStageFile()
	if err != nil {
		return nil, err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	var node *store.Node
	if err == nil {
		expect := old.ID
		if old.TrashedAt != 0 {
			expect = 0
		}
		node, err = s.Engine.CommitOver(expect, old.ParentID, old.Name, f.Name(), old.Encrypted)
	}
	if err != nil {
		os.Remove(f.Name())
		return nil, err
	}
	if old.TrashedAt == 0 && old.ID != 0 {
		s.Thumbs.Remove(old.ID)
	}
	if node.StagePath != "" {
		s.Thumbs.FromFile(node, node.StagePath)
	}
	if fresh, err := s.Engine.Store.Get(node.ID); err == nil {
		node = fresh
	}
	s.marked(node)
	return node, nil
}

// newTextFile creates an empty file in a folder for the editor to open.
func (s *Server) newTextFile(w http.ResponseWriter, r *http.Request) error {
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
	parent, err := s.Engine.Store.Get(id)
	if err != nil {
		return err
	}
	if !parent.IsDir {
		return badRequest("Ziel ist kein Ordner")
	}
	if _, err := s.Engine.Store.Child(id, in.Name); err == nil {
		return store.ErrExists
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	encrypted, err := s.Engine.Store.EncryptByDefault(id)
	if err != nil {
		return err
	}
	f, err := s.Engine.NewStageFile()
	if err != nil {
		return err
	}
	f.Close()
	node, err := s.Engine.Commit(id, in.Name, f.Name(), encrypted, 0, false)
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindUpload, "„%s“ als neues Textdokument angelegt", in.Name)
	s.marked(node)
	return writeJSON(w, node)
}
