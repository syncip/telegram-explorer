// Package store persists all metadata in SQLite.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"mime"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

// RootID is the id of the root folder.
const RootID int64 = 1

// Node states.
const (
	StateReady   = "ready"
	StatePending = "pending"
	StateFailed  = "failed"
)

// Folder encryption policies.
const (
	PolicyInherit = 0
	PolicyEncrypt = 1
	PolicyPlain   = 2
)

var (
	ErrNotFound = errors.New("nicht gefunden")
	ErrExists   = errors.New("ein Eintrag mit diesem Namen existiert bereits")
	ErrCycle    = errors.New("ein Ordner kann nicht in sich selbst verschoben werden")
	ErrNotEmpty = errors.New("Ordner ist nicht leer")
	// ErrChanged is returned when a file is no longer the version a caller
	// wanted to replace.
	ErrChanged = errors.New("die Datei wurde inzwischen geändert")
	// ErrFolderGone is returned when the target folder was deleted.
	ErrFolderGone = errors.New("der Zielordner wurde gelöscht")
)

// A share points at a node, or at a path on another storage.
const sharesTable = `CREATE TABLE IF NOT EXISTS shares (
	token         TEXT PRIMARY KEY,
	node_id       INTEGER REFERENCES nodes(id) ON DELETE CASCADE,
	remote_id     INTEGER REFERENCES remotes(id) ON DELETE CASCADE,
	remote_path   TEXT NOT NULL DEFAULT '',
	remote_dir    INTEGER NOT NULL DEFAULT 0,
	captcha       INTEGER NOT NULL DEFAULT 0,
	password_hash TEXT NOT NULL DEFAULT '',
	expires_at    INTEGER NOT NULL DEFAULT 0,
	max_downloads INTEGER NOT NULL DEFAULT 0,
	downloads     INTEGER NOT NULL DEFAULT 0,
	created_at    INTEGER NOT NULL
)`

const schema = `
CREATE TABLE IF NOT EXISTS nodes (
	id          INTEGER PRIMARY KEY,
	parent_id   INTEGER REFERENCES nodes(id) ON DELETE CASCADE,
	name        TEXT NOT NULL,
	is_dir      INTEGER NOT NULL DEFAULT 0,
	size        INTEGER NOT NULL DEFAULT 0,
	mime        TEXT NOT NULL DEFAULT '',
	encrypted   INTEGER NOT NULL DEFAULT 0,
	policy      INTEGER NOT NULL DEFAULT 0,
	state       TEXT NOT NULL DEFAULT 'ready',
	error       TEXT NOT NULL DEFAULT '',
	sha256      TEXT NOT NULL DEFAULT '',
	wrapped_key BLOB,
	stage_path  TEXT NOT NULL DEFAULT '',
	attempts    INTEGER NOT NULL DEFAULT 0,
	next_try    INTEGER NOT NULL DEFAULT 0,
	mtime       INTEGER NOT NULL,
	ctime       INTEGER NOT NULL,
	trashed_at  INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS nodes_unique_name ON nodes(parent_id, name) WHERE trashed_at IS NULL;
CREATE INDEX IF NOT EXISTS nodes_state ON nodes(state);
-- The unique index leaves out the trash, so deleting folders needs this one.
CREATE INDEX IF NOT EXISTS nodes_parent ON nodes(parent_id);
CREATE TABLE IF NOT EXISTS blocks (
	node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
	idx     INTEGER NOT NULL,
	msg_id  INTEGER NOT NULL,
	size    INTEGER NOT NULL,
	PRIMARY KEY (node_id, idx)
);
CREATE TABLE IF NOT EXISTS orphans (msg_id INTEGER PRIMARY KEY);
-- Other storages. config is sealed with the vault, it holds passwords.
CREATE TABLE IF NOT EXISTS remotes (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	name       TEXT NOT NULL,
	kind       TEXT NOT NULL,
	config     BLOB NOT NULL,
	created_at INTEGER NOT NULL
);
-- Copies between storages, and uploads on their way to another storage.
CREATE TABLE IF NOT EXISTS transfers (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	src        TEXT NOT NULL,
	dst        TEXT NOT NULL,
	name       TEXT NOT NULL,
	is_dir     INTEGER NOT NULL DEFAULT 0,
	size       INTEGER NOT NULL DEFAULT 0,
	mtime      INTEGER NOT NULL DEFAULT 0,
	move       INTEGER NOT NULL DEFAULT 0,
	overwrite  INTEGER NOT NULL DEFAULT 0,
	state      TEXT NOT NULL DEFAULT 'pending',
	error      TEXT NOT NULL DEFAULT '',
	attempts   INTEGER NOT NULL DEFAULT 0,
	next_try   INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
` + sharesTable + `;
CREATE INDEX IF NOT EXISTS shares_node ON shares(node_id);
CREATE TABLE IF NOT EXISTS uploads (
	id         TEXT PRIMARY KEY,
	parent_id  INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
	name       TEXT NOT NULL,
	size       INTEGER NOT NULL,
	received   INTEGER NOT NULL DEFAULT 0,
	encrypted  INTEGER NOT NULL,
	overwrite  INTEGER NOT NULL DEFAULT 0,
	mtime      INTEGER NOT NULL,
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS uploads_parent ON uploads(parent_id);
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (
	hash       TEXT PRIMARY KEY,
	id         TEXT NOT NULL UNIQUE,
	kind       TEXT NOT NULL,
	name       TEXT NOT NULL,
	ip         TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	last_seen  INTEGER NOT NULL,
	expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS events (
	id      INTEGER PRIMARY KEY,
	ts      INTEGER NOT NULL,
	level   TEXT NOT NULL,
	kind    TEXT NOT NULL,
	message TEXT NOT NULL
);
`

