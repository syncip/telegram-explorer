package web

import (
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"math"
	"math/bits"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"telegram-explorer/internal/auth"
	"telegram-explorer/internal/store"
)

// The check for shares that only people may download. It runs without any
// outside service, in three steps:
//
//  1. The browser solves a small proof of work, which makes mass requests
//     expensive.
//  2. How the visitor got to the checkbox tells hands from programs: scripts and
//     AI agents jump there, press and release in no time and hit the middle.
//  3. Whoever stays unclear reads digits that exist only as movement. Every
//     single picture of the animation is plain noise, so a program that looks at
//     screenshots has nothing to read.
//
// None of this stops somebody who writes a solver for exactly this page.

const (
	captchaTTL   = 10 * time.Minute
	humanTTL     = time.Hour
	captchaBits  = 18
	captchaOpen  = 40    // unanswered challenges per address
	captchaMax   = 20000 // and in total
	freePasses   = 12    // passes per address and hour without the digits
	grantLoads   = 10    // downloads until the check comes back
	puzzleTries  = 3
	minReadTime  = 1200 * time.Millisecond
	minThink     = 300 * time.Millisecond
	suspicious   = 3
	certainlyBot = 100
)

//go:embed captcha.js
var captchaJS []byte

var captchaTag = func() string {
	sum := sha256.Sum256(captchaJS)
	return `"` + hex.EncodeToString(sum[:12]) + `"`
}()

type challenge struct {
	share, ip, agent string
	salt             string
	bits             int
	created          time.Time
	// answer is set once the digits were asked for.
	answer string
	asked  time.Time
	tries  int
}

type human struct {
	share, ip, agent string
	expires          time.Time
	loads            int
}

type captcha struct {
	mu         sync.Mutex
	challenges map[string]*challenge
	humans     map[string]*human
	passes     map[string][]time.Time // address -> passes without the digits
	traces     map[string]time.Time   // fingerprints of pointer paths
	swept      time.Time
}

// sweep forgets what has expired; c.mu must be held.
func (c *captcha) sweep(now time.Time) {
	if c.challenges == nil {
		c.challenges, c.humans = map[string]*challenge{}, map[string]*human{}
		c.passes, c.traces = map[string][]time.Time{}, map[string]time.Time{}
	}
	if now.Sub(c.swept) < time.Minute && len(c.challenges) < captchaMax {
		return
	}
	c.swept = now
	for k, ch := range c.challenges {
		if now.Sub(ch.created) > captchaTTL {
			delete(c.challenges, k)
		}
	}
	for k, h := range c.humans {
		if now.After(h.expires) {
			delete(c.humans, k)
		}
	}
	for k, list := range c.passes {
		list = slices.DeleteFunc(list, func(t time.Time) bool { return now.Sub(t) > time.Hour })
		if len(list) == 0 {
			delete(c.passes, k)
		} else {
			c.passes[k] = list
		}
	}
	for k, t := range c.traces {
		if now.Sub(t) > 24*time.Hour {
			delete(c.traces, k)
		}
	}
}

func humanCookie(token string) string { return "telex_human_" + token }

// human reports whether a visitor has passed the check. With use it counts a
// download.
func (s *Server) human(r *http.Request, sh *store.Share, use bool) bool {
	if !sh.Captcha {
		return true
	}
	cookie, err := r.Cookie(humanCookie(sh.Token))
	if err != nil {
		return false
	}
	s.captcha.mu.Lock()
	defer s.captcha.mu.Unlock()
	h := s.captcha.humans[cookie.Value]
	if h == nil || h.share != sh.Token || time.Now().After(h.expires) || h.ip != auth.IPKey(s.clientIP(r)) || h.agent != r.UserAgent() || h.loads >= grantLoads {
		return false
	}
	if use {
		h.loads++
	}
	return true
}

func (s *Server) captchaScript(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/javascript; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", captchaTag)
	if r.Header.Get("If-None-Match") == captchaTag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write(captchaJS)
}

// checkable returns the share of a request that still has to be checked.
func (s *Server) checkable(w http.ResponseWriter, r *http.Request) (*store.Share, error) {
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(formTimeout))
	sh, err := s.activeShare(r.PathValue("token"))
	if err != nil {
		return nil, err
	}
	if !sh.Captcha || !s.granted(r, sh) {
		return nil, badRequest("hier gibt es nichts zu prüfen")
	}
	return sh, nil
}

func (s *Server) captchaStart(w http.ResponseWriter, r *http.Request) error {
	sh, err := s.checkable(w, r)
	if err != nil {
		return err
	}
	now, ip := time.Now(), auth.IPKey(s.clientIP(r))
	c := &s.captcha
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sweep(now)
	open := 0
	for _, ch := range c.challenges {
		if ch.ip == ip {
			open++
		}
	}
	if open >= captchaOpen || len(c.challenges) >= captchaMax {
		return httpError{http.StatusTooManyRequests, "Zu viele Anfragen, bitte in ein paar Minuten erneut versuchen."}
	}
	// Addresses that come back a lot have to work harder.
	ch := &challenge{share: sh.Token, ip: ip, agent: r.UserAgent(), salt: auth.Token(12), created: now, bits: captchaBits + min(4, len(c.passes[ip])/4)}
	id := auth.Token(18)
	c.challenges[id] = ch
	return writeJSON(w, map[string]any{"id": id, "salt": ch.salt, "bits": ch.bits})
}

