package store

import (
	"sync"
)

// Folder is a live folder in the tree of the sidebar.
type Folder struct {
	ID       int64  `json:"id"`
	ParentID int64  `json:"parentId"`
	Name     string `json:"name"`
	Policy   int    `json:"policy"`
	Shared   bool   `json:"shared,omitempty"`
}

type totals struct{ files, size, segments int64 }

// tree is a picture of all live folders with what they hold. One pass over the
// database makes it, and it stays valid until something changes. Asking the
// database for each folder on its own took longer the more there were.
type tree struct {
	version int64
	folders []Folder
	totals  map[int64]*totals
	stats   Stats
}

type treeCache struct {
	mu  sync.Mutex
	cur *tree
}

func (s *Store) snapshot() (*tree, error) {
	s.tree.mu.Lock()
	defer s.tree.mu.Unlock()
	// The version comes first: a change during the pass makes the picture
	// outdated at once, not wrong for good.
	version, err := s.FileChanges()
	if err != nil {
		return nil, err
	}
	if t := s.tree.cur; t != nil && t.version == version {
		return t, nil
	}
	t := &tree{version: version, totals: map[int64]*totals{}}
	if err := s.readTree(t); err != nil {
		return nil, err
	}
	s.tree.cur = t
	return t, nil
}

func (s *Store) readTree(t *tree) error {
	rows, err := s.db.Query(`SELECT id, COALESCE(parent_id, 0), name, policy,
		EXISTS(SELECT 1 FROM shares s WHERE s.node_id = nodes.id AND ` + activeShare + `)
		FROM nodes WHERE is_dir = 1 AND trashed_at IS NULL`)
	if err != nil {
		return err
	}
	defer rows.Close()
	below := map[int64][]Folder{}
	for rows.Next() {
		var f Folder
		if err := rows.Scan(&f.ID, &f.ParentID, &f.Name, &f.Policy, &f.Shared); err != nil {
			return err
		}
		below[f.ParentID] = append(below[f.ParentID], f)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	// Parents before children. What hangs below a trashed folder is never
	// reached and so does not count as live.
	t.folders = append(t.folders, below[0]...)
	for i := 0; i < len(t.folders); i++ {
		t.folders = append(t.folders, below[t.folders[i].ID]...)
	}
	for _, f := range t.folders {
		t.totals[f.ID] = &totals{}
	}

	rows, err = s.db.Query(`SELECT parent_id, COUNT(*), SUM(size), SUM(encrypted), SUM(state = 'ready' AND verify_status = ''),
		SUM(verify_status = 'bad'), MAX(CASE WHEN state = 'ready' THEN ctime ELSE 0 END)
		FROM nodes WHERE is_dir = 0 AND trashed_at IS NULL GROUP BY parent_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	st := &t.stats
	for rows.Next() {
		var parent, files, size, encrypted, unverified, bad, last int64
		if err := rows.Scan(&parent, &files, &size, &encrypted, &unverified, &bad, &last); err != nil {
			return err
		}
		sum := t.totals[parent]
		if sum == nil {
			continue
		}
		sum.files, sum.size = files, size
		st.Files += files
		st.Size += size
		st.Encrypted += encrypted
		st.Unverified += unverified
		st.Corrupted += bad
		st.LastUpload = max(st.LastUpload, last)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	st.Plain = st.Files - st.Encrypted
	st.Folders = int64(max(0, len(t.folders)-1))

	rows, err = s.db.Query(`SELECT n.parent_id, COUNT(*), SUM(b.size) FROM blocks b JOIN nodes n ON n.id = b.node_id WHERE n.trashed_at IS NULL GROUP BY n.parent_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var parent, segments, stored int64
		if err := rows.Scan(&parent, &segments, &stored); err != nil {
			return err
		}
		if sum := t.totals[parent]; sum != nil {
			sum.segments = segments
			st.Segments += segments
			st.Stored += stored
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	// Children pass what they hold on to their parent, last ones first.
	for i := len(t.folders) - 1; i > 0; i-- {
		f := t.folders[i]
		if up := t.totals[f.ParentID]; up != nil {
			own := t.totals[f.ID]
			up.files += own.files
			up.size += own.size
			up.segments += own.segments
		}
	}

	var allFiles, allSize int64
	if err := s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(size), 0) FROM nodes WHERE is_dir = 0`).Scan(&allFiles, &allSize); err != nil {
		return err
	}
	st.TrashFiles, st.TrashSize = allFiles-st.Files, allSize-st.Size
	return nil
}

// Folders returns all live folders, parents before their children.
func (s *Store) Folders() ([]Folder, error) {
	t, err := s.snapshot()
	if err != nil {
		return nil, err
	}
	return t.folders, nil
}

// addFolderTotals fills in what a folder contains, with everything below it.
func (s *Store) addFolderTotals(list []*Node) error {
	t, err := s.snapshot()
	if err != nil {
		return err
	}
	for _, n := range list {
		if sum := t.totals[n.ID]; n.IsDir && sum != nil {
			n.FileCount, n.Size, n.Segments = sum.files, sum.size, sum.segments
		}
	}
	return nil
}

// Stats summarizes everything that is not in the trash, plus the trash itself.
func (s *Store) Stats() (*Stats, error) {
	t, err := s.snapshot()
	if err != nil {
		return nil, err
	}
	st := t.stats
	// Shares end by themselves, so they are counted every time.
	rows, err := s.db.Query(`SELECT COALESCE(n.parent_id, 0), COALESCE(n.is_dir, 0), COALESCE(n.id, 0), s.remote_id IS NOT NULL
		FROM shares s LEFT JOIN nodes n ON n.id = s.node_id WHERE n.trashed_at IS NULL AND ` + activeShare)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var parent, id int64
		var dir, remote bool
		if err := rows.Scan(&parent, &dir, &id, &remote); err != nil {
			return nil, err
		}
		if remote || t.totals[parent] != nil {
			st.Shares++
		}
	}
	return &st, rows.Err()
}
