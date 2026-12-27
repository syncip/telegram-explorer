// Package web serves the JSON API, the public share pages and the UI.
package web

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"telegram-explorer/internal/auth"
	"telegram-explorer/internal/davd"
	"telegram-explorer/internal/files"
	"telegram-explorer/internal/remote"
	"telegram-explorer/internal/store"
	"telegram-explorer/internal/telegram"
	"telegram-explorer/internal/thumbs"
	"telegram-explorer/internal/vault"
)

const (
	cookieName    = "telex_session"
	maxChunk      = 64 << 20
	maxJSON       = 1 << 16
	minPassword   = 8
	minPassphrase = 10
)

// TelegramLogin is the interactive part of the Telegram client.
type TelegramLogin interface {
	Status() telegram.Status
	SendCode(ctx context.Context, phone string) error
	SignIn(ctx context.Context, code string) error
	Password(ctx context.Context, password string) error
}

// Server holds the dependencies of all handlers.
type Server struct {
	Engine    *files.Engine
	Auth      *auth.Manager
	Telegram  TelegramLogin // nil with the local backend
	UI        fs.FS
	SetupCode string
	// TrustProxy honours X-Forwarded-* from a reverse proxy.
	TrustProxy bool
	// OnUnlock runs once the vault is open.
	OnUnlock func()
	// OnSFTPChange runs after the SFTP password was set or removed.
	OnSFTPChange func() error
	// WebDAV is nil when the endpoint is not wired up, as in tests.
	WebDAV *davd.Server
	// Remotes are the storages next to Telegram.
	Remotes *remote.Manager
	// NoTelegram hides the Telegram storage for good.
	NoTelegram bool
	// Bots is nil with the local backend.
	Bots HelperBots
	// Thumbs makes previews of photos and videos; nil turns them off.
	Thumbs *thumbs.Maker
	// OnRestart restarts the server in place after a restore was unpacked.
	OnRestart func()
	// OnMoved shuts the server down after a backup for a move.
	OnMoved func()
	// OnLock restarts the server in place, which forgets the vault key and ends
	// everything that works with it.
	OnLock func()

	streams     streams
	live        liveHub
	uploadLocks sync.Map
	grants      sync.Map // share password grant -> expiry
	moves       sync.Map // move ticket -> expiry
	captcha     captcha
	picks       sync.Map // ticket -> pick
}

type httpError struct {
	code int
	msg  string
}

func (e httpError) Error() string { return e.msg }

func badRequest(msg string) error { return httpError{http.StatusBadRequest, msg} }

type handler func(w http.ResponseWriter, r *http.Request) error

func (s *Server) wrap(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := h(&apiWriter{ResponseWriter: w, gzip: acceptsGzip(r)}, r)
		if err == nil {
			return
		}
		code := http.StatusInternalServerError
		var he httpError
		switch {
		case errors.As(err, &he):
			code = he.code
		case errors.Is(err, store.ErrNotFound):
			code = http.StatusNotFound
		case errors.Is(err, store.ErrExists), errors.Is(err, store.ErrChanged), errors.Is(err, store.ErrFolderGone):
			code = http.StatusConflict
		case errors.Is(err, store.ErrCycle), errors.Is(err, store.ErrNotEmpty):
			code = http.StatusBadRequest
		case errors.Is(err, files.ErrLocked):
			code = http.StatusLocked
		case errors.Is(err, files.ErrFull):
			code = http.StatusInsufficientStorage
		case errors.Is(err, files.ErrNotReady):
			code = http.StatusServiceUnavailable
		case errors.Is(err, context.Canceled):
			return
		case remoteCode(err) != 0:
			code = remoteCode(err)
		default:
			s.Engine.Store.Log(store.LevelError, store.KindSystem, "%s %s: %v", r.Method, r.URL.Path, err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
	}
}

func (s *Server) clientIP(r *http.Request) string {
	if s.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// attempt starts a check of a secret that must not be guessed. The caller has to
// call leave once it reported the result to the limiter.
func (s *Server) attempt(key string) (leave func(), err error) {
	leave, wait := s.Auth.Limiter.Enter(key)
	if wait > 0 {
		return nil, httpError{http.StatusTooManyRequests, "zu viele Fehlversuche, bitte " + max(wait.Round(time.Second), time.Second).String() + " warten"}
	}
	return leave, nil
}

func (s *Server) secure(r *http.Request) bool {
	return r.TLS != nil || (s.TrustProxy && r.Header.Get("X-Forwarded-Proto") == "https")
}

type sessionKey struct{}

// token returns the session token of a request: a bearer token from the app,
// or the cookie of the browser.
func token(r *http.Request) (tok string, bearer bool) {
	if h := r.Header.Get("Authorization"); len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:]), true
	}
	if c, err := r.Cookie(cookieName); err == nil {
		return c.Value, false
	}
	return "", false
}

