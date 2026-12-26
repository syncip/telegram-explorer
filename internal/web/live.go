package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"telegram-explorer/internal/auth"
	"telegram-explorer/internal/store"
)

// Live editing: everyone who has a text file open edits the same document on
// the server. The protocol is the one of CodeMirror's collab package. Clients
// push the changes they made on top of the version they know; a push based on
// an older version is refused, the client pulls what it missed, rebases its
// own changes and pushes again. Pulls wait until something happens.
//
// The server keeps the text, writes a draft to disk shortly after every change
// and stores a new version of the file once nobody typed for a while, when the
// last editor leaves or when the server shuts down. Drafts left over from a
// crash are stored as soon as the vault opens again.
//
// SFTP, WebDAV and uploads replace files without asking. A session notices
// that and merges the new version into its text, see livesync.go.

var (
	liveDraftDelay  = 2 * time.Second
	liveSaveIdle    = 30 * time.Second
	liveSaveMax     = 5 * time.Minute
	livePeerTimeout = 45 * time.Second
	livePollWait    = 25 * time.Second
	liveGoneWait    = 10 * time.Second
	liveFreshGap    = 5 * time.Second
	liveLinger      = 2 * time.Minute
	liveTick        = time.Second
)

const liveMaxUpdates = 100 // per push

type liveUpdate struct {
	ClientID string          `json:"clientID"`
	Changes  json.RawMessage `json:"changes"`
}

type livePeer struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Anchor int       `json:"anchor"`
	Head   int       `json:"head"`
	seen   time.Time // last pull
}

type liveDoc struct {
	epoch   string
	node    *store.Node // the current version; its id changes with every save
	text    []uint16
	bom     bool
	crlf    bool
	updates []liveUpdate // all since the session started; version = len(updates)
	changes []changeSet  // parsed updates, for mapping cursors
	peers   map[string]*livePeer
	rev     int           // counts changes of peers and save state
	wake    chan struct{} // closed and replaced whenever something changed
	saved   int           // version last stored as a file, -1 after a merge
	drafted int           // version last written as a draft
	first   time.Time     // first change not stored as a file yet
	last    time.Time     // latest change
	savedAt int64
	problem string // why the file cannot be stored, shown to the editors
	gone    bool
	missing time.Time // since when the file is not there
	left    time.Time // since when nobody edits and everything is stored
	refused int64     // a version that is no text
	retry   time.Time // when to try again to read a version

	history []liveVersion    // stored versions, the latest last
	seen    map[string]int64 // latest version each sync client knows
	freshed time.Time        // last time a listing stored the text
	notice  string           // what came in from outside, shown to the editors
	noticed int64            // when
}

type liveHub struct {
	mu    sync.Mutex
	docs  map[int64]*liveDoc // by every version id the session went through
	from  map[int64]string   // which sync client stored a version
	once  sync.Once
	stop  chan struct{}
	ended chan struct{} // closed once the loop has returned
}

func (d *liveDoc) version() int { return len(d.updates) }

// add appends a change that is already part of the text.
func (d *liveDoc) add(client string, raw json.RawMessage, cs changeSet) {
	d.updates = append(d.updates, liveUpdate{ClientID: client, Changes: raw})
	d.changes = append(d.changes, cs)
	for _, p := range d.peers {
		p.Anchor, p.Head = cs.mapPos(p.Anchor), cs.mapPos(p.Head)
	}
}

// touch starts the clock for storing the text.
func (d *liveDoc) touch() {
	d.last = time.Now()
	if d.first.IsZero() {
		d.first = d.last
	}
}

func (d *liveDoc) notify() {
	close(d.wake)
	d.wake = make(chan struct{})
}

func (s *Server) liveInit() {
	s.live.once.Do(func() {
		s.live.mu.Lock()
		s.live.docs = map[int64]*liveDoc{}
		s.live.from = map[int64]string{}
		s.live.mu.Unlock()
		s.live.stop = make(chan struct{})
		s.live.ended = make(chan struct{})
		go s.liveLoop()
	})
}

func (s *Server) draftDir() string { return filepath.Join(filepath.Dir(s.Engine.Dir), "drafts") }

func (s *Server) draftPath(d *liveDoc) string { return filepath.Join(s.draftDir(), d.epoch+".json") }