// Event levels.
const (
	LevelInfo  = "info"
	LevelWarn  = "warn"
	LevelError = "error"
)

// Event kinds.
const (
	KindUpload   = "upload"
	KindDownload = "download"
	KindShare    = "share"
	KindDelete   = "delete"
	KindVerify   = "verify"
	KindLogin    = "login"
	KindTelegram = "telegram"
	KindSystem   = "system"
	KindStorage  = "storage"
)

const eventsKept = 5000

// Event is one line of the protocol page.
type Event struct {
	ID      int64  `json:"id"`
	TS      int64  `json:"ts"`
	Level   string `json:"level"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// Log records an event. Logging must never break the operation it describes,
// so a failure here is only written to the process log.
func (s *Store) Log(level, kind, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	if _, err := s.quietExec(`INSERT INTO events(ts, level, kind, message) VALUES (?, ?, ?, ?)`, time.Now().Unix(), level, kind, msg); err != nil {
		log.Printf("event: %v", err)
		return
	}
	if level != LevelInfo {
		log.Printf("%s %s: %s", level, kind, msg)
	}
	s.quietExec(`DELETE FROM events WHERE id <= (SELECT MAX(id) FROM events) - ?`, eventsKept)
}

// Events returns the newest events, filtered when level or kind are set.
func (s *Store) Events(level, kind string, limit int) ([]Event, error) {
	rows, err := s.db.Query(`SELECT id, ts, level, kind, message FROM events
		WHERE (? = '' OR level = ?) AND (? = '' OR kind = ?) ORDER BY id DESC LIMIT ?`, level, level, kind, kind, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.TS, &e.Level, &e.Kind, &e.Message); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ClearEvents empties the protocol.
func (s *Store) ClearEvents() error {
	_, err := s.quietExec(`DELETE FROM events`)
	return err
}

// migrations add columns to databases created by older versions.
var migrations = []struct{ table, column, def string }{
	{"nodes", "md5", "TEXT NOT NULL DEFAULT ''"},
	{"nodes", "verify_status", "TEXT NOT NULL DEFAULT ''"},
	{"nodes", "verify_note", "TEXT NOT NULL DEFAULT ''"},
	{"nodes", "verified_at", "INTEGER NOT NULL DEFAULT 0"},
	// An upload to another storage has the path of its folder here.
	{"uploads", "target", "TEXT NOT NULL DEFAULT ''"},
}

// Verification results. VerifyError means the check could not finish, which
// says nothing about the file.
const (
	VerifyOK      = "ok"
	VerifyPresent = "present"
	VerifyBad     = "bad"
	VerifyError   = "error"
)

// Node is a file or a folder.
type Node struct {
	ID           int64  `json:"id"`
	ParentID     int64  `json:"parentId"`
	Name         string `json:"name"`
	IsDir        bool   `json:"isDir"`
	Size         int64  `json:"size"`
	Mime         string `json:"mime"`
	Encrypted    bool   `json:"encrypted"`
	Policy       int    `json:"policy"`
	State        string `json:"state"`
	Error        string `json:"error,omitempty"`
	SHA256       string `json:"sha256,omitempty"`
	MD5          string `json:"md5,omitempty"`
	VerifyStatus string `json:"verifyStatus,omitempty"`
	VerifyNote   string `json:"verifyNote,omitempty"`
	VerifiedAt   int64  `json:"verifiedAt,omitempty"`
	MTime        int64  `json:"mtime"`
	CTime        int64  `json:"ctime"`
	TrashedAt    int64  `json:"trashedAt,omitempty"`
	Shared       bool   `json:"shared"`
	Segments     int64  `json:"segments"`
	// FileCount is the number of files below a folder.
	FileCount int64 `json:"fileCount,omitempty"`
	// Thumb tells the client that /api/nodes/{id}/thumb has a preview.
	Thumb      bool   `json:"thumb,omitempty"`
	WrappedKey []byte `json:"-"`
	StagePath  string `json:"-"`
	Attempts   int    `json:"-"`
}

// Stats summarizes the whole storage.
type Stats struct {
	Files      int64 `json:"files"`
	Folders    int64 `json:"folders"`
	Segments   int64 `json:"segments"`
	Size       int64 `json:"size"`
	Stored     int64 `json:"stored"`
	Encrypted  int64 `json:"encrypted"`
	Plain      int64 `json:"plain"`
	Shares     int64 `json:"shares"`
	TrashFiles int64 `json:"trashFiles"`
	TrashSize  int64 `json:"trashSize"`
	LastUpload int64 `json:"lastUpload"`
	Unverified int64 `json:"unverified"`
	Corrupted  int64 `json:"corrupted"`
}

// Block is one Telegram message that holds a part of a file.
type Block struct {
	Index int
	MsgID int
	Size  int64
}

// Share is a public link.
type Share struct {
	Token        string `json:"token"`
	NodeID       int64  `json:"nodeId"`
	Name         string `json:"name"`
	IsDir        bool   `json:"isDir"`
	PasswordHash string `json:"-"`
	HasPassword  bool   `json:"hasPassword"`
	Trashed      bool   `json:"trashed"`
	ExpiresAt    int64  `json:"expiresAt"`
	MaxDownloads int    `json:"maxDownloads"`
	Downloads    int    `json:"downloads"`
	CreatedAt    int64  `json:"createdAt"`
	// FolderID is the folder that holds the file and Folder the names on the
	// way there, without the root. Only Shares fills them in, for live files.
	FolderID int64    `json:"folderId,omitempty"`
	Folder   []string `json:"folder,omitempty"`
	// RemoteID and Path are set for files on another storage, NodeID is 0 then.
	RemoteID int64  `json:"remote,omitempty"`
	Path     string `json:"path,omitempty"`
	// Captcha asks visitors to show that they are human.
	Captcha bool `json:"captcha"`
}

// Upload is an unfinished resumable web upload.
type Upload struct {
	ID        string
	ParentID  int64
	Name      string
	Size      int64
	Received  int64
	Encrypted bool
	Overwrite bool
	MTime     int64
	CreatedAt int64
	// Target is the folder on another storage, as a Ref. ParentID is the root
	// then and means nothing.
	Target string
}

// Store wraps the database.
type Store struct {
	db *sql.DB
	// quiet counts writes that do not change files, like log lines and
	// session renewals, so FileChanges can leave them out.
	quiet atomic.Int64
	tree  treeCache
}

// Open creates or opens the database.
func Open(path string) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(10000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection serializes all access. Queries always drain their rows
	// before anything else runs, so this cannot deadlock.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("schema: %w", err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migration: %w", err)
	}
	now := time.Now().Unix()
	if _, err := db.Exec(`INSERT OR IGNORE INTO nodes(id, parent_id, name, is_dir, policy, mtime, ctime) VALUES (?, NULL, '', 1, ?, ?, ?)`,
		RootID, PolicyEncrypt, now, now); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func migrate(db *sql.DB) error {
	for _, m := range migrations {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, m.table, m.column).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if _, err := db.Exec(fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s %s`, m.table, m.column, m.def)); err != nil {
			return err
		}
	}
	return migrateShares(db)
}

