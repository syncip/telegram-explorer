package remote

import (
	"cmp"
	"context"
	"errors"
	"io"
	"slices"
)

func sortInfos(list []Info) {
	slices.SortFunc(list, func(a, b Info) int { return cmp.Compare(a.ID, b.ID) })
}

// watched notes whether a storage can be reached, for the sidebar.
type watched struct {
	FS
	mt *mount
}

func (w watched) note(err error) error {
	var trust *TrustError
	switch {
	case err == nil:
		if s, _ := w.mt.failure.Load().(string); s != "" {
			w.mt.failure.Store("")
		}
	case errors.Is(err, ErrOffline), errors.Is(err, ErrAuth), errors.As(err, &trust):
		w.mt.failure.Store(err.Error())
	}
	return err
}

func (w watched) List(ctx context.Context, p string) ([]Entry, error) {
	list, err := w.FS.List(ctx, p)
	return list, w.note(err)
}

func (w watched) Stat(ctx context.Context, p string) (Entry, error) {
	e, err := w.FS.Stat(ctx, p)
	return e, w.note(err)
}

func (w watched) Read(ctx context.Context, p string, off int64) (io.ReadCloser, error) {
	r, err := w.FS.Read(ctx, p, off)
	return r, w.note(err)
}

func (w watched) Write(ctx context.Context, p string, r io.Reader, size, mtime int64) error {
	return w.note(w.FS.Write(ctx, p, r, size, mtime))
}

func (w watched) Mkdir(ctx context.Context, p string) error { return w.note(w.FS.Mkdir(ctx, p)) }

func (w watched) Rename(ctx context.Context, from, to string) error {
	return w.note(w.FS.Rename(ctx, from, to))
}

func (w watched) Remove(ctx context.Context, p string) error { return w.note(w.FS.Remove(ctx, p)) }

// Close is up to the manager.
func (w watched) Close() error { return nil }
