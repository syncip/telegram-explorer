package web

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image/gif"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"strconv"
	"strings"
	"testing"
	"time"
)

const browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/142.0.0.0 Safari/537.36"

// byHand is what a person with a mouse sends.
func byHand(seed uint64) signals {
	rnd := rand.New(rand.NewPCG(seed, 1))
	s := signals{Loaded: 2400, Kind: "mouse", Trusted: true, Held: 84, OffX: 4.5, OffY: -3, Env: []string{}}
	for i := range 30 {
		p := float64(i) / 29
		ease := p * p * (3 - 2*p)
		s.Trace = append(s.Trace, [3]float64{1500 + float64(i)*16.6, math.Round(600 - 380*ease + rnd.Float64()*3), math.Round(500 - 220*ease + 30*math.Sin(p*3) + rnd.Float64()*3)})
	}
	return s
}

func TestDoubt(t *testing.T) {
	for i := range uint64(200) {
		s := byHand(i)
		if d := s.doubt(); d >= suspicious {
			t.Fatalf("a hand counts as suspicious: %d", d)
		}
	}
	people := map[string]signals{
		"finger":        {Loaded: 1800, Kind: "touch", Trusted: true, Held: 70, OffX: 3, OffY: 5, Contact: 23},
		"keyboard":      {Loaded: 1800, Kind: "key", Trusted: true, Held: 80, Keys: 3, OffX: 99, OffY: 99},
		"screen reader": {Loaded: 9000, Kind: "none", Trusted: true, OffX: 99, OffY: 99},
	}
	for name, s := range people {
		if d := s.doubt(); d >= suspicious {
			t.Errorf("%s: %d", name, d)
		}
	}
	line := byHand(1)
	for i := range line.Trace {
		line.Trace[i] = [3]float64{float64(i) * 10, 10 + float64(i)*9, 20 + float64(i)*6}
	}
	line.OffX, line.OffY = 0, 0
	jump := byHand(1)
	jump.Trace, jump.Held = jump.Trace[29:], 1
	env := byHand(1)
	env.Env = []string{"webdriver"}
	script := byHand(1)
	script.Trusted = false
	fast := byHand(1)
	fast.Loaded = 90
	for name, s := range map[string]signals{
		"debug protocol": jump, "drawn line": line, "webdriver": env, "script": script, "too fast": fast, "nothing": {}, "unknown kind": {Loaded: 900, Trusted: true, Kind: "x"},
		"tapped by a program": {Loaded: 1800, Kind: "touch", Trusted: true, Contact: 1},
	} {
		if d := s.doubt(); d < suspicious {
			t.Errorf("%s: only %d", name, d)
		}
	}
}

func frames(t *testing.T, picture string) [][]uint8 {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(picture, "data:image/gif;base64,"))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > 120<<10 {
		t.Errorf("the picture has %d KiB", len(raw)>>10)
	}
	g, err := gif.DecodeAll(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	var out [][]uint8
	for _, img := range g.Image {
		out = append(out, img.Pix)
	}
	return out
}