// liveDocOf finds the session of a request; the caller holds the lock.
func (s *Server) liveDocOf(r *http.Request, epoch string) (*liveDoc, error) {
	id, err := pathID(r, "id")
	if err != nil {
		return nil, err
	}
	d := s.live.docs[id]
	if d == nil || d.epoch != epoch {
		return nil, httpError{http.StatusGone, "Die Sitzung ist abgelaufen."}
	}
	return d, nil
}

// liveJoin opens a file for live editing, starting the session if needed.
func (s *Server) liveJoin(w http.ResponseWriter, r *http.Request) error {
	s.liveInit()
	var in struct{ ClientID, Name string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.ClientID == "" || len(in.ClientID) > 64 {
		return badRequest("clientID fehlt")
	}
	id, err := pathID(r, "id")
	if err != nil {
		return err
	}

	// A version that came in over SFTP belongs to the session that is open.
	s.liveSyncAll(r.Context())
	s.live.mu.Lock()
	d := s.live.docs[id]
	if d != nil && d.node.ID != id {
		if n, err := s.Engine.Store.Get(id); err == nil && s.Engine.Store.Alive(n) {
			// An old version that was restored as a file of its own.
			delete(s.live.docs, id)
			d = nil
		}
	}
	s.live.mu.Unlock()
	if d == nil {
		// Reading may download from Telegram, so it happens without the lock.
		n, err := s.Engine.Store.Get(id)
		if err != nil {
			return err
		}
		if n.IsDir {
			return badRequest("ist ein Ordner")
		}
		if !s.Engine.Store.Alive(n) {
			// An older version, for example after a restart stored a draft:
			// the editor continues with the file that has the name now.
			cur, err := s.Engine.Store.Child(n.ParentID, n.Name)
			if err != nil || cur.IsDir || !s.Engine.Store.Alive(cur) {
				return httpError{http.StatusConflict, "Die Datei wurde gelöscht."}
			}
			n, id = cur, cur.ID
		}
		if n.Size > maxEdit {
			return httpError{http.StatusRequestEntityTooLarge, "Die Datei ist zu groß für den Editor (höchstens 10 MB)."}
		}
		data, err := s.Engine.Load(r.Context(), n, maxEdit+1)
		if err != nil {
			return err
		}
		text, bom, crlf, err := textOf(data)
		if err != nil {
			return err
		}
		fresh := &liveDoc{epoch: auth.Token(12), node: n, text: text, bom: bom, crlf: crlf,
			peers: map[string]*livePeer{}, wake: make(chan struct{}), savedAt: n.MTime,
			seen: map[string]int64{}, history: []liveVersion{{n.ID, text}}}
		s.live.mu.Lock()
		if d = s.live.docs[id]; d == nil {
			d = fresh
			s.live.docs[id] = d
		}
		s.live.mu.Unlock()
	}

	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	if s.live.docs[id] != d {
		return httpError{http.StatusConflict, "Bitte noch einmal öffnen."}
	}
	name := in.Name
	if len(name) > 40 {
		name = name[:40]
	}
	d.left = time.Time{}
	d.peers[in.ClientID] = &livePeer{ID: in.ClientID, Name: name, seen: time.Now()}
	d.rev++
	d.notify()
	return writeJSON(w, map[string]any{
		"epoch":   d.epoch,
		"version": d.version(),
		"doc":     string(utf16.Decode(d.text)),
		"node":    d.node,
		"state":   d.state(in.ClientID),
	})
}

// state is what a pull reports besides the changes. The answer is written after
// the lock is released, so it holds copies of what goes on changing.
func (d *liveDoc) state(self string) map[string]any {
	peers := []livePeer{}
	for _, p := range d.peers {
		if p.ID != self {
			peers = append(peers, *p)
		}
	}
	return map[string]any{
		"rev":     d.rev,
		"peers":   peers,
		"pending": d.saved != d.version(),
		"savedAt": d.savedAt,
		"problem": d.problem,
		"gone":    d.gone,
		"node":    d.node,
		"notice":  d.notice, "noticeAt": d.noticed,
	}
}

func (s *Server) livePush(w http.ResponseWriter, r *http.Request) error {
	s.liveInit()
	var in struct {
		Epoch    string
		ClientID string
		Version  int
		Updates  []json.RawMessage
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxEdit*2)).Decode(&in); err != nil {
		return badRequest("ungültige Anfrage")
	}
	if len(in.Updates) > liveMaxUpdates {
		return badRequest("zu viele Änderungen auf einmal")
	}
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	d, err := s.liveDocOf(r, in.Epoch)
	if err != nil {
		return err
	}
	if d.gone {
		return httpError{http.StatusGone, d.problem}
	}
	if in.Version != d.version() {
		// The client missed changes; it pulls them and tries again.
		return writeJSON(w, map[string]any{"ok": false, "version": d.version()})
	}
	text := d.text
	parsed := make([]changeSet, len(in.Updates))
	for i, raw := range in.Updates {
		cs, err := parseChanges(raw)
		if err == nil {
			text, err = cs.apply(text)
		}
		if err != nil {
			// The client's text differs from the server's. It starts over from
			// the server's text and carries its own typing across.
			s.Engine.Store.Log(store.LevelWarn, store.KindSystem, "Live-Editor: Änderung an „%s“ passte nicht zum Text, das Gerät gleicht neu ab", d.node.Name)
			return httpError{http.StatusConflict, "Der Text wird neu abgeglichen."}
		}
		parsed[i] = cs
	}
	if len(text) > maxEdit {
		return httpError{http.StatusRequestEntityTooLarge, "Die Datei ist zu groß für den Editor (höchstens 10 MB)."}
	}
	d.text = text
	for i, raw := range in.Updates {
		d.add(in.ClientID, raw, parsed[i])
	}
	d.touch()
	d.notify()
	return writeJSON(w, map[string]any{"ok": true, "version": d.version()})
}