// migrateShares lets shares point at other storages: node_id was required
// before, which SQLite can only change with a new table.
func migrateShares(db *sql.DB) error {
	var old int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('shares') WHERE name = 'remote_id'`).Scan(&old); err != nil || old > 0 {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{
		`ALTER TABLE shares RENAME TO shares_old`,
		`DROP INDEX IF EXISTS shares_node`,
		sharesTable,
		`INSERT INTO shares(token, node_id, password_hash, expires_at, max_downloads, downloads, created_at)
			SELECT token, node_id, password_hash, expires_at, max_downloads, downloads, created_at FROM shares_old`,
		`DROP TABLE shares_old`,
		`CREATE INDEX shares_node ON shares(node_id)`,
	} {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Changes returns a counter that grows with every write since the start.
func (s *Store) Changes() (int64, error) {
	var n int64
	err := s.db.QueryRow(`SELECT total_changes()`).Scan(&n)
	return n, err
}

// FileChanges is like Changes but leaves out log lines and session renewals,
// so it only moves when files, folders, shares or settings change.
func (s *Store) FileChanges() (int64, error) {
	n, err := s.Changes()
	return n - s.quiet.Load(), err
}

func (s *Store) quietExec(query string, args ...any) (sql.Result, error) {
	res, err := s.db.Exec(query, args...)
	if err == nil {
		if n, err := res.RowsAffected(); err == nil {
			s.quiet.Add(n)
		}
	}
	return res, err
}

// Snapshot writes a consistent copy of the database to path.
func (s *Store) Snapshot(path string) error {
	_, err := s.db.Exec(`VACUUM INTO ?`, path)
	return err
}

const activeShare = `(s.expires_at = 0 OR s.expires_at > CAST(strftime('%s', 'now') AS INTEGER)) AND (s.max_downloads = 0 OR s.downloads < s.max_downloads)`

const nodeCols = `id, COALESCE(parent_id, 0), name, is_dir, size, mime, encrypted, policy, state, error, sha256, md5, verify_status, verify_note, verified_at,
	wrapped_key, stage_path, attempts, mtime, ctime, COALESCE(trashed_at, 0),
	EXISTS(SELECT 1 FROM shares s WHERE s.node_id = nodes.id AND ` + activeShare + `),
	(SELECT COUNT(*) FROM blocks b WHERE b.node_id = nodes.id)`

type scanner interface{ Scan(...any) error }

func scanNode(r scanner) (*Node, error) {
	var n Node
	err := r.Scan(&n.ID, &n.ParentID, &n.Name, &n.IsDir, &n.Size, &n.Mime, &n.Encrypted, &n.Policy, &n.State, &n.Error,
		&n.SHA256, &n.MD5, &n.VerifyStatus, &n.VerifyNote, &n.VerifiedAt,
		&n.WrappedKey, &n.StagePath, &n.Attempts, &n.MTime, &n.CTime, &n.TrashedAt, &n.Shared, &n.Segments)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &n, err
}

func (s *Store) nodes(query string, args ...any) ([]*Node, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Node{}
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Get returns a node, including trashed ones.
func (s *Store) Get(id int64) (*Node, error) {
	return scanNode(s.db.QueryRow(`SELECT `+nodeCols+` FROM nodes WHERE id = ?`, id))
}

// Child looks a live node up by name.
func (s *Store) Child(parent int64, name string) (*Node, error) {
	return scanNode(s.db.QueryRow(`SELECT `+nodeCols+` FROM nodes WHERE parent_id = ? AND name = ? AND trashed_at IS NULL`, parent, name))
}

// List returns the live children of a folder.
func (s *Store) List(parent int64) ([]*Node, error) {
	list, err := s.children(parent)
	if err != nil {
		return nil, err
	}
	return list, s.addFolderTotals(list)
}

func (s *Store) children(parent int64) ([]*Node, error) {
	return s.nodes(`SELECT `+nodeCols+` FROM nodes WHERE parent_id = ? AND trashed_at IS NULL ORDER BY is_dir DESC, name COLLATE NOCASE`, parent)
}

// SetVerify stores the result of a check. A check also fills in an MD5 that
// files from older versions do not have yet.
func (s *Store) SetVerify(id int64, status, note, md5 string) error {
	_, err := s.db.Exec(`UPDATE nodes SET verify_status = ?, verify_note = ?, verified_at = ?,
		md5 = CASE WHEN md5 = '' THEN ? ELSE md5 END WHERE id = ?`, status, note, time.Now().Unix(), md5, id)
	return err
}

// Search finds live nodes by name.
func (s *Store) Search(q string) ([]*Node, error) {
	like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
	all, err := s.nodes(`SELECT `+nodeCols+` FROM nodes WHERE name LIKE ? ESCAPE '\' AND id != ? AND trashed_at IS NULL ORDER BY is_dir DESC, name COLLATE NOCASE LIMIT 500`, like, RootID)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, n := range all {
		if s.alive(n) {
			out = append(out, n)
		}
	}
	return out, nil
}