// The digits must show in the movement and nowhere else.
func TestPuzzle(t *testing.T) {
	for range 5 {
		answer, picture, err := newPuzzle()
		if err != nil || len(answer) != puzzleDigits {
			t.Fatal(answer, err)
		}
		fr := frames(t, picture)
		// How well each cell follows a movement, over all pictures.
		follow := func(dx, dy int) []float64 {
			out := make([]float64, puzzleWidth*puzzleHeight)
			for y := 1; y < puzzleHeight-1; y++ {
				for x := 1; x < puzzleWidth-1; x++ {
					n := 0
					for f := 1; f < len(fr); f++ {
						if fr[f][y*puzzleWidth+x] == fr[f-1][(y+dy)*puzzleWidth+x+dx] {
							n++
						}
					}
					out[y*puzzleWidth+x] = float64(n) / float64(len(fr)-1)
				}
			}
			return out
		}
		var fore, back []float64
		for _, d := range [][2]int{{1, 0}, {0, 1}, {1, 1}, {-1, 1}} {
			a, b := follow(d[0], d[1]), follow(-d[0], -d[1])
			strong := func(v []float64) (n int) {
				for _, x := range v {
					if x > 0.85 {
						n++
					}
				}
				return
			}
			na, nb := strong(a), strong(b)
			if na+nb < puzzleWidth*puzzleHeight/2 {
				continue
			}
			if na > nb {
				a, b = b, a
			}
			fore, back = a, b
		}
		if fore == nil {
			t.Fatal("no movement found")
		}
		var in, out []int
		for i := range fore {
			if fore[i] > 0.85 {
				in = append(in, i)
			} else if back[i] > 0.85 {
				out = append(out, i)
			}
		}
		if len(in) < 700 || len(in) > 2600 {
			t.Errorf("%s: %d cells belong to the digits", answer, len(in))
		}
		share := func(cells []int, f int, change bool) float64 {
			n := 0
			for _, i := range cells {
				v := fr[f][i]
				if change {
					v ^= fr[f-1][i]
				}
				n += int(v)
			}
			return float64(n) / float64(len(cells))
		}
		for f := 1; f < len(fr); f++ {
			if d := math.Abs(share(in, f, false) - share(out, f, false)); d > 0.12 {
				t.Errorf("picture %d gives the digits away by brightness: %.2f", f, d)
			}
			if d := math.Abs(share(in, f, true) - share(out, f, true)); d > 0.12 {
				t.Errorf("pictures %d and %d give the digits away by their difference: %.2f", f-1, f, d)
			}
		}
	}
}

type visitor struct {
	*env
	link string
	ua   string
}

func (e *env) visitor(link, ua string) *visitor {
	jar, _ := cookiejar.New(nil)
	c := *e.client
	c.Jar = jar
	v := *e
	v.client = &c
	return &visitor{&v, link, ua}
}

func (v *visitor) ask(method, path string, body any) (*http.Response, []byte) {
	return v.do(method, v.link+path, body, "User-Agent", v.ua, "Accept-Language", "de", "Origin", v.srv.URL, "X-Telex", "")
}

func prove(salt string, bits int) string {
	for n := 0; ; n++ {
		if worked(salt, strconv.Itoa(n), bits) {
			return strconv.Itoa(n)
		}
	}
}

type verdict struct {
	OK      bool
	ID      string
	Picture string
	Error   string
}

func (v *visitor) check(s signals) (*http.Response, verdict) {
	v.t.Helper()
	var task struct {
		ID, Salt string
		Bits     int
	}
	res, raw := v.ask("POST", "/check", map[string]any{})
	if res.StatusCode != 200 {
		v.t.Fatalf("start: %d %s", res.StatusCode, raw)
	}
	json.Unmarshal(raw, &task)
	nonce := prove(task.Salt, task.Bits)
	time.Sleep(minThink)
	return v.verdict("/check/solve", map[string]any{"id": task.ID, "nonce": nonce, "signals": s})
}

func (v *visitor) verdict(path string, body any) (*http.Response, verdict) {
	var out verdict
	res, raw := v.ask("POST", path, body)
	json.Unmarshal(raw, &out)
	return res, out
}

func (v *visitor) loads() bool {
	res, _ := v.ask("GET", "/dl", nil)
	return res.StatusCode == http.StatusOK
}

func (e *env) shared(body map[string]any) string {
	e.t.Helper()
	var share struct{ Token string }
	json.Unmarshal(e.must("POST", "/api/shares", body), &share)
	return "/s/" + share.Token
}

