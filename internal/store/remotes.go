package store

import (
	"database/sql"
	"errors"
	"path"
	"strconv"
	"strings"
	"time"
)

// Remote is a storage next to Telegram.
type Remote struct {
	ID        int64
	Name      string
	Kind      string
	Config    []byte // sealed
	CreatedAt int64
}

// Remotes returns all storages in the order they were added.
func (s *Store) Remotes() ([]*Remote, error) {
	rows, err := s.db.Query(`SELECT id, name, kind, config, created_at FROM remotes ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Remote{}
	for rows.Next() {
		var r Remote
		if err := rows.Scan(&r.ID, &r.Name, &r.Kind, &r.Config, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}

// Remote returns one storage.
func (s *Store) Remote(id int64) (*Remote, error) {
	var r Remote
	err := s.db.QueryRow(`SELECT id, name, kind, config, created_at FROM remotes WHERE id = ?`, id).Scan(&r.ID, &r.Name, &r.Kind, &r.Config, &r.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &r, err
}

// AddRemote stores a new storage and returns its id.
func (s *Store) AddRemote(r *Remote) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO remotes(name, kind, config, created_at) VALUES (?, ?, ?, ?)`, r.Name, r.Kind, r.Config, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateRemote saves the name and the settings of a storage.
func (s *Store) UpdateRemote(r *Remote) error {
	res, err := s.db.Exec(`UPDATE remotes SET name = ?, config = ? WHERE id = ?`, r.Name, r.Config, r.ID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteRemote forgets a storage together with its shares. The files on it are
// not touched.
func (s *Store) DeleteRemote(id int64) error {
	_, err := s.db.Exec(`DELETE FROM remotes WHERE id = ?`, id)
	return err
}

// SharedPaths returns the paths on a storage that have an active share.
func (s *Store) SharedPaths(remote int64) (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT DISTINCT remote_path FROM shares s WHERE remote_id = ? AND `+activeShare, remote)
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

// MoveRemoteShares keeps links working when an entry, or a folder above it, is
// renamed or moved.
func (s *Store) MoveRemoteShares(remote int64, from, to string) error {
	_, err := s.db.Exec(`UPDATE shares SET remote_path = ? || substr(remote_path, ?) WHERE remote_id = ? AND (remote_path = ? OR substr(remote_path, 1, ?) = ?)`,
		to, len([]rune(from))+1, remote, from, len([]rune(from))+1, from+"/")
	return err
}

// DeleteRemoteShares ends the links of an entry. With below also the ones of
// everything in it.
func (s *Store) DeleteRemoteShares(remote int64, p string, below bool) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM shares WHERE remote_id = ? AND (remote_path = ? OR (? AND substr(remote_path, 1, ?) = ?))`,
		remote, p, below, len([]rune(p))+1, p+"/")
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Transfer is a file or folder on its way to another storage. Src and Dst are
// Refs; for an upload Src names a stage file.
type Transfer struct {
	ID    int64  `json:"id"`
	Src   string `json:"src"`
	Dst   string `json:"dst"` // the folder it goes to
	Name  string `json:"name"`
	IsDir bool   `json:"isDir"`
	Size  int64  `json:"size"`
	MTime int64  `json:"-"`
	Move  bool   `json:"move"`
	// Overwrite lets it replace a file with the same name.
	Overwrite bool   `json:"-"`
	State     string `json:"state"`
	Error     string `json:"error,omitempty"`
	Attempts  int    `json:"-"`
}

const transferCols = `id, src, dst, name, is_dir, size, mtime, move, overwrite, state, error, attempts`

// AddTransfer queues a transfer. The queue is no change to the files.
func (s *Store) AddTransfer(t *Transfer) error {
	res, err := s.quietExec(`INSERT INTO transfers(src, dst, name, is_dir, size, mtime, move, overwrite, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.Src, t.Dst, t.Name, t.IsDir, t.Size, t.MTime, t.Move, t.Overwrite, time.Now().Unix())
	if err != nil {
		return err
	}
	t.State = StatePending
	t.ID, err = res.LastInsertId()
	return err
}

func (s *Store) transfers(where string, args ...any) ([]*Transfer, error) {
	rows, err := s.db.Query(`SELECT `+transferCols+` FROM transfers `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Transfer{}
	for rows.Next() {
		var t Transfer
		if err := rows.Scan(&t.ID, &t.Src, &t.Dst, &t.Name, &t.IsDir, &t.Size, &t.MTime, &t.Move, &t.Overwrite, &t.State, &t.Error, &t.Attempts); err != nil {
			return nil, err
		}
		out = append(out, &t)
	}
	return out, rows.Err()
}

// Transfers returns everything that has not arrived yet.
func (s *Store) Transfers() ([]*Transfer, error) { return s.transfers(`ORDER BY id`) }

// DueTransfers returns the transfers that may start now.
func (s *Store) DueTransfers(now int64) ([]*Transfer, error) {
	return s.transfers(`WHERE state = 'pending' AND next_try <= ? ORDER BY next_try, id LIMIT 200`, now)
}

// Transfer returns one transfer.
func (s *Store) Transfer(id int64) (*Transfer, error) {
	list, err := s.transfers(`WHERE id = ?`, id)
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, ErrNotFound
	}
	return list[0], nil
}

// RetryTransfer schedules another attempt.
func (s *Store) RetryTransfer(id, next int64, msg string) error {
	_, err := s.quietExec(`UPDATE transfers SET state = 'pending', attempts = attempts + 1, next_try = ?, error = ? WHERE id = ?`, next, msg, id)
	return err
}

// RestartTransfer makes a transfer start right away.
func (s *Store) RestartTransfer(id int64) error {
	_, err := s.quietExec(`UPDATE transfers SET state = 'pending', attempts = 0, next_try = 0, error = '' WHERE id = ?`, id)
	return err
}

// FailTransfer gives a transfer up until somebody restarts it.
func (s *Store) FailTransfer(id int64, msg string) error {
	_, err := s.quietExec(`UPDATE transfers SET state = 'failed', error = ? WHERE id = ?`, msg, id)
	return err
}

// DeleteTransfer removes a transfer from the queue.
func (s *Store) DeleteTransfer(id int64) error {
	_, err := s.quietExec(`DELETE FROM transfers WHERE id = ?`, id)
	return err
}

// ChildFolder makes sure that a folder exists and returns it.
func (s *Store) ChildFolder(parent int64, name string) (*Node, error) {
	n, err := s.Child(parent, name)
	if errors.Is(err, ErrNotFound) {
		return s.Mkdir(parent, name)
	}
	if err == nil && !n.IsDir {
		return nil, ErrExists
	}
	return n, err
}

// NumberedName returns the name with a number that taken does not refuse.
func NumberedName(name string, dir bool, taken func(string) bool) string {
	ext := ""
	if !dir && strings.LastIndexByte(name, '.') > 0 {
		ext = path.Ext(name)
	}
	out := name
	for i := 2; taken(out); i++ {
		out = strings.TrimSuffix(name, ext) + " (" + strconv.Itoa(i) + ")" + ext
	}
	return out
}