// session returns the session of a request that went through authed.
func session(r *http.Request) *store.Session {
	se, _ := r.Context().Value(sessionKey{}).(*store.Session)
	return se
}

// authed requires a session and, because every state change goes through it, a
// custom header that a cross-site form cannot send. A bearer token is never
// sent by a browser on its own, so it needs no such header.
func (s *Server) authed(h handler) http.HandlerFunc {
	return s.wrap(func(w http.ResponseWriter, r *http.Request) error {
		tok, bearer := token(r)
		se, ok := s.Auth.Session(tok, s.clientIP(r))
		if !ok {
			return httpError{http.StatusUnauthorized, "nicht angemeldet"}
		}
		if !bearer && r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-Telex") != "1" {
			return httpError{http.StatusForbidden, "CSRF-Prüfung fehlgeschlagen"}
		}
		return h(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, se)))
	})
}

// open additionally requires an unlocked vault.
func (s *Server) open(h handler) http.HandlerFunc {
	return s.authed(func(w http.ResponseWriter, r *http.Request) error {
		if s.Engine.Vault() == nil {
			return files.ErrLocked
		}
		s.Engine.Touch()
		return h(w, r)
	})
}

// Handler builds the routes.
func (s *Server) Handler() http.Handler {
	s.Engine.OnPurge = func(ids []int64) { s.Thumbs.Remove(ids...) }
	s.Engine.Editing = s
	if s.Remotes == nil {
		s.Remotes = remote.New(s.Engine)
	}
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/state", s.wrap(s.state))
	mux.HandleFunc("POST /api/setup", s.wrap(s.setup))
	mux.HandleFunc("POST /api/login", s.wrap(s.login))
	mux.HandleFunc("POST /api/logout", s.authed(s.logout))
	mux.HandleFunc("POST /api/unlock", s.authed(s.unlock))
	mux.HandleFunc("POST /api/lock", s.open(s.lock))
	mux.HandleFunc("GET /api/events", s.authed(s.events))
	mux.HandleFunc("GET /api/sessions", s.authed(s.listSessions))
	mux.HandleFunc("DELETE /api/sessions/{id}", s.authed(s.revokeSession))
	mux.HandleFunc("DELETE /api/sessions", s.authed(s.revokeOtherSessions))

	mux.HandleFunc("POST /api/telegram/phone", s.open(s.tgPhone))
	mux.HandleFunc("POST /api/telegram/code", s.open(s.tgCode))
	mux.HandleFunc("POST /api/telegram/password", s.open(s.tgPassword))

	mux.HandleFunc("GET /api/nodes/{id}", s.open(s.getNode))
	mux.HandleFunc("GET /api/nodes/{id}/children", s.open(s.children))
	mux.HandleFunc("GET /api/nodes/{id}/content", s.open(s.content))
	mux.HandleFunc("GET /api/nodes/{id}/thumb", s.open(s.thumb))
	mux.HandleFunc("PUT /api/nodes/{id}/content", s.open(s.saveContent))
	mux.HandleFunc("POST /api/nodes/{id}/textfile", s.open(s.newTextFile))
	mux.HandleFunc("POST /api/live/{id}/join", s.open(s.liveJoin))
	mux.HandleFunc("POST /api/live/{id}/push", s.open(s.livePush))
	mux.HandleFunc("GET /api/live/{id}/pull", s.open(s.livePull))
	mux.HandleFunc("POST /api/live/{id}/presence", s.open(s.livePresence))
	mux.HandleFunc("POST /api/live/{id}/leave", s.open(s.liveLeave))
	mux.HandleFunc("POST /api/live/{id}/recreate", s.open(s.liveRecreate))
	mux.HandleFunc("POST /api/nodes/{id}/mkdir", s.open(s.mkdir))
	mux.HandleFunc("PATCH /api/nodes/{id}", s.open(s.patchNode))
	mux.HandleFunc("GET /api/nodes/{id}/versions", s.open(s.versions))
	mux.HandleFunc("POST /api/nodes/{id}/versions/{version}", s.open(s.restoreVersion))
	mux.HandleFunc("POST /api/nodes/{id}/retry", s.open(s.retry))
	mux.HandleFunc("DELETE /api/nodes/{id}/shares", s.open(s.endSharesOf))
	mux.HandleFunc("POST /api/verify", s.open(s.startVerify))
	mux.HandleFunc("GET /api/verify", s.open(s.verifyState))
	mux.HandleFunc("DELETE /api/verify", s.open(s.clearVerify))
	mux.HandleFunc("GET /api/stats", s.open(s.stats))
	mux.HandleFunc("GET /api/logs", s.open(s.logs))
	mux.HandleFunc("DELETE /api/logs", s.open(s.clearLogs))
	mux.HandleFunc("POST /api/move", s.open(s.move))
	mux.HandleFunc("POST /api/delete", s.open(s.deleteNodes))
	mux.HandleFunc("GET /api/search", s.open(s.search))
	mux.HandleFunc("GET /api/zip", s.open(s.zipDownload))
	mux.HandleFunc("POST /api/zip", s.open(s.pickForZip))
	mux.HandleFunc("GET /api/jobs", s.open(s.jobs))

	mux.HandleFunc("GET /api/folders", s.open(s.folders))
	mux.HandleFunc("GET /api/nodes/{id}/folder", s.open(s.folder))

	mux.HandleFunc("GET /api/remotes", s.open(s.listRemotes))
	mux.HandleFunc("POST /api/remotes", s.open(s.addRemote))
	mux.HandleFunc("PATCH /api/remotes/{id}", s.open(s.updateRemote))
	mux.HandleFunc("DELETE /api/remotes/{id}", s.open(s.deleteRemote))
	mux.HandleFunc("GET /api/remotes/{id}/folder", s.open(s.remoteFolder))
	mux.HandleFunc("GET /api/remotes/{id}/content", s.open(s.remoteContent))
	mux.HandleFunc("GET /api/remotes/{id}/search", s.open(s.remoteSearch))
	mux.HandleFunc("GET /api/remotes/{id}/size", s.open(s.remoteSize))
	mux.HandleFunc("GET /api/remotes/{id}/zip", s.open(s.remoteZip))
	mux.HandleFunc("POST /api/remotes/{id}/mkdir", s.open(s.remoteMkdir))
	mux.HandleFunc("POST /api/remotes/{id}/rename", s.open(s.remoteRename))
	mux.HandleFunc("POST /api/remotes/{id}/move", s.open(s.remoteMove))
	mux.HandleFunc("POST /api/remotes/{id}/delete", s.open(s.remoteDelete))
	mux.HandleFunc("DELETE /api/remotes/{id}/shares", s.open(s.endRemoteShares))
	mux.HandleFunc("GET /api/transfers", s.open(s.listTransfers))
	mux.HandleFunc("POST /api/transfers", s.open(s.startTransfer))
	mux.HandleFunc("DELETE /api/transfers/{id}", s.open(s.cancelTransfer))
	mux.HandleFunc("POST /api/transfers/{id}/retry", s.open(s.retryTransfer))

	mux.HandleFunc("GET /api/trash", s.open(s.trash))
	mux.HandleFunc("POST /api/trash/restore", s.open(s.restore))
	mux.HandleFunc("POST /api/trash/purge", s.open(s.purge))

	mux.HandleFunc("GET /api/nodes/{id}/uploads", s.open(s.folderUploads))
	mux.HandleFunc("POST /api/uploads", s.open(s.createUpload))
	mux.HandleFunc("GET /api/uploads/{id}", s.open(s.uploadStatus))
	mux.HandleFunc("PATCH /api/uploads/{id}", s.open(s.uploadChunk))
	mux.HandleFunc("DELETE /api/uploads/{id}", s.open(s.cancelUpload))

	mux.HandleFunc("GET /api/shares", s.open(s.listShares))
	mux.HandleFunc("POST /api/shares", s.open(s.createShare))
	mux.HandleFunc("PATCH /api/shares/{token}", s.open(s.updateShare))
	mux.HandleFunc("DELETE /api/shares/{token}", s.open(s.deleteShare))

	mux.HandleFunc("GET /api/settings", s.open(s.settings))
	mux.HandleFunc("POST /api/settings/password", s.open(s.setPassword))
	mux.HandleFunc("POST /api/settings/passphrase", s.open(s.setPassphrase))
	mux.HandleFunc("POST /api/settings/sftp", s.open(s.setSFTP))
	mux.HandleFunc("POST /api/settings/sftp/keys", s.open(s.setSFTPKeys))
	mux.HandleFunc("POST /api/settings/webdav", s.open(s.setWebDAV))
	mux.HandleFunc("POST /api/settings/webdav/cert", s.open(s.newWebDAVCert))
	mux.HandleFunc("POST /api/settings/autolock", s.open(s.setAutoLock))
	mux.HandleFunc("POST /api/settings/autoverify", s.open(s.setAutoVerify))
	mux.HandleFunc("POST /api/settings/notify", s.open(s.setNotify))
	mux.HandleFunc("POST /api/settings/notify/test", s.open(s.testNotify))
	mux.HandleFunc("GET /api/settings/webdav/cert", s.open(s.webdavCert))
	mux.HandleFunc("POST /api/settings/blocks", s.open(s.setBlocks))
	mux.HandleFunc("POST /api/settings/limits", s.open(s.setLimits))
	mux.HandleFunc("GET /api/settings/bots", s.open(s.listBots))
	mux.HandleFunc("POST /api/settings/bots", s.open(s.addBot))
	mux.HandleFunc("DELETE /api/settings/bots/{id}", s.open(s.removeBot))
	mux.HandleFunc("POST /api/settings/totp/begin", s.open(s.totpBegin))
	mux.HandleFunc("POST /api/settings/totp/confirm", s.open(s.totpConfirm))
	mux.HandleFunc("POST /api/settings/totp/disable", s.open(s.totpDisable))
	mux.HandleFunc("POST /api/backup", s.open(s.backupNow))
	mux.HandleFunc("GET /api/backup/full", s.open(s.fullBackup))
	mux.HandleFunc("POST /api/backup/move", s.open(s.startMove))
	mux.HandleFunc("POST /api/restore/upload", s.wrap(s.restoreUpload))
	mux.HandleFunc("POST /api/restore/apply", s.wrap(s.restoreApply))

	mux.HandleFunc("GET /s/{token}", s.sharePage)
	mux.HandleFunc("POST /s/{token}", s.shareUnlock)
	mux.HandleFunc("GET /s/{token}/dl", s.shareDownload)
	mux.HandleFunc("POST /s/{token}/check", s.wrap(s.captchaStart))
	mux.HandleFunc("POST /s/{token}/check/solve", s.wrap(s.captchaSolve))
	mux.HandleFunc("POST /s/{token}/check/answer", s.wrap(s.captchaAnswer))
	mux.HandleFunc("GET /captcha.js", s.captchaScript)

	mux.Handle("/", static(s.UI))
	return headers(mux)
}

func headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: blob:; media-src 'self' blob:; style-src 'self' 'unsafe-inline'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) sessionCookie(w http.ResponseWriter, r *http.Request, token string, age int) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, Path: "/", HttpOnly: true,
		Secure: s.secure(r), SameSite: http.SameSiteStrictMode, MaxAge: age})
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) error {
	user, err := s.Auth.User()
	if err != nil {
		return err
	}
	out := map[string]any{"needsSetup": user == nil, "loggedIn": false, "locked": s.Engine.Vault() == nil}
	if moved := s.movedAt(); moved != "" {
		out["movedAt"] = moved
	}
	if tok, _ := token(r); tok != "" && s.Auth.ValidSession(tok) {
		out["loggedIn"] = true
		out["username"] = user.Username
		if st, ok := s.telegramStatus(); ok {
			out["telegram"] = st
		}
	}
	return writeJSON(w, out)
}

// noTelegram tells clients that only connected storages exist.
const noTelegram = "Telegram ist auf diesem Server abgeschaltet"

// stepOff is the login step when the server runs without Telegram.
const stepOff = "off"

// telegramStatus returns the login state, or false while the vault that holds
// the session is locked.
func (s *Server) telegramStatus() (telegram.Status, bool) {
	switch {
	case s.NoTelegram:
		return telegram.Status{Step: stepOff}, true
	case s.Telegram == nil:
		return telegram.Status{Step: telegram.StepReady, User: "Lokaler Testspeicher"}, true
	case s.Engine.Vault() == nil:
		return telegram.Status{}, false
	}
	return s.Telegram.Status(), true
}

