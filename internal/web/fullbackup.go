package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"telegram-explorer/internal/auth"
	"telegram-explorer/internal/files"
	"telegram-explorer/internal/store"
	"telegram-explorer/internal/vault"
)

// movedSetting marks a server whose data went to another machine. It stays
// locked from then on, so two servers never share one Telegram session.
const movedSetting = "moved_at"

func (s *Server) restorePart() string {
	return filepath.Join(s.Engine.DataDir(), "restore-upload.part")
}

const moveTicketTTL = time.Minute

// startMove hands out a ticket for one backup that shuts the server down. The
// download itself has to be a plain GET, which any picture or link in a note
// could send as well; asking for the ticket takes a request they cannot make.
func (s *Server) startMove(w http.ResponseWriter, r *http.Request) error {
	s.moves.Range(func(k, exp any) bool {
		if time.Now().After(exp.(time.Time)) {
			s.moves.Delete(k)
		}
		return true
	})
	ticket := auth.Token(24)
	s.moves.Store(ticket, time.Now().Add(moveTicketTTL))
	return writeJSON(w, map[string]string{"ticket": ticket})
}

// fullBackup streams an encrypted copy of the whole data directory. With a
// ticket from startMove in move the server shuts down afterwards and stays
// locked when it comes back.
func (s *Server) fullBackup(w http.ResponseWriter, r *http.Request) error {
	ticket := r.URL.Query().Get("move")
	move := ticket != ""
	if move {
		exp, ok := s.moves.LoadAndDelete(ticket)
		if !ok || time.Now().After(exp.(time.Time)) {
			return httpError{http.StatusForbidden, "Der Umzug muss in den Einstellungen gestartet werden."}
		}
	}
	// Editor sessions write what they have, so it is in the backup.
	s.liveInit()
	s.live.mu.Lock()
	if move {
		for _, d := range s.liveDocs() {
			s.liveSave(d)
		}
	}
	for _, d := range s.liveDocs() {
		if d.saved != d.version() {
			s.liveDraft(d)
		}
	}
	s.live.mu.Unlock()

	name := "telex-komplett-" + time.Now().Format("20060102-1504") + ".telexfull"
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	w.Header().Set("Cache-Control", "no-store")
	if err := s.Engine.WriteFullBackup(w); err != nil {
		// The headers are out; a cut-off download fails to open, which is
		// the safe outcome.
		s.Engine.Store.Log(store.LevelError, store.KindSystem, "Komplett-Backup fehlgeschlagen: %v", err)
		return nil
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "Komplett-Backup heruntergeladen")
	if !move {
		return nil
	}
	if err := s.Engine.Store.SetSetting(movedSetting, []byte(time.Now().UTC().Format(time.RFC3339))); err != nil {
		return nil
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "Server für den Umzug stillgelegt")
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if s.OnMoved != nil {
		go func() {
			time.Sleep(time.Second)
			s.OnMoved()
		}()
	}
	return nil
}

func (s *Server) movedAt() string {
	raw, _ := s.Engine.Store.Setting(movedSetting)
	return string(raw)
}

// restoreGuard lets a restore through only on a server that was never set up,
// and only with the setup code from the log.
func (s *Server) restoreGuard(r *http.Request, code string) error {
	key := "setup:" + auth.IPKey(s.clientIP(r))
	leave, err := s.attempt(key)
	if err != nil {
		return err
	}
	defer leave()
	if user, err := s.Auth.User(); err != nil {
		return err
	} else if user != nil {
		return httpError{http.StatusConflict, "ist bereits eingerichtet, ein Backup lässt sich nur auf einem neuen Server einspielen"}
	}
	if !s.isSetupCode(code) {
		s.Auth.Limiter.Fail(key)
		return httpError{http.StatusForbidden, "Einrichtungscode ist falsch (steht im Container-Log)"}
	}
	return nil
}

// restoreUpload receives the backup file in chunks, which also gets large
// backups past proxies that limit the size of a request.
func (s *Server) restoreUpload(w http.ResponseWriter, r *http.Request) error {
	if err := s.restoreGuard(r, r.Header.Get("X-Setup-Code")); err != nil {
		return err
	}
	offset, err := strconv.ParseInt(r.Header.Get("X-Upload-Offset"), 10, 64)
	if err != nil || offset < 0 {
		return badRequest("Offset fehlt")
	}
	flags := os.O_WRONLY | os.O_CREATE
	if offset == 0 {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(s.restorePart(), flags, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() != offset {
		w.Header().Set("X-Upload-Offset", strconv.FormatInt(st.Size(), 10))
		return httpError{http.StatusConflict, "falscher Offset"}
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r.Body, maxChunk))
	if err != nil {
		return err
	}
	return writeJSON(w, map[string]int64{"received": offset + n})
}

// restoreApply checks and unpacks the uploaded backup, then restarts the
// server, which takes it over before it opens the database.
func (s *Server) restoreApply(w http.ResponseWriter, r *http.Request) error {
	var in struct{ SetupCode, Passphrase string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := s.restoreGuard(r, in.SetupCode); err != nil {
		return err
	}
	f, err := os.Open(s.restorePart())
	if err != nil {
		return badRequest("Es wurde noch keine Backup-Datei hochgeladen")
	}
	defer f.Close()
	head := make([]byte, 8)
	if _, err := io.ReadFull(f, head); err != nil || !vault.IsStreamBackup(head) {
		return badRequest("Das ist keine Komplett-Backup-Datei (.telexfull)")
	}
	f.Seek(0, io.SeekStart)
	key := "unlock:" + auth.IPKey(s.clientIP(r))
	leave, err := s.attempt(key)
	if err != nil {
		return err
	}
	defer leave()
	m, err := files.UnpackFullBackup(f, in.Passphrase, s.Engine.DataDir())
	if errors.Is(err, vault.ErrWrongPassphrase) {
		s.Auth.Limiter.Fail(key)
		return httpError{http.StatusUnauthorized, "falsche Passphrase (die des alten Servers)"}
	}
	if err != nil {
		return badRequest(fmt.Sprintf("Backup lässt sich nicht einspielen: %v", err))
	}
	f.Close()
	os.Remove(s.restorePart())
	if s.OnRestart == nil {
		return writeJSON(w, map[string]any{"ok": true, "restart": true, "created": m.Created})
	}
	writeJSON(w, map[string]any{"ok": true, "created": m.Created})
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	go func() {
		time.Sleep(500 * time.Millisecond)
		s.OnRestart()
	}()
	return nil
}