// livePull waits until there are changes after version or the state differs
// from rev, then returns them.
func (s *Server) livePull(w http.ResponseWriter, r *http.Request) error {
	s.liveInit()
	s.streams.init()
	q := r.URL.Query()
	version, err1 := strconv.Atoi(q.Get("version"))
	rev, err2 := strconv.Atoi(q.Get("rev"))
	if err1 != nil || err2 != nil {
		return badRequest("ungültige Anfrage")
	}
	self := q.Get("clientID")
	timeout := time.NewTimer(livePollWait)
	defer timeout.Stop()
	for {
		s.live.mu.Lock()
		d, err := s.liveDocOf(r, q.Get("epoch"))
		if err != nil {
			s.live.mu.Unlock()
			return err
		}
		if version < 0 || version > d.version() {
			s.live.mu.Unlock()
			return badRequest("unbekannte Version")
		}
		p := d.peers[self]
		if p == nil {
			// Back after a timeout: the client shows up as an editor again.
			p = &livePeer{ID: self, Name: q.Get("name")}
			d.peers[self] = p
			d.rev++
		}
		p.seen = time.Now()
		if version < d.version() || rev != d.rev {
			out := map[string]any{"updates": append([]liveUpdate{}, d.updates[version:]...), "version": d.version(), "state": d.state(self)}
			s.live.mu.Unlock()
			return writeJSON(w, out)
		}
		wake := d.wake
		s.live.mu.Unlock()
		select {
		case <-wake:
		case <-timeout.C:
			return writeJSON(w, map[string]any{"updates": []liveUpdate{}, "version": version})
		case <-r.Context().Done():
			return nil
		case <-s.streams.done:
			return writeJSON(w, map[string]any{"updates": []liveUpdate{}, "version": version})
		}
	}
}