// alive reports whether no ancestor is in the trash.
func (s *Store) alive(n *Node) bool {
	for n.ParentID != 0 {
		p, err := s.Get(n.ParentID)
		if err != nil || p.TrashedAt != 0 {
			return false
		}
		n = p
	}
	return true
}

// Path returns the chain of nodes from the root down to id.
func (s *Store) Path(id int64) ([]*Node, error) {
	var path []*Node
	for id != 0 {
		n, err := s.Get(id)
		if err != nil {
			return nil, err
		}
		path = append([]*Node{n}, path...)
		id = n.ParentID
	}
	return path, nil
}

// EncryptByDefault resolves the effective policy of a folder.
func (s *Store) EncryptByDefault(folder int64) (bool, error) {
	for {
		n, err := s.Get(folder)
		if err != nil {
			return true, err
		}
		if n.Policy != PolicyInherit {
			return n.Policy == PolicyEncrypt, nil
		}
		if n.ParentID == 0 {
			return true, nil
		}
		folder = n.ParentID
	}
}

// SetPolicy sets a folder's encryption policy.
func (s *Store) SetPolicy(id int64, policy int) error {
	_, err := s.db.Exec(`UPDATE nodes SET policy = ? WHERE id = ? AND is_dir = 1`, policy, id)
	return err
}

func uniqueErr(err error) error {
	if err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return ErrExists
	}
	return err
}

// checkFolder makes sure that a folder exists and is not in the trash, nor any
// folder above it. below, if set, must not be the folder or one above it.
func checkFolder(tx *sql.Tx, id, below int64) error {
	for first := true; id != 0; first = false {
		if id == below {
			return ErrCycle
		}
		var parent int64
		var isDir, trashed bool
		err := tx.QueryRow(`SELECT COALESCE(parent_id, 0), is_dir, trashed_at IS NOT NULL FROM nodes WHERE id = ?`, id).Scan(&parent, &isDir, &trashed)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return ErrFolderGone
		case err != nil:
			return err
		case first && !isDir:
			return errors.New("Ziel ist kein Ordner")
		case trashed:
			return ErrFolderGone
		}
		id = parent
	}
	return nil
}

// occupant is the live node that has a name.
type occupant struct {
	id    int64
	isDir bool
	mtime int64
}

func occupantOf(tx *sql.Tx, parent int64, name string) (o occupant, err error) {
	err = tx.QueryRow(`SELECT id, is_dir, mtime FROM nodes WHERE parent_id = ? AND name = ? AND trashed_at IS NULL`, parent, name).Scan(&o.id, &o.isDir, &o.mtime)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return o, err
}

