package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "telex.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// Databases from before other storages existed have to keep their shares.
func TestShareMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "telex.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.Mkdir(RootID, "Bilder")
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE shares`,
		`CREATE TABLE shares (token TEXT PRIMARY KEY, node_id INTEGER NOT NULL REFERENCES nodes(id) ON DELETE CASCADE, password_hash TEXT NOT NULL DEFAULT '',
			expires_at INTEGER NOT NULL DEFAULT 0, max_downloads INTEGER NOT NULL DEFAULT 0, downloads INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL)`,
		`CREATE INDEX shares_node ON shares(node_id)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO shares VALUES ('tok', ?, 'hash', 7, 9, 3, 11)`, n.ID); err != nil {
		t.Fatal(err)
	}
	db.Close()

	for range 2 { // the second start must find nothing left to do
		s, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		sh, err := s.Share("tok")
		if err != nil || sh.NodeID != n.ID || sh.PasswordHash != "hash" || sh.ExpiresAt != 7 || sh.MaxDownloads != 9 || sh.Downloads != 3 || sh.CreatedAt != 11 || sh.Captcha || sh.RemoteID != 0 {
			t.Fatalf("%+v %v", sh, err)
		}
		s.Close()
	}
}

func TestRemoteShares(t *testing.T) {
	s := open(t)
	id, err := s.AddRemote(&Remote{Name: "NAS", Kind: "sftp", Config: []byte("x")})
	if err != nil {
		t.Fatal(err)
	}
	for tok, p := range map[string]string{"a": "/Öl/bild_1.jpg", "b": "/Öl", "c": "/Ölfarbe", "d": "/Öl/tief/x"} {
		if err := s.CreateShare(&Share{Token: tok, RemoteID: id, Path: p, Captcha: tok == "a"}); err != nil {
			t.Fatal(err)
		}
	}
	at := func(tok string) string {
		sh, err := s.Share(tok)
		if err != nil {
			return ""
		}
		return sh.Path
	}
	if err := s.MoveRemoteShares(id, "/Öl", "/Neu/Öle"); err != nil {
		t.Fatal(err)
	}
	for tok, want := range map[string]string{"a": "/Neu/Öle/bild_1.jpg", "b": "/Neu/Öle", "c": "/Ölfarbe", "d": "/Neu/Öle/tief/x"} {
		if got := at(tok); got != want {
			t.Errorf("%s: %q, want %q", tok, got, want)
		}
	}
	if sh, _ := s.Share("a"); !sh.Captcha || sh.Name != "bild_1.jpg" {
		t.Errorf("%+v", sh)
	}
	if n, err := s.DeleteRemoteShares(id, "/Neu/Öle", false); err != nil || n != 1 {
		t.Errorf("only the folder itself: %d %v", n, err)
	}
	if n, err := s.DeleteRemoteShares(id, "/Neu/Öle", true); err != nil || n != 2 {
		t.Errorf("everything below: %d %v", n, err)
	}
	if err := s.DeleteRemote(id); err != nil {
		t.Fatal(err)
	}
	if at("c") != "" {
		t.Error("the shares of a removed storage must go")
	}
}

// The cached tree has to follow every kind of change.
func TestTreeTotals(t *testing.T) {
	s := open(t)
	size := func(id int64) int64 {
		t.Helper()
		list, err := s.List(RootID)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range list {
			if n.ID == id {
				return n.Size
			}
		}
		return -1
	}
	a, _ := s.Mkdir(RootID, "a")
	b, _ := s.Mkdir(a.ID, "b")
	f, err := s.InsertFile(&Node{ParentID: b.ID, Name: "f", Size: 100, State: StateReady}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := size(a.ID); got != 100 {
		t.Errorf("after adding: %d", got)
	}
	if err := s.Move(f.ID, RootID, "f"); err != nil {
		t.Fatal(err)
	}
	if got := size(a.ID); got != 0 {
		t.Errorf("after moving out: %d", got)
	}
	s.Move(f.ID, a.ID, "f")
	s.Trash(b.ID)
	folders, err := s.Folders()
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range folders {
		if d.ID == b.ID {
			t.Error("a trashed folder is still in the tree")
		}
	}
	if got := size(a.ID); got != 100 {
		t.Errorf("after trashing the sibling: %d", got)
	}
}

func TestNumberedName(t *testing.T) {
	taken := map[string]bool{"a.txt": true, "a (2).txt": true, "v1.2": true, ".env": true}
	for _, c := range []struct {
		in, want string
		dir      bool
	}{{"a.txt", "a (3).txt", false}, {"v1.2", "v1.2 (2)", true}, {".env", ".env (2)", false}, {"frei", "frei", false}} {
		if got := NumberedName(c.in, c.dir, func(n string) bool { return taken[n] }); got != c.want {
			t.Errorf("%q: %q, want %q", c.in, got, c.want)
		}
	}
}
