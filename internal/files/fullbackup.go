package files

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"telegram-explorer/internal/vault"
)

// A full backup holds the whole data directory: the database with the
// Telegram session, accounts, shares and settings, the stage files of uploads
// that have not reached Telegram yet, previews and editor drafts. Restored on
// another machine, the server carries on where the old one stopped.

// RestoreDir is where a restore is unpacked before it replaces the data
// directory on the next start.
const RestoreDir = "restore-new"

const (
	restoreDone  = ".complete"
	manifestName = "manifest.json"
	dbName       = "telex.db"
)

// Manifest describes a full backup.
type Manifest struct {
	Version int       `json:"version"`
	Created time.Time `json:"created"`
	Files   int       `json:"files"`
	Bytes   int64     `json:"bytes"`
}

// DataDir is the directory holding the database and the stage directory.
func (e *Engine) DataDir() string { return filepath.Dir(e.Dir) }

// skipped reports entries of the data directory that never go into a backup.
func skipped(rel string) bool {
	top := strings.SplitN(rel, "/", 2)[0]
	switch {
	case top == RestoreDir, top == "restore-upload.part", top == "stage":
		return true
	case strings.HasPrefix(top, dbName):
		return true // telex.db, -wal, -shm: the snapshot replaces them
	case strings.HasPrefix(top, "backup-") && strings.HasSuffix(top, ".tmp"):
		return true // another backup being written
	}
	return false
}

type backupFile struct {
	rel  string
	f    *os.File
	size int64
	mode fs.FileMode
	mod  time.Time
}

// WriteFullBackup writes an encrypted full backup to w.
func (e *Engine) WriteFullBackup(w io.Writer) (err error) {
	v := e.Vault()
	if v == nil {
		return ErrLocked
	}
	header, err := e.Store.Setting("vault")
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(e.DataDir(), "backup-*.tmp")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	snapshot := filepath.Join(tmp, dbName)

	// The database and the stage files have to match: an upload finishing
	// right now must not leave a pending file without its data behind.
	var list []backupFile
	defer func() {
		for _, b := range list {
			b.f.Close()
		}
	}()
	add := func(rel, p string) {
		f, err := os.Open(p)
		if err != nil {
			return
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() {
			f.Close()
			return
		}
		list = append(list, backupFile{rel: rel, f: f, size: st.Size(), mode: st.Mode().Perm(), mod: st.ModTime()})
	}
	e.stageMu.Lock()
	err = e.Store.Snapshot(snapshot)
	if err == nil {
		add(dbName, snapshot)
		// Files waiting for Telegram, and resumable browser uploads. Other
		// in-*.tmp are transfers still being received; they are not files yet.
		used, _ := e.Store.StagePaths()
		entries, _ := os.ReadDir(e.Dir)
		for _, entry := range entries {
			p := filepath.Join(e.Dir, entry.Name())
			if used[p] || strings.HasPrefix(entry.Name(), "up-") {
				add("stage/"+entry.Name(), p)
			}
		}
	}
	e.stageMu.Unlock()
	if err != nil {
		return err
	}
	if len(list) == 0 || list[0].rel != dbName {
		return errors.New("Datenbank-Schnappschuss fehlt")
	}

	filepath.WalkDir(e.DataDir(), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(e.DataDir(), p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if skipped(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			add(rel, p)
		}
		return nil
	})

	enc, err := v.NewStreamBackup(w, header)
	if err != nil {
		return err
	}
	zw, _ := gzip.NewWriterLevel(enc, gzip.BestSpeed)
	tw := tar.NewWriter(zw)
	m := Manifest{Version: 1, Created: time.Now().UTC(), Files: len(list)}
	for _, b := range list {
		m.Bytes += b.size
	}
	raw, _ := json.Marshal(m)
	if err := tw.WriteHeader(&tar.Header{Name: manifestName, Mode: 0o600, Size: int64(len(raw)), ModTime: m.Created}); err != nil {
		return err
	}
	if _, err := tw.Write(raw); err != nil {
		return err
	}
	for _, b := range list {
		hdr := &tar.Header{Name: b.rel, Mode: int64(b.mode), Size: b.size, ModTime: b.mod, Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		// Files may keep growing while the backup runs; the size from the
		// moment of the snapshot is what counts.
		if _, err := io.Copy(tw, io.NewSectionReader(b.f, 0, b.size)); err != nil {
			return fmt.Errorf("%s: %w", b.rel, err)
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	return enc.Close()
}

// UnpackFullBackup decrypts a full backup into dataDir/restore-new. Nothing
// in the data directory changes until ApplyRestore runs on the next start.
func UnpackFullBackup(r io.Reader, passphrase, dataDir string) (*Manifest, error) {
	plain, err := vault.OpenStreamBackup(r, passphrase)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(dataDir, RestoreDir)
	if err := os.RemoveAll(dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	m, err := unpack(plain, dir)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, restoreDone), nil, 0o600); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return m, nil
}

func unpack(r io.Reader, dir string) (*Manifest, error) {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("Backup lässt sich nicht entpacken: %w", err)
	}
	tr := tar.NewReader(zr)
	var m *Manifest
	files := 0
	haveDB := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("Backup lässt sich nicht entpacken: %w", err)
		}
		if hdr.Name == manifestName {
			m = &Manifest{}
			if err := json.NewDecoder(io.LimitReader(tr, 1<<16)).Decode(m); err != nil {
				return nil, errors.New("Backup-Datei ist beschädigt")
			}
			continue
		}
		name := path.Clean(hdr.Name)
		if hdr.Typeflag != tar.TypeReg || !filepath.IsLocal(filepath.FromSlash(name)) || path.IsAbs(name) || name == "." || strings.HasPrefix(name, "../") || name == ".." || skippedOnRestore(name) {
			return nil, fmt.Errorf("unerwarteter Eintrag im Backup: %q", hdr.Name)
		}
		target := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, err
		}
		_, err = io.Copy(f, tr)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return nil, err
		}
		os.Chtimes(target, hdr.ModTime, hdr.ModTime)
		files++
		if name == dbName {
			haveDB = true
		}
	}
	// The tar reader stops at its end marker; reading on checks that the
	// encrypted stream really ended there and was not cut off.
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return nil, err
	}
	if m == nil || !haveDB || files != m.Files {
		return nil, errors.New("Backup ist unvollständig")
	}
	return m, nil
}

func skippedOnRestore(name string) bool {
	return name != dbName && skipped(name) && !strings.HasPrefix(name, "stage/")
}

// ApplyRestore moves an unpacked restore into place. It runs before the
// database is opened and returns true if it replaced the data directory.
func ApplyRestore(dataDir string) (bool, error) {
	dir := filepath.Join(dataDir, RestoreDir)
	if _, err := os.Stat(filepath.Join(dir, restoreDone)); err != nil {
		// An unpack that did not finish is worthless.
		os.RemoveAll(dir)
		return false, nil
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return false, err
	}
	for _, e := range entries {
		if e.Name() != RestoreDir {
			if err := os.RemoveAll(filepath.Join(dataDir, e.Name())); err != nil {
				return false, err
			}
		}
	}
	restored, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	for _, e := range restored {
		if e.Name() == restoreDone {
			continue
		}
		if err := os.Rename(filepath.Join(dir, e.Name()), filepath.Join(dataDir, e.Name())); err != nil {
			return false, err
		}
	}
	return true, os.RemoveAll(dir)
}
