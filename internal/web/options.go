package web

import (
	"net/http"
	"strings"

	"telegram-explorer/internal/auth"
	"telegram-explorer/internal/files"
	"telegram-explorer/internal/store"
)

// setSFTPKeys stores the public keys that may log in over SFTP.
func (s *Server) setSFTPKeys(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Current, Keys string }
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
	keys, err := auth.ParseKeys(in.Keys)
	if err != nil {
		return badRequest(err.Error())
	}
	u.SFTPKeys = ""
	if len(keys) > 0 {
		u.SFTPKeys = strings.TrimSpace(in.Keys)
	}
	if err := s.Auth.Save(u); err != nil {
		return err
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "SFTP-Schlüssel gespeichert (%d)", len(keys))
	if s.OnSFTPChange != nil {
		if err := s.OnSFTPChange(); err != nil {
			return err
		}
	}
	return writeJSON(w, map[string]int{"keys": len(keys)})
}

// newWebDAVCert replaces the self-signed certificate.
func (s *Server) newWebDAVCert(w http.ResponseWriter, r *http.Request) error {
	if s.WebDAV == nil {
		return httpError{http.StatusNotFound, "WebDAV ist nicht verfügbar"}
	}
	if err := s.WebDAV.NewCert(); err != nil {
		return badRequest(err.Error())
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "WebDAV-Zertifikat neu erstellt")
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) setAutoLock(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Minutes int }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.Minutes < 0 || in.Minutes > files.MaxAutoLock {
		return badRequest("ungültige Werte")
	}
	if err := s.Engine.SetAutoLock(in.Minutes); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) setAutoVerify(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Days int }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.Days < 0 || in.Days > 365 {
		return badRequest("ungültige Werte")
	}
	if err := s.Engine.SetAutoVerify(in.Days); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) setNotify(w http.ResponseWriter, r *http.Request) error {
	var in struct{ On bool }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.On && !s.Engine.CanNotify() {
		return badRequest("Benachrichtigungen gibt es nur mit Telegram")
	}
	if err := s.Engine.SetNotify(in.On); err != nil {
		return err
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) testNotify(w http.ResponseWriter, r *http.Request) error {
	if err := s.Engine.NotifyNow(r.Context(), "Telegram Explorer\n\nSo sehen Benachrichtigungen aus."); err != nil {
		return badRequest(err.Error())
	}
	return writeJSON(w, map[string]bool{"ok": true})
}

// versions lists the older versions of a file that are still in the trash.
func (s *Server) versions(w http.ResponseWriter, r *http.Request) error {
	n, err := s.liveNode(r)
	if err != nil {
		return err
	}
	if n.IsDir {
		return badRequest("ist ein Ordner")
	}
	list, err := s.Engine.Store.Versions(n)
	if err != nil {
		return err
	}
	return writeJSON(w, list)
}

// restoreVersion makes an older version the current one.
func (s *Server) restoreVersion(w http.ResponseWriter, r *http.Request) error {
	n, err := s.liveNode(r)
	if err != nil {
		return err
	}
	old, err := pathID(r, "version")
	if err != nil {
		return err
	}
	// What is typed in an open editor becomes a version too, then the editors
	// show the restored text.
	n = s.liveSettle(r.Context(), n)
	if err := s.Engine.Store.SwapVersion(n.ID, old); err != nil {
		return err
	}
	s.Stored(old, "")
	s.Engine.Store.Log(store.LevelInfo, store.KindUpload, "„%s“: ältere Version wiederhergestellt", n.Name)
	fresh, err := s.Engine.Store.Get(old)
	if err != nil {
		return err
	}
	s.marked(fresh)
	return writeJSON(w, fresh)
}