// supersede moves a replaced file to the trash and hands its links on.
func supersede(tx *sql.Tx, old, by int64) error {
	if _, err := tx.Exec(`UPDATE nodes SET trashed_at = ? WHERE id = ?`, time.Now().Unix(), old); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE shares SET node_id = ? WHERE node_id = ?`, by, old)
	return err
}

// Mkdir creates a folder.
func (s *Store) Mkdir(parent int64, name string) (*Node, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := checkFolder(tx, parent, 0); err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	res, err := tx.Exec(`INSERT INTO nodes(parent_id, name, is_dir, mtime, ctime) VALUES (?, ?, 1, ?, ?)`, parent, name, now, now)
	if err != nil {
		return nil, uniqueErr(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.Get(id)
}

// InsertFile stores a new file. An existing file of that name goes to the trash
// in the same transaction, so a name never points at nothing, and its share
// links move to the new one.
func (s *Store) InsertFile(n *Node, replace bool) (*Node, error) {
	return s.insertFile(n, replace, -1)
}

// InsertFileOver is like InsertFile, but only replaces the version with the id
// old. If another one took its place, it changes nothing and returns ErrChanged.
// With old = 0 the name must be free.
func (s *Store) InsertFileOver(n *Node, old int64) (*Node, error) {
	return s.insertFile(n, true, old)
}

func (s *Store) insertFile(n *Node, replace bool, expect int64) (*Node, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := checkFolder(tx, n.ParentID, 0); err != nil {
		return nil, err
	}
	cur, err := occupantOf(tx, n.ParentID, n.Name)
	if err != nil {
		return nil, err
	}
	if expect >= 0 && cur.id != expect {
		return nil, ErrChanged
	}
	now := time.Now().Unix()
	mtime := n.MTime
	if mtime == 0 {
		// Sync clients compare whole seconds, so a new version always gets a
		// later time than the one it replaces.
		mtime = max(now, cur.mtime+1)
	}
	replace = replace && cur.id != 0 && !cur.isDir
	if replace {
		// The name has to be free before the new row takes it.
		if _, err := tx.Exec(`UPDATE nodes SET trashed_at = ? WHERE id = ?`, now, cur.id); err != nil {
			return nil, err
		}
	}
	res, err := tx.Exec(`INSERT INTO nodes(parent_id, name, size, mime, encrypted, state, sha256, md5, wrapped_key, stage_path, mtime, ctime)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.ParentID, n.Name, n.Size, n.Mime, n.Encrypted, n.State, n.SHA256, n.MD5, n.WrappedKey, n.StagePath, mtime, now)
	if err != nil {
		return nil, uniqueErr(err)
	}
	id, _ := res.LastInsertId()
	if replace {
		if err := supersede(tx, cur.id, id); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.Get(id)
}

// Move renames and/or moves a node. A name that is taken is an error.
func (s *Store) Move(id, newParent int64, newName string) error {
	return s.move(id, newParent, newName, false)
}

// MoveOver is like Move, but a file replaces a file that has the name already,
// in one step: nobody sees the name missing in between.
func (s *Store) MoveOver(id, newParent int64, newName string) error {
	return s.move(id, newParent, newName, true)
}