// livePresence stores where a client's cursor is, mapped to the latest version.
func (s *Server) livePresence(w http.ResponseWriter, r *http.Request) error {
	s.liveInit()
	var in struct {
		Epoch, ClientID, Name string
		Version, Anchor, Head int
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	d, err := s.liveDocOf(r, in.Epoch)
	if err != nil {
		return err
	}
	if in.Version < 0 || in.Version > d.version() || in.Anchor < 0 || in.Head < 0 {
		return badRequest("unbekannte Version")
	}
	for _, cs := range d.changes[in.Version:] {
		in.Anchor, in.Head = cs.mapPos(in.Anchor), cs.mapPos(in.Head)
	}
	size := len(d.text)
	p := d.peers[in.ClientID]
	if p == nil {
		p = &livePeer{ID: in.ClientID}
		d.peers[in.ClientID] = p
	}
	p.Name = in.Name
	if len(p.Name) > 40 {
		p.Name = p.Name[:40]
	}
	p.Anchor, p.Head, p.seen = min(in.Anchor, size), min(in.Head, size), time.Now()
	d.rev++
	d.notify()
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// liveLeave ends a client's part. The last one out stores the file.
func (s *Server) liveLeave(w http.ResponseWriter, r *http.Request) error {
	s.liveInit()
	var in struct{ Epoch, ClientID string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	d, err := s.liveDocOf(r, in.Epoch)
	if err != nil {
		return err
	}
	delete(d.peers, in.ClientID)
	d.rev++
	d.notify()
	if len(d.peers) == 0 {
		// Without success, for example because a new version just came in over
		// SFTP, the loop goes on with it.
		s.liveSave(d)
		s.liveRest(d)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// liveLoop writes drafts, stores files and ends sessions nobody uses.
func (s *Server) liveLoop() {
	defer close(s.live.ended)
	t := time.NewTicker(liveTick)
	defer t.Stop()
	for {
		select {
		case <-s.live.stop:
			return
		case <-t.C:
		}
		s.liveSyncAll(context.Background())
		s.live.mu.Lock()
		now := time.Now()
		for _, d := range s.liveDocs() {
			for id, p := range d.peers {
				if now.Sub(p.seen) > livePeerTimeout {
					delete(d.peers, id)
					d.rev++
					d.notify()
				}
			}
			dirty := d.saved != d.version()
			switch {
			case dirty && (len(d.peers) == 0 || now.Sub(d.last) >= liveSaveIdle || now.Sub(d.first) >= liveSaveMax):
				s.liveSave(d)
			case dirty && d.drafted != d.version() && now.Sub(d.last) >= liveDraftDelay:
				s.liveDraft(d)
			}
			s.liveRest(d)
		}
		s.live.mu.Unlock()
	}
}

// liveDocs lists each session once; the caller holds the lock.
func (s *Server) liveDocs() []*liveDoc {
	seen := map[*liveDoc]bool{}
	var out []*liveDoc
	for _, d := range s.live.docs {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// liveRest ends a session nobody uses. It stays in memory for a moment: a sync
// client may have read the file before the last change and upload its version
// only now, and that still has to be merged.
func (s *Server) liveRest(d *liveDoc) {
	switch {
	case len(d.peers) > 0 || d.saved != d.version() && !d.gone:
		return
	case d.gone || !d.left.IsZero() && time.Since(d.left) > liveLinger:
		s.liveDrop(d)
	case d.left.IsZero():
		os.Remove(s.draftPath(d))
		// Editors that come back start over.
		d.left, d.epoch = time.Now(), auth.Token(12)
		d.updates, d.changes, d.saved, d.drafted = nil, nil, 0, 0
		d.notify()
	}
}

func (s *Server) liveDrop(d *liveDoc) {
	for id, x := range s.live.docs {
		if x == d {
			delete(s.live.docs, id)
		}
	}
	if d.saved == d.version() {
		os.Remove(s.draftPath(d))
	}
	d.notify()
}

const draftPurpose = "draft"

// draft is what a crash leaves behind for liveRecover.
type draft struct {
	Node    int64  `json:"node"`
	Parent  int64  `json:"parent"`
	Name    string `json:"name"`
	Content []byte `json:"content"`
}

// Drafts are encrypted, because the file they belong to may be.
func (s *Server) liveDraft(d *liveDoc) {
	v := s.Engine.Vault()
	if v == nil {
		return
	}
	if err := os.MkdirAll(s.draftDir(), 0o700); err != nil {
		return
	}
	data, _ := json.Marshal(draft{Node: d.node.ID, Parent: d.node.ParentID, Name: d.node.Name, Content: fileOf(d.text, d.bom, d.crlf)})
	data, err := v.Seal(draftPurpose, data)
	if err != nil {
		return
	}
	tmp := s.draftPath(d) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err == nil && os.Rename(tmp, s.draftPath(d)) == nil {
		d.drafted = d.version()
	}
}

// liveSave stores the text as a new version of the file; the caller holds the
// lock. A version from elsewhere is never overwritten: it has to be merged by
// liveSync first, until then the text stays unsaved.
func (s *Server) liveSave(d *liveDoc) {
	if d.gone || d.saved == d.version() {
		return
	}
	n := s.liveCurrent(d)
	if n == nil || n.ID != d.node.ID {
		s.liveDraft(d)
		return
	}
	node, err := s.storeText(n, fileOf(d.text, d.bom, d.crlf))
	if errors.Is(err, store.ErrChanged) || errors.Is(err, store.ErrFolderGone) {
		s.liveDraft(d)
		return
	}
	if err != nil {
		s.liveDraft(d)
		problem := "Speichern fehlgeschlagen: " + err.Error()
		if d.problem != problem {
			d.problem = problem
			d.rev++
			d.notify()
		}
		return
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindUpload, "„%s“ im Live-Editor gespeichert (%d Bytes)", node.Name, node.Size)
	s.liveStored(d, node, d.text)
	d.saved = d.version()
	d.first = time.Time{}
	d.savedAt = time.Now().Unix()
	d.problem = ""
	d.rev++
	d.notify()
	os.Remove(s.draftPath(d))
}

// FlushLive stores every open document, for a shutdown.
func (s *Server) FlushLive() {
	s.liveInit()
	if s.Engine.Vault() == nil {
		return
	}
	// A client may store another version in between; then merge again.
	for range 3 {
		s.liveSyncAll(context.Background())
		s.live.mu.Lock()
		open := 0
		for _, d := range s.liveDocs() {
			if s.liveSave(d); d.saved != d.version() && !d.gone {
				if s.liveCurrent(d) == nil {
					s.liveGone(d)
					continue
				}
				open++
			}
		}
		s.live.mu.Unlock()
		if open == 0 {
			return
		}
	}
}

// liveRecover stores drafts a crash left behind. It runs once the vault is open.
func (s *Server) liveRecover() {
	paths, _ := filepath.Glob(filepath.Join(s.draftDir(), "*.json"))
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if v := s.Engine.Vault(); v == nil {
			return
		} else if plain, err := v.Open(draftPurpose, data); err == nil {
			data = plain // older versions wrote drafts unencrypted
		}
		var dr draft
		if json.Unmarshal(data, &dr) != nil {
			s.Engine.Store.Log(store.LevelError, store.KindSystem, "Entwurf %s ist nicht lesbar", filepath.Base(p))
			continue
		}
		name, err := s.recoverDraft(&dr)
		if err != nil {
			s.Engine.Store.Log(store.LevelError, store.KindSystem, "Entwurf von „%s“ nicht wiederhergestellt: %v", dr.Name, err)
			continue
		}
		s.Engine.Store.Log(store.LevelWarn, store.KindUpload, "„%s“ aus einem Entwurf des Live-Editors wiederhergestellt", name)
		os.Remove(p)
	}
}

// recoverDraft stores a draft as the new version of the file it was made on. If
// the file has changed since, for example over SFTP, the draft becomes a file
// next to it, so neither version is lost.
func (s *Server) recoverDraft(dr *draft) (string, error) {
	st := s.Engine.Store
	n, err := st.Get(dr.Node)
	if err != nil || n.IsDir {
		// The file is gone for good; the draft goes next to where it was.
		n = &store.Node{ParentID: dr.Parent, Name: dr.Name}
	}
	if parent, err := st.Get(n.ParentID); err != nil || !parent.IsDir || !st.Alive(parent) {
		n = &store.Node{ParentID: store.RootID, Name: n.Name}
	}
	if n.ID == 0 {
		n.Encrypted, _ = st.EncryptByDefault(n.ParentID)
	}
	if n.ID != 0 && n.TrashedAt == 0 {
		_, err := s.storeText(n, dr.Content)
		return n.Name, err
	}
	ext := filepath.Ext(n.Name)
	stem := strings.TrimSuffix(n.Name, ext)
	for i := 0; i < 100; i++ {
		fresh := *n
		fresh.ID, fresh.TrashedAt = 0, 0
		if i == 1 {
			fresh.Name = stem + " (Entwurf)" + ext
		} else if i > 1 {
			fresh.Name = fmt.Sprintf("%s (Entwurf %d)%s", stem, i, ext)
		}
		if _, err = s.storeText(&fresh, dr.Content); !errors.Is(err, store.ErrChanged) {
			return fresh.Name, err
		}
	}
	return "", err
}
