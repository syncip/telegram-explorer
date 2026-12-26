package web

import (
	"html/template"
	"net/http"
	"strconv"
	"time"

	"telegram-explorer/internal/auth"
	"telegram-explorer/internal/store"
)

const (
	grantTTL    = 12 * time.Hour
	formTimeout = 10 * time.Second
)

var sharePage = template.Must(template.New("share").Parse(`<!doctype html>
<html lang="de"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Freigabe</title>
<style>
:root{color-scheme:light dark;--bg:#e9edf3;--card:#fff;--field:#fff;--text:#16202c;--muted:#556273;--line:#c3ccd8;--edge:#8492a4;--accent:#0b63ce;--hover:#084fa8;--on:#fff;--ring:rgb(11 99 206/.28);--err:#c22f24}
@media (prefers-color-scheme:dark){:root{--bg:#0e1217;--card:#1a2028;--field:#11161c;--text:#edf1f6;--muted:#a5b1c0;--line:#465361;--edge:#708093;--accent:#62aeff;--hover:#8bc3ff;--on:#06203d;--ring:rgb(98 174 255/.38);--err:#ff8478}}
body{margin:0;min-height:100vh;display:grid;place-items:center;background:var(--bg);color:var(--text);font:16px/1.45 "Segoe UI",system-ui,sans-serif;padding:16px;box-sizing:border-box}
main{background:var(--card);border:1px solid var(--line);border-radius:18px;padding:30px;width:min(440px,100%);box-sizing:border-box;box-shadow:0 18px 48px rgb(20 35 60/.2)}
h1{font-size:21px;font-weight:700;margin:0 0 6px;overflow-wrap:anywhere}p{color:var(--muted);margin:0 0 22px}
input{width:100%;height:46px;box-sizing:border-box;padding:0 14px;margin-bottom:12px;border:1px solid var(--edge);border-radius:9px;background:var(--field);color:inherit;font:inherit}
input:focus{outline:0;border-color:var(--accent);box-shadow:0 0 0 3px var(--ring)}
a.btn,button{display:block;width:100%;box-sizing:border-box;text-align:center;background:var(--accent);color:var(--on);border:0;border-radius:9px;padding:12px;font:inherit;font-weight:600;cursor:pointer;text-decoration:none}
a.btn:hover,button:hover{background:var(--hover)}
a.btn:focus-visible,button:focus-visible{outline:2px solid var(--accent);outline-offset:2px}
.err{color:var(--err)}
</style></head><body><main>
{{if .Gone}}<h1>Nicht verfügbar</h1><p>Diese Freigabe existiert nicht oder ist abgelaufen.</p>
{{else if .Locked}}<h1>{{.Name}}</h1><p>Der Speicher ist gerade gesperrt. Bitte später erneut versuchen.</p>
{{else if .NeedPassword}}<h1>{{.Name}}</h1><p>Diese Freigabe ist mit einem Kennwort geschützt.</p>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
<form method="post"><input type="password" name="password" aria-label="Kennwort" placeholder="Kennwort" autofocus required><button>Weiter</button></form>
{{else}}<h1>{{.Name}}</h1><p>{{if .IsDir}}Ordner, wird als ZIP geladen{{else}}{{.Size}}{{end}}</p><a class="btn" href="/s/{{.Token}}/dl">Herunterladen</a>{{end}}
</main></body></html>`))

type shareView struct {
	Gone, Locked, NeedPassword, IsDir bool
	Name, Size, Token, Error          string
}

func humanSize(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	v, i := float64(n), 0
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	return strconv.FormatFloat(v, 'f', 1, 64) + " " + units[i]
}

func (s *Server) activeShare(token string) (*store.Share, error) {
	sh, err := s.Engine.Store.Share(token)
	if err != nil {
		return nil, err
	}
	if sh.ExpiresAt != 0 && time.Now().Unix() > sh.ExpiresAt {
		return nil, store.ErrNotFound
	}
	if sh.MaxDownloads != 0 && sh.Downloads >= sh.MaxDownloads {
		return nil, store.ErrNotFound
	}
	return sh, nil
}

func (s *Server) renderShare(w http.ResponseWriter, code int, v shareView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(code)
	sharePage.Execute(w, v)
}

func grantCookie(token string) string { return "telex_share_" + token }

func (s *Server) granted(r *http.Request, sh *store.Share) bool {
	if sh.PasswordHash == "" {
		return true
	}
	c, err := r.Cookie(grantCookie(sh.Token))
	if err != nil {
		return false
	}
	exp, ok := s.grants.Load(sh.Token + ":" + c.Value)
	return ok && time.Now().Before(exp.(time.Time))
}

func (s *Server) sharePage(w http.ResponseWriter, r *http.Request) {
	sh, err := s.activeShare(r.PathValue("token"))
	if err != nil {
		s.renderShare(w, http.StatusNotFound, shareView{Gone: true})
		return
	}
	if s.direct(r, sh) {
		s.wrap(func(w http.ResponseWriter, r *http.Request) error {
			return s.sendShare(w, r, sh, true)
		})(w, r)
		return
	}
	s.renderShareState(w, r, sh, "")
}