func (s *Store) move(id, newParent int64, newName string, replace bool) error {
	if id == RootID {
		return errors.New("der Stammordner kann nicht verändert werden")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := checkFolder(tx, newParent, id); err != nil {
		return err
	}
	var isDir bool
	var oldName, kind string
	err = tx.QueryRow(`SELECT is_dir, name, mime FROM nodes WHERE id = ? AND trashed_at IS NULL`, id).Scan(&isDir, &oldName, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if replace {
		cur, err := occupantOf(tx, newParent, newName)
		if err != nil {
			return err
		}
		if cur.id != 0 && cur.id != id {
			if cur.isDir || isDir {
				return ErrExists
			}
			if err := supersede(tx, cur.id, id); err != nil {
				return err
			}
		}
	}
	// Sync clients upload under a temporary name: the type follows the final one.
	if !isDir && filepath.Ext(oldName) != filepath.Ext(newName) {
		kind = MimeOf(newName)
	}
	if _, err := tx.Exec(`UPDATE nodes SET parent_id = ?, name = ?, mime = ? WHERE id = ?`, newParent, newName, kind, id); err != nil {
		return uniqueErr(err)
	}
	return tx.Commit()
}

// MimeOf guesses a content type from the file name.
func MimeOf(name string) string {
	if t := mime.TypeByExtension(strings.ToLower(filepath.Ext(name))); t != "" {
		return t
	}
	return "application/octet-stream"
}

// SetMTime updates the modification time.
func (s *Store) SetMTime(id, mtime int64) error {
	_, err := s.db.Exec(`UPDATE nodes SET mtime = ? WHERE id = ?`, mtime, id)
	return err
}

// Trash moves a node to the trash.
func (s *Store) Trash(id int64) error {
	if id == RootID {
		return errors.New("der Stammordner kann nicht gelöscht werden")
	}
	_, err := s.db.Exec(`UPDATE nodes SET trashed_at = ? WHERE id = ? AND trashed_at IS NULL`, time.Now().Unix(), id)
	return err
}

// ListTrash returns the top-level trash entries.
func (s *Store) ListTrash() ([]*Node, error) {
	return s.nodes(`SELECT ` + nodeCols + ` FROM nodes WHERE trashed_at IS NOT NULL ORDER BY trashed_at DESC`)
}

// Restore takes a node out of the trash. If its name was taken in the meantime
// the restored node gets a suffix instead of failing.
func (s *Store) Restore(id int64) error {
	n, err := s.Get(id)
	if err != nil {
		return err
	}
	parent := n.ParentID
	if p, err := s.Get(parent); err != nil || p.TrashedAt != 0 || !s.alive(p) {
		parent = RootID
	}
	name := n.Name
	for i := 1; ; i++ {
		_, err := s.db.Exec(`UPDATE nodes SET trashed_at = NULL, parent_id = ?, name = ? WHERE id = ?`, parent, name, id)
		if err = uniqueErr(err); !errors.Is(err, ErrExists) {
			return err
		}
		name = fmt.Sprintf("%s (wiederhergestellt %d)", n.Name, i)
	}
}

// Purge removes a node and everything below it for good. Its Telegram messages
// are queued as orphans in the same transaction, so none can be forgotten.
// It returns the ids of the removed files and the stage files that are no longer
// needed.
func (s *Store) Purge(id int64) (ids []int64, stages []string, err error) {
	if id == RootID {
		return nil, nil, errors.New("der Stammordner kann nicht gelöscht werden")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	const tree = `WITH RECURSIVE t(id) AS (SELECT ? UNION ALL SELECT n.id FROM nodes n JOIN t ON n.parent_id = t.id) `
	if _, err := tx.Exec(tree+`INSERT OR IGNORE INTO orphans(msg_id) SELECT msg_id FROM blocks WHERE node_id IN (SELECT id FROM t)`, id); err != nil {
		return nil, nil, err
	}
	rows, err := tx.Query(tree+`SELECT id, stage_path FROM nodes WHERE id IN (SELECT id FROM t) AND is_dir = 0`, id)
	if err != nil {
		return nil, nil, err
	}
	for rows.Next() {
		var n int64
		var p string
		if err := rows.Scan(&n, &p); err != nil {
			rows.Close()
			return nil, nil, err
		}
		ids = append(ids, n)
		if p != "" {
			stages = append(stages, p)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	rows.Close()
	if _, err := tx.Exec(`DELETE FROM nodes WHERE id = ?`, id); err != nil {
		return nil, nil, err
	}
	return ids, stages, tx.Commit()
}

// PurgeBefore returns trash entries older than the cutoff.
func (s *Store) PurgeBefore(cutoff int64) ([]*Node, error) {
	return s.nodes(`SELECT `+nodeCols+` FROM nodes WHERE trashed_at IS NOT NULL AND trashed_at < ?`, cutoff)
}

// Versions returns the older versions of a file: what had the same name in the
// same folder and is still in the trash, newest first.
func (s *Store) Versions(n *Node) ([]*Node, error) {
	return s.nodes(`SELECT `+nodeCols+` FROM nodes WHERE parent_id = ? AND name = ? AND is_dir = 0 AND trashed_at IS NOT NULL ORDER BY trashed_at DESC, id DESC`, n.ParentID, n.Name)
}

// SwapVersion makes an older version the current one. The current one moves to
// the trash and its share links go along to the new one. The restored version
// gets a new time, or sync clients would take it for outdated.
func (s *Store) SwapVersion(current, old int64) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE nodes SET trashed_at = ? WHERE id = ? AND is_dir = 0 AND trashed_at IS NULL`, time.Now().Unix(), current)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	res, err = tx.Exec(`UPDATE nodes SET trashed_at = NULL,
		mtime = MAX(CAST(strftime('%s', 'now') AS INTEGER), (SELECT mtime + 1 FROM nodes WHERE id = ?)) WHERE id = ? AND is_dir = 0 AND trashed_at IS NOT NULL
		AND (parent_id, name) = (SELECT parent_id, name FROM nodes WHERE id = ?)`, current, old, current)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	if _, err := tx.Exec(`UPDATE shares SET node_id = ? WHERE node_id = ?`, old, current); err != nil {
		return err
	}
	return tx.Commit()
}

// StoredBlock is a block together with the file it belongs to.
type StoredBlock struct {
	NodeID int64
	MsgID  int
	Size   int64
}

// StoredBlocks returns the blocks of up to limit files outside the trash with an
// id above after, ordered by file.
func (s *Store) StoredBlocks(after int64, limit int) ([]StoredBlock, error) {
	rows, err := s.db.Query(`SELECT node_id, msg_id, size FROM blocks WHERE node_id IN (
		SELECT id FROM nodes WHERE id > ? AND is_dir = 0 AND state = 'ready' AND size > 0 AND trashed_at IS NULL ORDER BY id LIMIT ?)
		ORDER BY node_id, idx`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StoredBlock
	for rows.Next() {
		var b StoredBlock
		if err := rows.Scan(&b.NodeID, &b.MsgID, &b.Size); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// Descendants returns all live files below a folder with their relative paths.
func (s *Store) Descendants(folder int64, prefix string) (map[string]*Node, error) {
	out := map[string]*Node{}
	children, err := s.children(folder)
	if err != nil {
		return nil, err
	}
	for _, c := range children {
		rel := prefix + c.Name
		if !c.IsDir {
			out[rel] = c
			continue
		}
		sub, err := s.Descendants(c.ID, rel+"/")
		if err != nil {
			return nil, err
		}
		for k, v := range sub {
			out[k] = v
		}
	}
	return out, nil
}

// NextPending returns the next file that is due for upload.
func (s *Store) NextPending(now int64) (*Node, error) {
	return scanNode(s.db.QueryRow(`SELECT `+nodeCols+` FROM nodes WHERE state = 'pending' AND next_try <= ? ORDER BY next_try, id LIMIT 1`, now))
}

// Jobs returns everything that has not reached Telegram yet.
func (s *Store) Jobs() ([]*Node, error) {
	return s.nodes(`SELECT ` + nodeCols + ` FROM nodes WHERE state != 'ready' AND is_dir = 0 ORDER BY id`)
}

// StagePaths returns the stage files still referenced.
func (s *Store) StagePaths() (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT stage_path FROM nodes WHERE stage_path != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out[p] = true
	}
	return out, rows.Err()
}

// RebaseStage points stage paths at dir, for a database restored from a
// machine whose data directory was somewhere else.
func (s *Store) RebaseStage(dir string) error {
	paths, err := s.StagePaths()
	if err != nil {
		return err
	}
	for p := range paths {
		name := p[strings.LastIndexAny(p, `/\`)+1:]
		if moved := filepath.Join(dir, name); moved != p {
			if _, err := s.db.Exec(`UPDATE nodes SET stage_path = ? WHERE stage_path = ?`, moved, p); err != nil {
				return err
			}
		}
	}
	return nil
}

// Retry schedules another upload attempt.
func (s *Store) Retry(id int64, next int64, msg string) error {
	_, err := s.db.Exec(`UPDATE nodes SET attempts = attempts + 1, next_try = ?, error = ? WHERE id = ?`, next, msg, id)
	return err
}

// RetryNow resets a job so it is picked up immediately.
func (s *Store) RetryNow(id int64) error {
	_, err := s.db.Exec(`UPDATE nodes SET state = CASE WHEN stage_path != '' THEN 'pending' ELSE state END, attempts = 0, next_try = 0, error = '' WHERE id = ? AND state != 'ready'`, id)
	return err
}

// Fail marks an upload as finally failed.
func (s *Store) Fail(id int64, msg string) error {
	_, err := s.db.Exec(`UPDATE nodes SET state = 'failed', error = ? WHERE id = ?`, msg, id)
	return err
}

// MarkReady finishes an upload.
func (s *Store) MarkReady(id int64) error {
	_, err := s.db.Exec(`UPDATE nodes SET state = 'ready', error = '', stage_path = '', attempts = 0 WHERE id = ?`, id)
	return err
}

// SetHashes records the checksums of a file.
func (s *Store) SetHashes(id int64, sha, md string) error {
	_, err := s.db.Exec(`UPDATE nodes SET sha256 = ?, md5 = ? WHERE id = ?`, sha, md, id)
	return err
}

// AddBlock records an uploaded block.
func (s *Store) AddBlock(node int64, b Block) error {
	_, err := s.db.Exec(`INSERT INTO blocks(node_id, idx, msg_id, size) VALUES (?, ?, ?, ?)`, node, b.Index, b.MsgID, b.Size)
	return err
}

// Blocks returns the blocks of a file in order.
func (s *Store) Blocks(node int64) ([]Block, error) {
	rows, err := s.db.Query(`SELECT idx, msg_id, size FROM blocks WHERE node_id = ? ORDER BY idx`, node)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Block
	for rows.Next() {
		var b Block
		if err := rows.Scan(&b.Index, &b.MsgID, &b.Size); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// AddOrphan queues a Telegram message for deletion.
func (s *Store) AddOrphan(msgID int) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO orphans(msg_id) VALUES (?)`, msgID)
	return err
}

// Orphans returns messages waiting for deletion.
func (s *Store) Orphans(limit int) ([]int, error) {
	rows, err := s.db.Query(`SELECT msg_id FROM orphans LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var id int
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// RemoveOrphans forgets deleted messages.
func (s *Store) RemoveOrphans(ids []int) error {
	for _, id := range ids {
		if _, err := s.db.Exec(`DELETE FROM orphans WHERE msg_id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}

// Setting returns a raw setting, or nil when unset.
func (s *Store) Setting(key string) ([]byte, error) {
	var v []byte
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return v, err
}

// bookkeeping lists settings the server updates on its own. They must not count
// as a change, or every reconnect would cause another backup.
func bookkeeping(key string) bool {
	switch key {
	case "tg_session", "backups", "backup_at", "auto_verify_at":
		return true
	}
	return strings.HasPrefix(key, "tg_bot_session_")
}

// SetSetting stores a raw setting.
func (s *Store) SetSetting(key string, value []byte) error {
	exec := s.db.Exec
	if bookkeeping(key) {
		exec = s.quietExec
	}
	_, err := exec(`INSERT INTO settings(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// DeleteSetting removes a setting.
func (s *Store) DeleteSetting(key string) error {
	_, err := s.db.Exec(`DELETE FROM settings WHERE key = ?`, key)
	return err
}

const shareCols = `s.token, COALESCE(s.node_id, 0), COALESCE(n.name, ''), COALESCE(n.is_dir, 0), s.password_hash, s.expires_at, s.max_downloads, s.downloads, s.created_at,
	COALESCE(s.remote_id, 0), s.remote_path, s.remote_dir, s.captcha`

func scanShare(r scanner) (*Share, error) {
	var sh Share
	var remoteDir bool
	err := r.Scan(&sh.Token, &sh.NodeID, &sh.Name, &sh.IsDir, &sh.PasswordHash, &sh.ExpiresAt, &sh.MaxDownloads, &sh.Downloads, &sh.CreatedAt,
		&sh.RemoteID, &sh.Path, &remoteDir, &sh.Captcha)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if sh.RemoteID != 0 {
		sh.Name, sh.IsDir = path.Base(sh.Path), remoteDir
	}
	sh.HasPassword = sh.PasswordHash != ""
	return &sh, err
}

// CreateShare stores a share link.
func (s *Store) CreateShare(sh *Share) error {
	var node, remote any
	if sh.RemoteID != 0 {
		remote = sh.RemoteID
	} else {
		node = sh.NodeID
	}
	_, err := s.db.Exec(`INSERT INTO shares(token, node_id, remote_id, remote_path, remote_dir, captcha, password_hash, expires_at, max_downloads, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sh.Token, node, remote, sh.Path, sh.RemoteID != 0 && sh.IsDir, sh.Captcha, sh.PasswordHash, sh.ExpiresAt, sh.MaxDownloads, time.Now().Unix())
	return err
}

// Share returns a link by token. Links of trashed files count as gone.
func (s *Store) Share(token string) (*Share, error) {
	sh, err := scanShare(s.db.QueryRow(`SELECT `+shareCols+` FROM shares s LEFT JOIN nodes n ON n.id = s.node_id WHERE s.token = ?`, token))
	if err != nil || sh.RemoteID != 0 {
		return sh, err
	}
	n, err := s.Get(sh.NodeID)
	if err != nil {
		return nil, err
	}
	if n.TrashedAt != 0 || !s.alive(n) {
		return nil, ErrNotFound
	}
	return sh, nil
}

// Shares lists all links.
func (s *Store) Shares() ([]*Share, error) {
	rows, err := s.db.Query(`SELECT ` + shareCols + ` FROM shares s LEFT JOIN nodes n ON n.id = s.node_id ORDER BY s.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Share{}
	for rows.Next() {
		sh, err := scanShare(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for _, sh := range out {
		if sh.RemoteID != 0 {
			if dir := strings.Trim(path.Dir(sh.Path), "/"); dir != "" {
				sh.Folder = strings.Split(dir, "/")
			}
			continue
		}
		chain, err := s.Path(sh.NodeID)
		sh.Trashed = err != nil || slices.ContainsFunc(chain, func(n *Node) bool { return n.TrashedAt != 0 })
		if sh.Trashed || len(chain) < 2 {
			continue
		}
		folders := chain[:len(chain)-1]
		sh.FolderID = folders[len(folders)-1].ID
		for _, n := range folders[1:] {
			sh.Folder = append(sh.Folder, n.Name)
		}
	}
	return out, nil
}

// UpdateShare saves a changed link. token is the one it had so far, because
// sh may carry a new one.
func (s *Store) UpdateShare(token string, sh *Share) error {
	res, err := s.db.Exec(`UPDATE shares SET token = ?, password_hash = ?, expires_at = ?, max_downloads = ?, captcha = ? WHERE token = ?`,
		sh.Token, sh.PasswordHash, sh.ExpiresAt, sh.MaxDownloads, sh.Captcha, token)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteShare removes a link.
func (s *Store) DeleteShare(token string) error {
	_, err := s.db.Exec(`DELETE FROM shares WHERE token = ?`, token)
	return err
}

// DeleteSharesOf ends all links of a node and returns how many there were.
func (s *Store) DeleteSharesOf(node int64) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM shares WHERE node_id = ?`, node)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CountDownload atomically consumes one download. It reports false when the
// limit is already used up.
func (s *Store) CountDownload(token string) (bool, error) {
	res, err := s.db.Exec(`UPDATE shares SET downloads = downloads + 1 WHERE token = ? AND (max_downloads = 0 OR downloads < max_downloads)`, token)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// CreateUpload registers a resumable upload.
func (s *Store) CreateUpload(u *Upload) error {
	_, err := s.db.Exec(`INSERT INTO uploads(id, parent_id, name, size, encrypted, overwrite, mtime, created_at, target) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.ID, u.ParentID, u.Name, u.Size, u.Encrypted, u.Overwrite, u.MTime, time.Now().Unix(), u.Target)
	return err
}

// Upload returns an unfinished upload.
func (s *Store) Upload(id string) (*Upload, error) {
	var u Upload
	err := s.db.QueryRow(`SELECT id, parent_id, name, size, received, encrypted, overwrite, mtime, created_at, target FROM uploads WHERE id = ?`, id).
		Scan(&u.ID, &u.ParentID, &u.Name, &u.Size, &u.Received, &u.Encrypted, &u.Overwrite, &u.MTime, &u.CreatedAt, &u.Target)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &u, err
}

// SetUploadReceived stores the upload offset. That is no change to the files, or
// every piece of an upload would make all clients load their folder again.
func (s *Store) SetUploadReceived(id string, received int64) error {
	_, err := s.quietExec(`UPDATE uploads SET received = ? WHERE id = ?`, received, id)
	return err
}

// DeleteUpload forgets an upload.
func (s *Store) DeleteUpload(id string) error {
	_, err := s.db.Exec(`DELETE FROM uploads WHERE id = ?`, id)
	return err
}

// UploadsIn returns the unfinished uploads of a folder.
func (s *Store) UploadsIn(parent int64) ([]*Upload, error) {
	return s.uploads(`parent_id = ? AND target = ''`, parent)
}

// UploadsTo is like UploadsIn for a folder on another storage.
func (s *Store) UploadsTo(target string) ([]*Upload, error) { return s.uploads(`target = ?`, target) }

func (s *Store) uploads(where string, args ...any) ([]*Upload, error) {
	rows, err := s.db.Query(`SELECT id, parent_id, name, size, received, encrypted, overwrite, mtime, created_at, target FROM uploads WHERE `+where+` ORDER BY name COLLATE NOCASE`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Upload{}
	for rows.Next() {
		var u Upload
		if err := rows.Scan(&u.ID, &u.ParentID, &u.Name, &u.Size, &u.Received, &u.Encrypted, &u.Overwrite, &u.MTime, &u.CreatedAt, &u.Target); err != nil {
			return nil, err
		}
		out = append(out, &u)
	}
	return out, rows.Err()
}

// StaleUploads returns uploads created before the cutoff.
func (s *Store) StaleUploads(cutoff int64) ([]string, error) {
	rows, err := s.db.Query(`SELECT id FROM uploads WHERE created_at < ?`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Alive reports whether a node and all its folders are outside the trash.
func (s *Store) Alive(n *Node) bool {
	return n.TrashedAt == 0 && s.alive(n)
}
