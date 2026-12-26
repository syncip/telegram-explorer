package web

import (
	"context"
	"net/http"
	"os"
	"slices"
	"time"

	"telegram-explorer/internal/files"
	"telegram-explorer/internal/store"
)

// This file keeps live sessions together with versions of the same file that
// arrive over SFTP, WebDAV or an upload. A session remembers the versions it
// has stored or received. A new one from outside was made from one of them, so
// the difference between the two is what the other side changed, and only that
// goes into the text of the editors.

var _ files.Editing = (*Server)(nil)

// serverClient is the author of changes that no editor made.
const serverClient = "server"

// liveHistory limits the versions a session remembers, in characters.
const liveHistory = 8 << 20

type liveVersion struct {
	id   int64
	text []uint16
}

// liveCurrent returns the file a session belongs to as it is now, or nil if
// there is none. A renamed or moved file is still the same one; a replaced one
// is what has its name now.
func (s *Server) liveCurrent(d *liveDoc) *store.Node {
	n, err := s.Engine.Store.Get(d.node.ID)
	if err != nil {
		n = d.node
	}
	if err != nil || n.TrashedAt != 0 {
		if n, err = s.Engine.Store.Child(n.ParentID, n.Name); err != nil || n.IsDir {
			return nil
		}
	}
	if !s.Engine.Store.Alive(n) {
		return nil
	}
	return n
}

// liveStored makes a version the current one of a session.
func (s *Server) liveStored(d *liveDoc, n *store.Node, text []uint16) {
	s.live.docs[n.ID] = d
	d.node = n
	d.history = append(d.history, liveVersion{n.ID, text})
	size := 0
	for i := len(d.history) - 1; i >= 0; i-- {
		if size += len(d.history[i].text); size > liveHistory && i < len(d.history)-1 {
			d.history = slices.Clone(d.history[i+1:])
			return
		}
	}
}

// liveGone ends the work on a deleted file; the caller holds the lock.
func (s *Server) liveGone(d *liveDoc) {
	d.problem = "Die Datei wurde gelöscht."
	if d.saved != d.version() {
		s.liveDraft(d)
		d.problem = "Die Datei wurde gelöscht. Deine letzten Änderungen sind nicht gespeichert."
	}
	d.gone = true
	d.rev++
	d.notify()
}

func (s *Server) liveSyncAll(ctx context.Context) {
	s.live.mu.Lock()
	docs := s.liveDocs()
	s.live.mu.Unlock()
	for _, d := range docs {
		s.liveSync(ctx, d)
	}
}

// liveSync brings a session up to date with its file.
func (s *Server) liveSync(ctx context.Context, d *liveDoc) {
	s.live.mu.Lock()
	n := s.liveCurrent(d)
	if n == nil || n.ID == d.node.ID {
		s.liveSame(d, n)
		s.live.mu.Unlock()
		return
	}
	wait := n.ID == d.refused || time.Now().Before(d.retry)
	s.live.mu.Unlock()
	if wait {
		return
	}

	// Reading may take a download from Telegram, so it happens without the lock.
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var data []byte
	var err error
	if n.Size <= maxEdit {
		if data, err = s.Engine.Load(ctx, n, maxEdit+1); err != nil {
			s.live.mu.Lock()
			d.retry = time.Now().Add(10 * time.Second)
			s.live.mu.Unlock()
			return
		}
	}
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	if s.live.docs[d.node.ID] != d {
		return // the session has ended
	}
	if cur := s.liveCurrent(d); cur == nil || cur.ID != n.ID || cur.ID == d.node.ID {
		return // it changed again, or somebody else was faster
	}
	s.liveMerge(d, n, data)
}

// liveSame handles a file whose content did not change: n is the same version,
// maybe renamed or moved, or nil if the file is not there.
func (s *Server) liveSame(d *liveDoc, n *store.Node) {
	if n == nil {
		// Some tools delete a file and then rename the new one into place.
		if d.missing.IsZero() {
			d.missing = time.Now()
		}
		if !d.gone && time.Since(d.missing) >= liveGoneWait {
			s.liveGone(d)
		}
		return
	}
	d.missing = time.Time{}
	if d.gone && d.node.ID == n.ID && n.Size <= maxEdit {
		// Back from the trash.
		d.gone, d.problem = false, ""
		d.rev++
		d.notify()
	}
	if n.Name != d.node.Name || n.ParentID != d.node.ParentID || n.MTime != d.node.MTime {
		s.marked(n)
		d.node = n
		d.rev++
		d.notify()
	}
}

