package files

import (
	"context"
	"io"
)

// NoBackend stands in for Telegram when the server only works with other
// storages.
type NoBackend struct{}

func (NoBackend) Ready() bool { return false }

func (NoBackend) Put(context.Context, string, string, io.Reader, int64, func(int64)) (int, error) {
	return 0, ErrNotReady
}

func (NoBackend) ReadPart(context.Context, int, int64) ([]byte, error) { return nil, ErrNotReady }

func (NoBackend) Sizes(context.Context, []int) (map[int]int64, error) { return nil, ErrNotReady }

func (NoBackend) Delete(context.Context, []int) error { return ErrNotReady }