func (s *Server) isSetupCode(code string) bool {
	return subtle.ConstantTimeCompare([]byte(code), []byte(s.SetupCode)) == 1
}

func (s *Server) setup(w http.ResponseWriter, r *http.Request) error {
	var in struct{ SetupCode, Username, Password, Passphrase string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	key := "setup:" + auth.IPKey(s.clientIP(r))
	leave, err := s.attempt(key)
	if err != nil {
		return err
	}
	defer leave()
	if user, err := s.Auth.User(); err != nil {
		return err
	} else if user != nil {
		return httpError{http.StatusConflict, "ist bereits eingerichtet"}
	}
	if !s.isSetupCode(in.SetupCode) {
		s.Auth.Limiter.Fail(key)
		return httpError{http.StatusForbidden, "Einrichtungscode ist falsch (steht im Container-Log)"}
	}
	switch {
	case strings.TrimSpace(in.Username) == "":
		return badRequest("Benutzername fehlt")
	case len(in.Password) < minPassword:
		return badRequest("Kennwort braucht mindestens 8 Zeichen")
	case len(in.Passphrase) < minPassphrase:
		return badRequest("Passphrase braucht mindestens 10 Zeichen")
	}
	v, header, err := vault.Create(in.Passphrase)
	if err != nil {
		return err
	}
	if err := s.Engine.Store.SetSetting("vault", header); err != nil {
		return err
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		return err
	}
	if err := s.Auth.Save(&auth.User{Username: strings.TrimSpace(in.Username), Password: hash}); err != nil {
		return err
	}
	s.Engine.SetVault(v)
	s.OnUnlock()
	tok, err := s.Auth.NewSession(s.device(r, false, ""))
	if err != nil {
		return err
	}
	s.sessionCookie(w, r, tok, int(auth.SessionTTL.Seconds()))
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Username, Password, Code string
		// App asks for a long-lived bearer token instead of a cookie.
		App    bool
		Device string
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	key := "login:" + auth.IPKey(s.clientIP(r))
	leave, err := s.attempt(key)
	if err != nil {
		return err
	}
	defer leave()
	device := s.device(r, in.App, in.Device)
	tok, err := s.Auth.Login(in.Username, in.Password, in.Code, device)
	if errors.Is(err, auth.ErrInvalid) {
		if s.Auth.Limiter.Fail(key) {
			s.Engine.Notify("Mehrere fehlgeschlagene Anmeldungen von %s, die Adresse ist vorerst gesperrt.", s.clientIP(r))
		}
		s.Engine.Store.Log(store.LevelWarn, store.KindLogin, "Fehlgeschlagene Anmeldung von %s", s.clientIP(r))
		return httpError{http.StatusUnauthorized, err.Error()}
	}
	if err != nil {
		return err
	}
	s.Auth.Limiter.Success(key)
	s.Engine.Notify("Neue Anmeldung: %s von %s", device.Name, device.IP)
	if in.App {
		s.Engine.Store.Log(store.LevelInfo, store.KindLogin, "Anmeldung der App „%s“ von %s", in.Device, s.clientIP(r))
		return writeJSON(w, map[string]any{"ok": true, "token": tok})
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindLogin, "Anmeldung von %s", s.clientIP(r))
	s.sessionCookie(w, r, tok, int(auth.SessionTTL.Seconds()))
	return writeJSON(w, map[string]bool{"ok": true})
}

// device names a new session after the app's device or the browser.
func (s *Server) device(r *http.Request, app bool, name string) auth.Device {
	if name == "" {
		name = browserName(r.UserAgent())
	}
	return auth.Device{App: app, Name: name, IP: s.clientIP(r)}
}

// browserName turns a user agent into something like "Firefox unter Windows".
func browserName(ua string) string {
	browser := "Browser"
	for _, b := range []struct{ key, name string }{
		{"Edg/", "Edge"}, {"OPR/", "Opera"}, {"Firefox/", "Firefox"}, {"Chrome/", "Chrome"}, {"Safari/", "Safari"},
	} {
		if strings.Contains(ua, b.key) {
			browser = b.name
			break
		}
	}
	for _, o := range []struct{ key, name string }{
		{"Android", "Android"}, {"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Windows", "Windows"},
		{"Mac OS X", "macOS"}, {"CrOS", "ChromeOS"}, {"Linux", "Linux"},
	} {
		if strings.Contains(ua, o.key) {
			return browser + " unter " + o.name
		}
	}
	return browser
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if tok, _ := token(r); tok != "" {
		s.Auth.Logout(tok)
	}
	s.sessionCookie(w, r, "", -1)
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) error {
	list, err := s.Auth.Sessions()
	if err != nil {
		return err
	}
	current := session(r)
	for _, se := range list {
		se.Current = current != nil && se.ID == current.ID
	}
	return writeJSON(w, list)
}

func (s *Server) revokeSession(w http.ResponseWriter, r *http.Request) error {
	if err := s.Auth.Revoke(r.PathValue("id")); err != nil {
		return err
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindLogin, "Gerät abgemeldet")
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) revokeOtherSessions(w http.ResponseWriter, r *http.Request) error {
	if err := s.Auth.LogoutAll(session(r).ID); err != nil {
		return err
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindLogin, "Alle anderen Geräte abgemeldet")
	return writeJSON(w, map[string]bool{"ok": true})
}

func (s *Server) unlock(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Passphrase string
		// Force takes a moved server back into use.
		Force bool
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if moved := s.movedAt(); moved != "" && !in.Force {
		return httpError{http.StatusConflict, "Dieser Server wurde für einen Umzug stillgelegt. Läuft der neue Server schon, benutze nur noch diesen."}
	}
	key := "unlock:" + auth.IPKey(s.clientIP(r))
	leave, err := s.attempt(key)
	if err != nil {
		return err
	}
	defer leave()
	header, err := s.Engine.Store.Setting("vault")
	if err != nil {
		return err
	}
	v, err := vault.Unlock(header, in.Passphrase)
	if errors.Is(err, vault.ErrWrongPassphrase) {
		s.Auth.Limiter.Fail(key)
		return httpError{http.StatusUnauthorized, err.Error()}
	}
	if err != nil {
		return err
	}
	s.Auth.Limiter.Success(key)
	if in.Force {
		s.Engine.Store.DeleteSetting(movedSetting)
		s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "Stillgelegter Server wieder in Betrieb genommen")
	}
	s.Engine.SetVault(v)
	s.OnUnlock()
	go s.liveRecover()
	go s.Thumbs.Sweep(func(id int64) bool {
		_, err := s.Engine.Store.Get(id)
		return !errors.Is(err, store.ErrNotFound)
	})
	return writeJSON(w, map[string]bool{"ok": true})
}