// take returns a challenge if it belongs to this visitor; c.mu must be held.
func (c *captcha) take(id, share, ip, agent string) *challenge {
	ch := c.challenges[id]
	if ch == nil || ch.share != share || ch.ip != ip || ch.agent != agent || time.Since(ch.created) > captchaTTL {
		return nil
	}
	return ch
}

var errCheckAgain = httpError{http.StatusGone, "Die Prüfung ist abgelaufen, bitte noch einmal."}

func worked(salt, nonce string, want int) bool {
	if len(nonce) > 20 {
		return false
	}
	sum := sha256.Sum256([]byte(salt + ":" + nonce))
	zeros := 0
	for _, b := range sum {
		zeros += bits.LeadingZeros8(b)
		if b != 0 {
			break
		}
	}
	return zeros >= want
}

func (s *Server) captchaSolve(w http.ResponseWriter, r *http.Request) error {
	sh, err := s.checkable(w, r)
	if err != nil {
		return err
	}
	var in struct {
		ID, Nonce string
		Signals   signals
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	now, ip := time.Now(), auth.IPKey(s.clientIP(r))
	c := &s.captcha
	c.mu.Lock()
	ch := c.take(in.ID, sh.Token, ip, r.UserAgent())
	if ch == nil || ch.answer != "" || !worked(ch.salt, in.Nonce, ch.bits) {
		delete(c.challenges, in.ID)
		c.mu.Unlock()
		return errCheckAgain
	}
	doubt := in.Signals.doubt() + headerDoubt(r)
	if now.Sub(ch.created) < minThink {
		doubt += suspicious
	}
	if trace := in.Signals.fingerprint(); trace != "" {
		if _, seen := c.traces[trace]; seen {
			doubt += suspicious
		}
		c.traces[trace] = now
	}
	if doubt < suspicious && len(c.passes[ip]) < freePasses {
		c.passes[ip] = append(c.passes[ip], now)
		delete(c.challenges, in.ID)
		c.mu.Unlock()
		return s.passed(w, r, sh)
	}
	c.mu.Unlock()
	return s.ask(w, in.ID, ch)
}

// ask shows new digits.
func (s *Server) ask(w http.ResponseWriter, id string, ch *challenge) error {
	answer, picture, err := newPuzzle()
	if err != nil {
		return err
	}
	s.captcha.mu.Lock()
	ch.answer, ch.asked = answer, time.Now()
	s.captcha.mu.Unlock()
	return writeJSON(w, map[string]any{"id": id, "digits": len(answer), "picture": picture})
}

func (s *Server) captchaAnswer(w http.ResponseWriter, r *http.Request) error {
	sh, err := s.checkable(w, r)
	if err != nil {
		return err
	}
	var in struct{ ID, Answer string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	ip := auth.IPKey(s.clientIP(r))
	key := "captcha:" + ip
	leave, err := s.attempt(key)
	if err != nil {
		return err
	}
	defer leave()
	c := &s.captcha
	c.mu.Lock()
	ch := c.take(in.ID, sh.Token, ip, r.UserAgent())
	if ch == nil || ch.answer == "" {
		c.mu.Unlock()
		return errCheckAgain
	}
	// An empty answer asks for another picture. It counts as a try, or a program
	// could wait for a picture that it can read.
	right := subtle.ConstantTimeCompare([]byte(strings.TrimSpace(in.Answer)), []byte(ch.answer)) == 1 && time.Since(ch.asked) >= minReadTime
	ch.tries++
	if right || ch.tries >= puzzleTries {
		delete(c.challenges, in.ID)
	}
	tries := ch.tries
	c.mu.Unlock()
	if right {
		s.Auth.Limiter.Success(key)
		return s.passed(w, r, sh)
	}
	if in.Answer != "" {
		s.Auth.Limiter.Fail(key)
	}
	if tries >= puzzleTries {
		return errCheckAgain
	}
	return s.ask(w, in.ID, ch)
}

func (s *Server) passed(w http.ResponseWriter, r *http.Request, sh *store.Share) error {
	value := auth.Token(24)
	s.captcha.mu.Lock()
	s.captcha.humans[value] = &human{share: sh.Token, ip: auth.IPKey(s.clientIP(r)), agent: r.UserAgent(), expires: time.Now().Add(humanTTL)}
	s.captcha.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: humanCookie(sh.Token), Value: value, Path: "/s/" + sh.Token, HttpOnly: true,
		Secure: s.secure(r), SameSite: http.SameSiteLaxMode, MaxAge: int(humanTTL.Seconds())})
	return writeJSON(w, map[string]bool{"ok": true})
}

