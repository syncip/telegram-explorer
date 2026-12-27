package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"telegram-explorer/internal/files"
	"telegram-explorer/internal/store"
)

// The places a transfer can start from and end at.

type stageSource struct {
	path string
	t    *store.Transfer
}

func (s stageSource) items(context.Context) ([]item, error) {
	info, err := os.Stat(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, rejected(errors.New("Zwischenspeicher-Datei fehlt, bitte erneut hochladen"))
	}
	if err != nil {
		return nil, err
	}
	mtime := s.t.MTime
	if mtime == 0 {
		mtime = info.ModTime().Unix()
	}
	return []item{{size: info.Size(), mtime: mtime}}, nil
}

func (s stageSource) open(context.Context, item) (io.ReadCloser, error) { return os.Open(s.path) }

func (s stageSource) remove(context.Context) error { return nil }

type fsSource struct {
	fs   FS
	path string
}

func (s fsSource) items(ctx context.Context) ([]item, error) {
	e, err := s.fs.Stat(ctx, s.path)
	if err != nil {
		return nil, err
	}
	out := []item{{isDir: e.IsDir, size: e.Size, mtime: e.MTime}}
	if !e.IsDir {
		return out, nil
	}
	var linked string
	err = Walk(ctx, s.fs, s.path, func(p string, e Entry) bool {
		if e.IsDir && e.Link {
			linked = p
			return false
		}
		out = append(out, item{rel: strings.TrimPrefix(p, s.path+"/"), isDir: e.IsDir, size: e.Size, mtime: e.MTime})
		return true
	})
	if err == nil && linked != "" {
		err = rejected(fmt.Errorf("„%s“ ist eine Verknüpfung zu einem Ordner, das lässt sich nicht kopieren", path.Base(linked)))
	}
	return out, err
}

func (s fsSource) open(ctx context.Context, it item) (io.ReadCloser, error) {
	return s.fs.Read(ctx, path.Join(s.path, it.rel), 0)
}

func (s fsSource) remove(ctx context.Context) error { return s.fs.Remove(ctx, s.path) }

type fsTarget struct {
	fs   FS
	path string
}

func (t fsTarget) mkdir(ctx context.Context, rel string) error {
	p := path.Join(t.path, rel)
	err := t.fs.Mkdir(ctx, p)
	if err != nil {
		if e, serr := t.fs.Stat(ctx, p); serr == nil && e.IsDir {
			return nil
		}
	}
	return err
}

func (t fsTarget) find(ctx context.Context, rel string) (item, bool, error) {
	e, err := t.fs.Stat(ctx, path.Join(t.path, rel))
	if errors.Is(err, store.ErrNotFound) {
		return item{}, false, nil
	}
	return item{rel: rel, isDir: e.IsDir, size: e.Size, mtime: e.MTime}, err == nil, err
}

func (t fsTarget) open(ctx context.Context, it item) (io.ReadCloser, error) {
	return t.fs.Read(ctx, path.Join(t.path, it.rel), 0)
}

func (t fsTarget) put(ctx context.Context, it item, r io.Reader) error {
	return t.fs.Write(ctx, path.Join(t.path, it.rel), r, it.size, it.mtime)
}

type nodeSource struct {
	m  *Manager
	id int64
}

func (s nodeSource) items(ctx context.Context) ([]item, error) {
	n, err := s.m.Engine.Store.Get(s.id)
	if err != nil {
		return nil, err
	}
	if !s.m.Engine.Store.Alive(n) {
		return nil, fmt.Errorf("„%s“: %w", n.Name, store.ErrNotFound)
	}
	out := []item{nodeItem(n, "")}
	var walk func(id int64, prefix string) error
	walk = func(id int64, prefix string) error {
		list, err := s.m.Engine.Store.List(id)
		if err != nil {
			return err
		}
		for _, c := range list {
			out = append(out, nodeItem(c, prefix+c.Name))
			if c.IsDir {
				if err := walk(c.ID, prefix+c.Name+"/"); err != nil {
					return err
				}
			}
		}
		return ctx.Err()
	}
	if n.IsDir {
		err = walk(n.ID, "")
	}
	return out, err
}

func nodeItem(n *store.Node, rel string) item {
	it := item{rel: rel, isDir: n.IsDir, size: n.Size, mtime: n.MTime, node: n}
	if n.IsDir {
		it.size = 0 // lists show the size of the content here
	}
	return it
}

func (s nodeSource) open(ctx context.Context, it item) (io.ReadCloser, error) {
	return s.m.Engine.Open(ctx, it.node)
}

// remove puts the original into the trash like any other deletion.
func (s nodeSource) remove(context.Context) error { return s.m.Engine.Delete(s.id) }

type nodeTarget struct {
	m    *Manager
	root int64
	name string

	mu   sync.Mutex
	dirs map[string]int64
}

func (t *nodeTarget) mkdir(_ context.Context, rel string) error {
	parent, name, err := t.locate(rel)
	if err != nil {
		return err
	}
	n, err := t.m.Engine.Store.ChildFolder(parent, name)
	if err != nil {
		return err
	}
	t.mu.Lock()
	t.dirs[rel] = n.ID
	t.mu.Unlock()
	return nil
}

func (t *nodeTarget) locate(rel string) (parent int64, name string, err error) {
	if rel == "" {
		return t.root, t.name, nil
	}
	dir := path.Dir(rel)
	if dir == "." {
		dir = ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.dirs[dir], telegramName(path.Base(rel)), nil
}

func (t *nodeTarget) find(_ context.Context, rel string) (item, bool, error) {
	parent, name, err := t.locate(rel)
	if err != nil {
		return item{}, false, err
	}
	n, err := t.m.Engine.Store.Child(parent, name)
	if errors.Is(err, store.ErrNotFound) {
		return item{}, false, nil
	}
	if err != nil {
		return item{}, false, err
	}
	return nodeItem(n, rel), true, nil
}

func (t *nodeTarget) open(ctx context.Context, it item) (io.ReadCloser, error) {
	return t.m.Engine.Open(ctx, it.node)
}

func (t *nodeTarget) put(ctx context.Context, it item, r io.Reader) error {
	parent, name, err := t.locate(it.rel)
	if err != nil {
		return err
	}
	e := t.m.Engine
	if err := t.m.room(ctx, it.size); err != nil {
		return err
	}
	encrypted, err := e.Store.EncryptByDefault(parent)
	if err != nil {
		return err
	}
	f, err := e.NewStageFile()
	if err != nil {
		return err
	}
	n, err := io.Copy(f, r)
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && n != it.size {
		err = wrongSize(n, it.size)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		_, err = e.Commit(parent, name, f.Name(), encrypted, it.mtime, false)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// room waits until the uploads to Telegram have made enough space on the disk.
func (m *Manager) room(ctx context.Context, size int64) error {
	for {
		jobs, err := m.Engine.Store.Jobs()
		if err != nil {
			return err
		}
		var waiting int64
		for _, n := range jobs {
			if n.State == store.StatePending {
				waiting += n.Size
			}
		}
		full := m.Engine.CheckSpace(size)
		if full == nil && (waiting == 0 || waiting+size <= backlog) {
			return nil
		}
		if full != nil && (waiting == 0 || !errors.Is(full, files.ErrFull)) {
			return full
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backlogWait):
		}
	}
}