// lock closes the vault until the passphrase is entered again.
func (s *Server) lock(w http.ResponseWriter, r *http.Request) error {
	if s.OnLock == nil {
		return httpError{http.StatusNotFound, "Sperren ist hier nicht möglich"}
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindSystem, "Tresor gesperrt von %s", s.clientIP(r))
	if err := writeJSON(w, map[string]bool{"ok": true}); err != nil {
		return err
	}
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() {
		time.Sleep(200 * time.Millisecond)
		s.OnLock()
	}()
	return nil
}

func (s *Server) tgLogin(fn func(TelegramLogin, map[string]string) error) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		if s.Telegram == nil {
			return badRequest("lokaler Testspeicher aktiv")
		}
		var in map[string]string
		if err := readJSON(r, &in); err != nil {
			return err
		}
		if err := fn(s.Telegram, in); err != nil {
			return badRequest(err.Error())
		}
		return writeJSON(w, s.Telegram.Status())
	}
}

func (s *Server) tgPhone(w http.ResponseWriter, r *http.Request) error {
	return s.tgLogin(func(t TelegramLogin, in map[string]string) error {
		return t.SendCode(r.Context(), strings.ReplaceAll(in["phone"], " ", ""))
	})(w, r)
}

func (s *Server) tgCode(w http.ResponseWriter, r *http.Request) error {
	return s.tgLogin(func(t TelegramLogin, in map[string]string) error {
		return t.SignIn(r.Context(), strings.TrimSpace(in["code"]))
	})(w, r)
}

func (s *Server) tgPassword(w http.ResponseWriter, r *http.Request) error {
	return s.tgLogin(func(t TelegramLogin, in map[string]string) error {
		return t.Password(r.Context(), in["password"])
	})(w, r)
}

func pathID(r *http.Request, key string) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue(key), 10, 64)
	if err != nil {
		return 0, badRequest("ungültige ID")
	}
	return id, nil
}

func (s *Server) liveNode(r *http.Request) (*store.Node, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	return s.Engine.Store.Get(id)
}