// signals is what the page saw of the visitor until the checkbox was pressed.
type signals struct {
	// Loaded is the time since the page opened, in milliseconds.
	Loaded float64 `json:"loaded"`
	// Kind is mouse, touch, pen, key, or none when neither a pointer nor a key
	// was involved, as with screen readers.
	Kind    string `json:"kind"`
	Trusted bool   `json:"trusted"`
	// Trace holds the last pointer moves as time, x and y.
	Trace [][3]float64 `json:"trace"`
	// Held is how long the button, finger or key stayed down.
	Held float64 `json:"held"`
	// OffX and OffY are the distance from the middle of the checkbox.
	OffX float64 `json:"offX"`
	OffY float64 `json:"offY"`
	// Jump is the distance between the last move and the press.
	Jump float64 `json:"jump"`
	// Contact is the larger side of the touched area.
	Contact float64 `json:"contact"`
	Keys    int     `json:"keys"`
	// Same is set when the position on the screen equals the one in the window
	// although the window has a frame.
	Same bool     `json:"same"`
	Env  []string `json:"env"`
}

// envDoubt rates what the browser says about itself.
var envDoubt = map[string]int{
	"webdriver": certainlyBot, "automation": certainlyBot, "headless": certainlyBot,
	"nowindow": suspicious, "hidden": suspicious, "nofocus": suspicious, "notouch": suspicious,
	"nolanguage": 2, "noplugins": 2, "debugger": 2, "software": 1,
}

// doubt adds up what speaks against a person. From suspicious on the visitor has
// to read the digits.
func (s *signals) doubt() int {
	sum := 0
	add := func(when bool, n int) {
		if when {
			sum += n
		}
	}
	for i, e := range s.Env {
		if i >= 20 {
			break
		}
		sum += envDoubt[e]
	}
	add(!s.Trusted, certainlyBot)
	add(s.Loaded < 350, suspicious)
	centred := math.Abs(s.OffX) < 0.75 && math.Abs(s.OffY) < 0.75
	switch s.Kind {
	case "mouse", "pen":
		add(len(s.Trace) < 5, suspicious)
		add(s.Held < 12, 2)
		add(centred, 2)
		add(s.Jump > 4, 2)
		add(s.Same, suspicious)
		sum += s.pathDoubt()
	case "touch":
		add(s.Held < 12, 2)
		add(centred, 2)
		add(s.Contact <= 1, 1)
	case "key":
		add(s.Held < 8, suspicious)
		add(s.Keys < 2, 1)
	case "none":
		add(true, 2)
	default:
		add(true, suspicious)
	}
	return sum
}

// pathDoubt looks at the way of the pointer. Hands neither draw exact lines nor
// keep an exact speed.
func (s *signals) pathDoubt() int {
	t := s.Trace
	if len(t) < 5 {
		return 0
	}
	first, last := t[0], t[len(t)-1]
	dx, dy := last[1]-first[1], last[2]-first[2]
	chord := math.Hypot(dx, dy)
	var speeds []float64
	bend, length := 0.0, 0.0
	for i := 1; i < len(t); i++ {
		step := math.Hypot(t[i][1]-t[i-1][1], t[i][2]-t[i-1][2])
		length += step
		dt := t[i][0] - t[i-1][0]
		if dt < 0 {
			return suspicious
		}
		if dt > 0 && step > 0 {
			speeds = append(speeds, step/dt)
		}
		if chord > 0 {
			bend = max(bend, math.Abs((t[i][1]-first[1])*dy-(t[i][2]-first[2])*dx)/chord)
		}
	}
	sum := 0
	if length < 12 {
		sum += 1
	}
	// Along an axis a hand may well be exact for a short way.
	if chord > 60 && bend < 0.6 {
		sum += 2
	}
	if len(speeds) >= 5 {
		mean, spread := 0.0, 0.0
		for _, v := range speeds {
			mean += v
		}
		mean /= float64(len(speeds))
		for _, v := range speeds {
			spread += (v - mean) * (v - mean)
		}
		if math.Sqrt(spread/float64(len(speeds))) < 0.12*mean {
			sum += 2
		}
	}
	return sum
}

// fingerprint tells whether the same path is sent again. Short ones may repeat
// by chance.
func (s *signals) fingerprint() string {
	if len(s.Trace) < 8 {
		return ""
	}
	h := sha256.New()
	for _, p := range s.Trace {
		h.Write([]byte(strconv.Itoa(int(p[0]-s.Trace[0][0])) + "," + strconv.Itoa(int(p[1])) + "," + strconv.Itoa(int(p[2])) + ";"))
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

var botAgents = regexp.MustCompile(`(?i)bot\b|crawl|spider|headless|phantom|selenium|playwright|puppeteer|python|curl/|wget|go-http|okhttp|java/|libwww|httpclient|axios|node-fetch|undici|chatgpt|gptbot|claude-user|claudebot|perplexity|anthropic|openai`)

// headerDoubt rates the request itself.
func headerDoubt(r *http.Request) int {
	ua := r.UserAgent()
	sum := 0
	if ua == "" || botAgents.MatchString(ua) {
		sum += certainlyBot
	}
	if r.Header.Get("Accept-Language") == "" {
		sum += suspicious
	}
	// Browsers name the origin with every POST.
	if r.Header.Get("Origin") == "" {
		sum += suspicious
	}
	return sum
}