// liveMerge takes a version from outside into the text; the caller holds the lock.
func (s *Server) liveMerge(d *liveDoc, n *store.Node, data []byte) {
	theirs, bom, crlf, err := textOf(data)
	if err != nil || n.Size > maxEdit {
		d.refused = n.ID
		s.liveGone(d)
		d.problem = "Die Datei wurde durch eine ersetzt, die der Editor nicht öffnen kann."
		return
	}
	dirty := d.saved != d.version()
	client := s.live.from[n.ID]
	delete(s.live.from, n.ID)
	merged, conflict := merge(d.baseFor(n.ID, client, theirs), d.text, theirs)
	if client != "" {
		d.seen[client] = n.ID
	}
	if len(merged) > maxEdit {
		merged, conflict = theirs, true // the editors' version is in the history
	}
	if raw := changesBetween(d.text, merged); raw != nil {
		cs, err := parseChanges(raw)
		if err != nil {
			return
		}
		if merged, err = cs.apply(d.text); err != nil {
			return
		}
		d.text = merged
		d.add(serverClient, raw, cs)
	}
	s.marked(n)
	s.liveStored(d, n, theirs)
	d.bom, d.crlf = bom, crlf
	d.gone, d.problem, d.missing = false, "", time.Time{}
	if slices.Equal(d.text, theirs) {
		d.saved, d.first, d.savedAt = d.version(), time.Time{}, n.MTime
		os.Remove(s.draftPath(d))
	} else {
		d.saved = -1
		d.touch()
	}
	switch {
	case conflict:
		d.notice = "Dieselbe Stelle wurde gleichzeitig hier und woanders geändert. Beide Fassungen stehen jetzt untereinander im Text."
		s.Engine.Store.Log(store.LevelWarn, store.KindUpload, "„%s“ wurde an derselben Stelle im Editor und woanders geändert, beide Fassungen stehen im Text", n.Name)
	case dirty || d.saved == -1:
		d.notice = "Änderungen von außerhalb wurden mit deinen zusammengeführt."
	default:
		d.notice = "Änderungen von außerhalb wurden übernommen."
	}
	d.noticed = time.Now().Unix()
	d.rev++
	d.notify()
}

// baseFor finds the version that a text from outside was made from: the one
// closest to it. Versions older than what the client has already seen are out of
// the question, or a passage deleted there would come back.
func (d *liveDoc) baseFor(id int64, client string, text []uint16) []uint16 {
	latest := len(d.history) - 1
	if id < d.history[0].id {
		return d.history[latest].text // restored on purpose, see below
	}
	from := 0
	for i, v := range d.history {
		if v.id == id {
			// An older version was restored on purpose, so everything after it
			// is taken back.
			return d.history[latest].text
		}
		if seen, ok := d.seen[client]; ok && seen == v.id {
			from = i
		}
	}
	best, least := latest, -1
	for i := latest; i >= from; i-- {
		if n := distance(d.history[i].text, text); least < 0 || n < least {
			best, least = i, n
		}
	}
	return d.history[best].text
}

// liveSettle stores what the editors have open of a file and returns its
// current version.
func (s *Server) liveSettle(ctx context.Context, n *store.Node) *store.Node {
	s.liveSyncAll(ctx)
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	d := s.live.docs[n.ID]
	if d == nil {
		return n
	}
	s.liveSave(d)
	return d.node
}

// Fresh implements files.Editing.
func (s *Server) Fresh(folder int64) bool {
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	changed := false
	for _, d := range s.liveDocs() {
		if d.node.ParentID != folder || d.saved == d.version() || time.Since(d.freshed) < liveFreshGap {
			continue
		}
		s.liveSave(d)
		d.freshed = time.Now()
		changed = changed || d.saved == d.version()
	}
	return changed
}

// Fetched implements files.Editing.
func (s *Server) Fetched(id int64, client string) {
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	if d := s.live.docs[id]; d != nil && client != "" {
		d.seen[client] = id
	}
}

// Stored implements files.Editing.
func (s *Server) Stored(id int64, client string) {
	s.live.mu.Lock()
	docs := s.liveDocs()
	if len(docs) > 0 && client != "" {
		if len(s.live.from) > 1000 {
			clear(s.live.from) // versions of files nobody edits
		}
		s.live.from[id] = client
	}
	s.live.mu.Unlock()
	for _, d := range docs {
		s.liveSync(context.Background(), d)
	}
}

// liveRecreate stores the text of a deleted file as a new file in its place.
func (s *Server) liveRecreate(w http.ResponseWriter, r *http.Request) error {
	var in struct{ Epoch string }
	if err := readJSON(r, &in); err != nil {
		return err
	}
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	d, err := s.liveDocOf(r, in.Epoch)
	if err != nil {
		return err
	}
	if !d.gone {
		return badRequest("die Datei ist noch da")
	}
	fresh := *d.node
	fresh.ID, fresh.TrashedAt = 0, 0
	node, err := s.storeText(&fresh, fileOf(d.text, d.bom, d.crlf))
	if err != nil {
		return err
	}
	s.Engine.Store.Log(store.LevelInfo, store.KindUpload, "Gelöschte Datei „%s“ aus dem Editor neu angelegt", node.Name)
	s.liveStored(d, node, d.text)
	d.saved, d.first, d.savedAt, d.missing = d.version(), time.Time{}, node.MTime, time.Time{}
	d.gone, d.problem = false, ""
	d.rev++
	d.notify()
	os.Remove(s.draftPath(d))
	return writeJSON(w, node)
}