// direct reports whether a link opens the file itself. Folders need the page to
// explain the ZIP. Limited links keep it too, because link previews in chat apps
// would otherwise use up the downloads.
func (s *Server) direct(r *http.Request, sh *store.Share) bool {
	return !sh.IsDir && sh.MaxDownloads == 0 && s.Engine.Vault() != nil && s.granted(r, sh)
}

func (s *Server) renderShareState(w http.ResponseWriter, r *http.Request, sh *store.Share, msg string) {
	v := shareView{Name: sh.Name, IsDir: sh.IsDir, Token: sh.Token, Error: msg}
	if s.Engine.Vault() == nil {
		v.Locked = true
		s.renderShare(w, http.StatusServiceUnavailable, v)
		return
	}
	v.NeedPassword = !s.granted(r, sh)
	if n, err := s.Engine.Store.Get(sh.NodeID); err == nil {
		v.Size = humanSize(n.Size)
	}
	s.renderShare(w, http.StatusOK, v)
}

func (s *Server) shareUnlock(w http.ResponseWriter, r *http.Request) {
	sh, err := s.activeShare(r.PathValue("token"))
	if err != nil {
		s.renderShare(w, http.StatusNotFound, shareView{Gone: true})
		return
	}
	// The form comes first: while a slow one trickled in, it would hold a
	// place in the queue that logins wait in too.
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(formTimeout))
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	password := r.PostFormValue("password")
	http.NewResponseController(w).SetReadDeadline(time.Time{})
	key := "share:" + sh.Token + ":" + auth.IPKey(s.clientIP(r))
	leave, wait := s.Auth.Limiter.Enter(key)
	if wait > 0 {
		s.renderShareState(w, r, sh, "Zu viele Fehlversuche, bitte später erneut versuchen.")
		return
	}
	defer leave()
	if sh.PasswordHash == "" || !auth.CheckHash(sh.PasswordHash, password) {
		s.Auth.Limiter.Fail(key)
		s.Engine.Store.Log(store.LevelWarn, store.KindShare, "Falsches Kennwort für Freigabe „%s“ von %s", sh.Name, s.clientIP(r))
		s.renderShareState(w, r, sh, "Kennwort ist falsch.")
		return
	}
	s.Auth.Limiter.Success(key)
	s.grants.Range(func(k, exp any) bool {
		if time.Now().After(exp.(time.Time)) {
			s.grants.Delete(k)
		}
		return true
	})
	grant := auth.Token(24)
	s.grants.Store(sh.Token+":"+grant, time.Now().Add(grantTTL))
	http.SetCookie(w, &http.Cookie{Name: grantCookie(sh.Token), Value: grant, Path: "/s/" + sh.Token, HttpOnly: true,
		Secure: s.secure(r), SameSite: http.SameSiteLaxMode, MaxAge: int(grantTTL.Seconds())})
	http.Redirect(w, r, "/s/"+sh.Token, http.StatusSeeOther)
}

func (s *Server) shareDownload(w http.ResponseWriter, r *http.Request) {
	s.wrap(func(w http.ResponseWriter, r *http.Request) error {
		sh, err := s.activeShare(r.PathValue("token"))
		if err != nil {
			return err
		}
		if !s.granted(r, sh) {
			http.Redirect(w, r, "/s/"+sh.Token, http.StatusSeeOther)
			return nil
		}
		return s.sendShare(w, r, sh, false)
	})(w, r)
}

func (s *Server) sendShare(w http.ResponseWriter, r *http.Request, sh *store.Share, inline bool) error {
	if s.Engine.Vault() == nil {
		return httpError{http.StatusServiceUnavailable, "Speicher ist gesperrt"}
	}
	n, err := s.Engine.Store.Get(sh.NodeID)
	if err != nil {
		return err
	}
	// A range could read a file piece by piece without ever using up the
	// limit, so limited links always serve the whole file.
	if sh.MaxDownloads != 0 {
		r.Header.Del("Range")
	}
	if r.Method == http.MethodGet && r.Header.Get("Range") == "" {
		ok, err := s.Engine.Store.CountDownload(sh.Token)
		if err != nil {
			return err
		}
		if !ok {
			return store.ErrNotFound
		}
	}
	s.logDownload(r, "über Freigabe geladen von "+s.clientIP(r), n.Name)
	// Ending a share has to work, so nothing on the way may keep a copy.
	w.Header().Set("Cache-Control", "no-store")
	if n.IsDir {
		entries, err := s.Engine.Store.Descendants(n.ID, n.Name+"/")
		if err != nil {
			return err
		}
		return s.writeZip(w, r, n.Name+".zip", entries)
	}
	return s.serveFile(w, r, n, inline)
}