func TestCaptcha(t *testing.T) {
	e := newEnv(t)
	e.setup()
	id := e.upload(1, "bild.png", []byte("inhalt der datei"), true)
	link := e.shared(map[string]any{"nodeId": id, "captcha": true})

	v := e.visitor(link, browserUA)
	res, page := v.ask("GET", "", nil)
	if res.StatusCode != 200 || !strings.Contains(string(page), "Ich bin ein Mensch") || strings.Contains(string(page), link+"/dl") {
		t.Fatalf("page: %d %s", res.StatusCode, page)
	}
	if v.loads() {
		t.Fatal("downloaded without the check")
	}
	if _, got := v.check(byHand(7)); !got.OK {
		t.Fatalf("a person was not let through: %+v", got)
	}
	if _, page = v.ask("GET", "", nil); !strings.Contains(string(page), link+"/dl") {
		t.Errorf("no download after the check: %s", page)
	}
	if !v.loads() {
		t.Error("no download after the check")
	}
	// The pass is bound to browser and link, and does not last forever.
	other := *v
	other.ua = strings.Replace(browserUA, "142", "143", 1)
	if other.loads() {
		t.Error("the cookie works in another browser")
	}
	n := 1
	for v.loads() {
		n++
	}
	if n != grantLoads {
		t.Errorf("%d downloads with one check, want %d", n, grantLoads)
	}

	// The same movement again is a recording.
	if _, got := e.visitor(link, browserUA).check(byHand(7)); got.OK || got.Picture == "" {
		t.Errorf("a repeated path passed: %+v", got)
	}
	if _, got := e.visitor(link, "python-requests/2.32").check(byHand(8)); got.OK {
		t.Error("a script passed")
	}

	// Without work there is no answer at all.
	var task struct{ ID, Salt string }
	_, raw := v.ask("POST", "/check", map[string]any{})
	json.Unmarshal(raw, &task)
	wrong := 0
	for worked(task.Salt, strconv.Itoa(wrong), captchaBits) {
		wrong++
	}
	for range 2 {
		if res, _ := v.verdict("/check/solve", map[string]any{"id": task.ID, "nonce": fmt.Sprint(wrong), "signals": byHand(9)}); res.StatusCode != http.StatusGone {
			t.Errorf("wrong work: %d", res.StatusCode)
		}
	}
}

func TestCaptchaDigits(t *testing.T) {
	e := newEnv(t)
	e.setup()
	id := e.upload(1, "a.bin", []byte("inhalt"), true)
	link := e.shared(map[string]any{"nodeId": id, "captcha": true, "password": "geheim"})
	v := e.visitor(link, browserUA)
	if res, _ := v.ask("POST", "/check", map[string]any{}); res.StatusCode != http.StatusBadRequest {
		t.Errorf("the check must wait for the password: %d", res.StatusCode)
	}
	v.do("POST", link, []byte("password=geheim"), "Content-Type", "application/x-www-form-urlencoded")
	robot := byHand(1)
	robot.Trace, robot.Held, robot.OffX, robot.OffY = nil, 0, 0, 0
	_, got := v.check(robot)
	if got.OK || got.Picture == "" {
		t.Fatalf("a program passed: %+v", got)
	}
	answer := func() string {
		e.server.captcha.mu.Lock()
		defer e.server.captcha.mu.Unlock()
		return e.server.captcha.challenges[got.ID].answer
	}
	first := answer()
	// Right, but quicker than anybody can read.
	if _, again := v.verdict("/check/answer", map[string]any{"id": got.ID, "answer": first}); again.OK || again.Picture == "" {
		t.Errorf("answered too fast: %+v", again)
	}
	time.Sleep(minReadTime + 50*time.Millisecond)
	if _, done := v.verdict("/check/answer", map[string]any{"id": got.ID, "answer": answer()}); !done.OK {
		t.Errorf("the right digits were refused: %+v", done)
	}
	if !v.loads() {
		t.Error("no download after the digits")
	}

	// Guessing ends quickly.
	_, got = v.check(robot)
	last := 0
	for range puzzleTries {
		res, _ := v.verdict("/check/answer", map[string]any{"id": got.ID, "answer": "x"})
		last = res.StatusCode
	}
	if last != http.StatusGone && last != http.StatusTooManyRequests {
		t.Errorf("after %d wrong answers: %d", puzzleTries, last)
	}
}

func TestCaptchaSetting(t *testing.T) {
	e := newEnv(t)
	e.setup()
	id := e.upload(1, "a.bin", []byte("inhalt"), true)
	link := e.shared(map[string]any{"nodeId": id})
	v := e.visitor(link, browserUA)
	if !v.loads() {
		t.Fatal("shares have no check unless it is switched on")
	}
	e.must("PATCH", "/api"+strings.Replace(link, "/s/", "/shares/", 1), map[string]any{"captcha": true})
	if v.loads() {
		t.Error("switching the check on had no effect")
	}
	e.must("PATCH", "/api"+strings.Replace(link, "/s/", "/shares/", 1), map[string]any{"maxDownloads": 5})
	if v.loads() {
		t.Error("another change switched the check off")
	}
}
