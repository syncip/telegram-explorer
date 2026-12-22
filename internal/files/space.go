package files

import "errors"

// reserve is the space that stays free for the database and running transfers.
const reserve = 256 << 20

// ErrFull is returned when the server has no room for incoming data.
var ErrFull = errors.New("auf dem Server ist nicht genug Speicherplatz frei")

// freeSpace is replaced in tests.
var freeSpace = diskFree

// FreeSpace returns the free bytes on the data disk, or -1 when unknown.
func (e *Engine) FreeSpace() int64 {
	free, err := freeSpace(e.Dir)
	if err != nil {
		return -1
	}
	return free
}

// CheckSpace fails when size more bytes would not fit on the data disk.
func (e *Engine) CheckSpace(size int64) error {
	if free := e.FreeSpace(); free >= 0 && free-reserve < size {
		return ErrFull
	}
	return nil
}
