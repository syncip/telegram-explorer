package remote

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"telegram-explorer/internal/store"
)

const (
	// workers is how many transfers run at the same time. FTP servers accept
	// few connections, so transfers with one get fewer.
	workers    = 4
	ftpWorkers = 2
	// parallel is how many files of one folder are copied at the same time.
	parallel    = 3
	maxAttempts = 12
	// backlog limits how much waits on the disk for its upload to Telegram,
	// while a large folder is copied there.
	backlog     = 10 << 30
	backlogWait = 5 * time.Second

	stagePrefix = "stage:"
)

// ErrRejected marks a failure that another attempt would not solve.
var ErrRejected = errors.New("")

func rejected(err error) error { return fmt.Errorf("%w%w", err, ErrRejected) }

type running struct {
	cancel      context.CancelFunc
	sent, total atomic.Int64
	ftp         bool
}

type queue struct {
	qmu  sync.Mutex
	run  map[int64]*running
	wake chan struct{}
}

func (q *queue) init() { q.run, q.wake = map[int64]*running{}, make(chan struct{}, 1) }

// Wake makes the queue look for work now.
func (q *queue) Wake() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (m *Manager) busy() bool {
	m.qmu.Lock()
	n := len(m.run)
	m.qmu.Unlock()
	if n > 0 {
		return true
	}
	list, err := m.Engine.Store.Transfers()
	return err != nil || slices.ContainsFunc(list, func(t *store.Transfer) bool { return t.State == store.StatePending })
}

// TransferInfo is a transfer as clients see it.
type TransferInfo struct {
	*store.Transfer
	Upload bool  `json:"upload"`
	Sent   int64 `json:"sent"`
	Total  int64 `json:"total"`
	Active bool  `json:"active"`
}

// Transfers lists everything on its way between storages.
func (m *Manager) Transfers() ([]TransferInfo, error) {
	list, err := m.Engine.Store.Transfers()
	if err != nil {
		return nil, err
	}
	m.qmu.Lock()
	defer m.qmu.Unlock()
	out := make([]TransferInfo, len(list))
	for i, t := range list {
		info := TransferInfo{Transfer: t, Total: t.Size}
		if strings.HasPrefix(t.Src, stagePrefix) {
			info.Upload, t.Src = true, ""
		}
		if r := m.run[t.ID]; r != nil {
			info.Active, info.Sent = true, r.sent.Load()
			info.Total = max(info.Total, r.total.Load())
		}
		out[i] = info
	}
	return out, nil
}

// Start runs the queue until the context ends.
func (m *Manager) Start(ctx context.Context) {
	go func() {
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			m.dispatch(ctx)
			select {
			case <-ctx.Done():
				m.Close()
				return
			case <-m.wake:
			case <-tick.C:
			}
		}
	}()
}

func (m *Manager) dispatch(ctx context.Context) {
	if m.Engine.Vault() == nil {
		return
	}
	due, err := m.Engine.Store.DueTransfers(time.Now().Unix())
	if err != nil {
		return
	}
	for _, t := range due {
		ftp := m.touchesFTP(t)
		m.qmu.Lock()
		slow := 0
		for _, r := range m.run {
			if r.ftp {
				slow++
			}
		}
		if ctx.Err() != nil || len(m.run) >= workers {
			m.qmu.Unlock()
			return
		}
		if m.run[t.ID] != nil || ftp && slow >= ftpWorkers {
			m.qmu.Unlock()
			continue
		}
		tctx, cancel := context.WithCancel(ctx)
		r := &running{cancel: cancel, ftp: ftp}
		r.total.Store(t.Size)
		m.run[t.ID] = r
		m.qmu.Unlock()
		go func() {
			defer m.Wake()
			err := m.transfer(tctx, t, r)
			cancelled := tctx.Err() != nil
			cancel()
			m.settle(t, err, cancelled)
			m.qmu.Lock()
			delete(m.run, t.ID)
			m.qmu.Unlock()
		}()
	}
}

func (m *Manager) touchesFTP(t *store.Transfer) bool {
	for _, s := range []string{t.Src, t.Dst} {
		if ref, err := ParseRef(s); err == nil && ref.Remote != 0 {
			if info, err := m.Info(ref.Remote); err == nil && info.Kind == KindFTP {
				return true
			}
		}
	}
	return false
}

// settle records how an attempt ended.
func (m *Manager) settle(t *store.Transfer, err error, cancelled bool) {
	st := m.Engine.Store
	what := "kopiert"
	switch {
	case strings.HasPrefix(t.Src, stagePrefix):
		what = "hochgeladen"
	case t.Move:
		what = "verschoben"
	}
	var trust *TrustError
	switch {
	case err == nil:
		st.DeleteTransfer(t.ID)
		st.Log(store.LevelInfo, store.KindStorage, "„%s“ nach %s %s", t.Name, m.place(t.Dst), what)
	case cancelled: // removed by the user, or the server stops
	case errors.Is(err, ErrRejected), errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrExists), errors.Is(err, ErrPermission),
		errors.Is(err, ErrAuth), errors.As(err, &trust), errors.Is(err, os.ErrNotExist), t.Attempts >= maxAttempts:
		st.FailTransfer(t.ID, err.Error())
		st.Log(store.LevelError, store.KindStorage, "„%s“ wurde nicht nach %s %s: %v", t.Name, m.place(t.Dst), what, err)
		m.Engine.Notify("„%s“ konnte nicht nach %s %s werden: %v", t.Name, m.place(t.Dst), what, err)
	default:
		delay := min(time.Duration(1<<min(t.Attempts, 9))*10*time.Second, time.Hour)
		st.RetryTransfer(t.ID, time.Now().Add(delay).Unix(), err.Error())
		st.Log(store.LevelWarn, store.KindStorage, "„%s“ nach %s: %v, neuer Versuch in %s", t.Name, m.place(t.Dst), err, delay)
	}
}

// place names the storage a Ref is on.
func (m *Manager) place(ref string) string {
	r, err := ParseRef(ref)
	if err != nil || r.Remote == 0 {
		return "Telegram"
	}
	info, err := m.Info(r.Remote)
	if err != nil {
		return "Speicher"
	}
	return "„" + info.Name + "“"
}

// CancelTransfer stops a transfer and forgets it. What has arrived already
// stays.
func (m *Manager) CancelTransfer(id int64) error {
	t, err := m.Engine.Store.Transfer(id)
	if err != nil {
		return err
	}
	if err := m.Engine.Store.DeleteTransfer(id); err != nil {
		return err
	}
	m.qmu.Lock()
	r := m.run[id]
	m.qmu.Unlock()
	if r != nil {
		r.cancel()
	}
	if stage := m.stage(t); stage != "" {
		removeSoon(stage)
	}
	m.Wake()
	return nil
}

// removeSoon deletes a file that a stopping transfer may still have open, which
// Windows does not allow.
func removeSoon(p string) {
	if err := os.Remove(p); err == nil || errors.Is(err, os.ErrNotExist) {
		return
	}
	go func() {
		for range 20 {
			time.Sleep(500 * time.Millisecond)
			if err := os.Remove(p); err == nil || errors.Is(err, os.ErrNotExist) {
				return
			}
		}
	}()
}

// RetryTransfer tries a failed or waiting transfer again.
func (m *Manager) RetryTransfer(id int64) error {
	if err := m.Engine.Store.RestartTransfer(id); err != nil {
		return err
	}
	m.Wake()
	return nil
}

func (m *Manager) dropTransfers(remote int64) error {
	list, err := m.Engine.Store.Transfers()
	if err != nil {
		return err
	}
	for _, t := range list {
		src, _ := ParseRef(t.Src)
		dst, _ := ParseRef(t.Dst)
		if src.Remote == remote || dst.Remote == remote {
			if err := m.CancelTransfer(t.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
	}
	return nil
}

func (m *Manager) stage(t *store.Transfer) string {
	if name, ok := strings.CutPrefix(t.Src, stagePrefix); ok {
		return filepath.Join(m.Engine.Dir, filepath.Base(name))
	}
	return ""
}

// SendUpload queues a complete stage file for another storage. The file belongs
// to the queue afterwards.
func (m *Manager) SendUpload(stagePath string, dst Ref, name string, size, mtime int64, overwrite bool) (*store.Transfer, error) {
	t := &store.Transfer{Src: stagePrefix + filepath.Base(stagePath), Dst: dst.String(), Name: name, Size: size, MTime: mtime, Overwrite: overwrite}
	if err := m.Engine.Store.AddTransfer(t); err != nil {
		return nil, err
	}
	m.Wake()
	return t, nil
}

// Send queues copies of files and folders to a folder on any storage. With move
// the originals go once everything has arrived.
func (m *Manager) Send(ctx context.Context, srcs []Ref, dst Ref, move bool) ([]*store.Transfer, error) {
	taken, err := m.names(ctx, dst)
	if err != nil {
		return nil, err
	}
	if queued, err := m.Engine.Store.Transfers(); err == nil {
		for _, t := range queued {
			if t.Dst == dst.String() {
				taken[strings.ToLower(t.Name)] = true
			}
		}
	}
	var out []*store.Transfer
	for _, src := range srcs {
		t := &store.Transfer{Src: src.String(), Dst: dst.String(), Move: move}
		if src.Remote == 0 {
			n, err := m.Engine.Store.Get(src.Node)
			if err != nil {
				return nil, err
			}
			if n.ID == store.RootID || n.TrashedAt != 0 {
				return nil, rejected(errors.New("das lässt sich nicht kopieren"))
			}
			if dst.Remote == 0 {
				chain, err := m.Engine.Store.Path(dst.Node)
				if err != nil {
					return nil, err
				}
				if slices.ContainsFunc(chain, func(c *store.Node) bool { return c.ID == n.ID }) {
					return nil, store.ErrCycle
				}
			}
			t.Name, t.IsDir, t.Size, t.MTime = n.Name, n.IsDir, n.Size, n.MTime
		} else {
			if src.Path == "/" {
				return nil, rejected(errors.New("ein ganzer Speicher lässt sich nicht kopieren, bitte die Einträge darin auswählen"))
			}
			if src.Remote == dst.Remote && (dst.Path == src.Path || strings.HasPrefix(dst.Path, src.Path+"/")) {
				return nil, store.ErrCycle
			}
			f, err := m.FS(src.Remote)
			if err != nil {
				return nil, err
			}
			e, err := f.Stat(ctx, src.Path)
			if err != nil {
				return nil, err
			}
			t.Name, t.IsDir, t.Size, t.MTime = path.Base(src.Path), e.IsDir, e.Size, e.MTime
		}
		if dst.Remote == 0 {
			t.Name = telegramName(t.Name)
		}
		t.Name = store.NumberedName(t.Name, t.IsDir, func(n string) bool { return taken[strings.ToLower(n)] })
		taken[strings.ToLower(t.Name)] = true
		out = append(out, t)
	}
	for _, t := range out {
		if err := m.Engine.Store.AddTransfer(t); err != nil {
			return nil, err
		}
	}
	m.Wake()
	return out, nil
}

// names returns what a folder holds, in lower case because some servers do not
// tell upper and lower case apart.
func (m *Manager) names(ctx context.Context, dir Ref) (map[string]bool, error) {
	out := map[string]bool{}
	if dir.Remote == 0 {
		n, err := m.Engine.Store.Get(dir.Node)
		if err != nil {
			return nil, err
		}
		if !n.IsDir || !m.Engine.Store.Alive(n) {
			return nil, rejected(errors.New("Ziel ist kein Ordner"))
		}
		list, err := m.Engine.Store.List(dir.Node)
		for _, n := range list {
			out[strings.ToLower(n.Name)] = true
		}
		return out, err
	}
	f, err := m.FS(dir.Remote)
	if err != nil {
		return nil, err
	}
	list, err := f.List(ctx, dir.Path)
	for _, e := range list {
		out[strings.ToLower(e.Name)] = true
	}
	return out, err
}

// telegramName makes a name from a server valid for the Telegram storage.
func telegramName(name string) string { return strings.ReplaceAll(name, `\`, "_") }

// item is a file or folder of a transfer. rel is empty for the entry itself.
type item struct {
	rel   string
	isDir bool
	size  int64
	mtime int64
	node  *store.Node
}

type source interface {
	// items lists the entry and everything in it, folders before their content.
	items(ctx context.Context) ([]item, error)
	open(ctx context.Context, it item) (io.ReadCloser, error)
	remove(ctx context.Context) error
}

type target interface {
	mkdir(ctx context.Context, rel string) error
	// find returns the size of an existing file, or false.
	find(ctx context.Context, rel string) (item, bool, error)
	open(ctx context.Context, it item) (io.ReadCloser, error)
	put(ctx context.Context, it item, r io.Reader) error
}

func (m *Manager) transfer(ctx context.Context, t *store.Transfer, r *running) error {
	dst, err := ParseRef(t.Dst)
	if err != nil {
		return rejected(err)
	}
	var to target
	if dst.Remote == 0 {
		to = &nodeTarget{m: m, root: dst.Node, name: t.Name, dirs: map[string]int64{}}
	} else {
		f, err := m.FS(dst.Remote)
		if err != nil {
			return err
		}
		to = fsTarget{f, path.Join(dst.Path, t.Name)}
		defer m.Changed(dst.Remote)
	}
	var from source
	stage := m.stage(t)
	if stage != "" {
		from = stageSource{stage, t}
	} else {
		src, err := ParseRef(t.Src)
		if err != nil {
			return rejected(err)
		}
		if src.Remote == 0 {
			from = nodeSource{m, src.Node}
		} else {
			f, err := m.FS(src.Remote)
			if err != nil {
				return err
			}
			from = fsSource{f, src.Path}
			if t.Move {
				defer m.Changed(src.Remote)
			}
		}
	}

	list, err := from.items(ctx)
	if err != nil {
		return err
	}
	var total int64
	for _, it := range list {
		total += it.size
	}
	r.total.Store(total)
	// Folders first and in order, then the files side by side.
	for _, it := range list {
		if it.isDir {
			if err := to.mkdir(ctx, it.rel); err != nil {
				return named(it, err)
			}
		}
	}
	n := parallel
	if r.ftp {
		n = 1
	}
	group, gctx := newGroup(ctx, n)
	for _, it := range list {
		if it.isDir {
			continue
		}
		group.run(func() error { return named(it, m.copyFile(gctx, from, to, it, t.Overwrite, r)) })
	}
	if err := group.wait(); err != nil {
		return err
	}
	if stage != "" {
		removeSoon(stage)
		return nil
	}
	if !t.Move {
		return nil
	}
	// Whatever was added or changed meanwhile has not been copied, so the
	// original may only go if it still looks the same.
	now, err := from.items(ctx)
	if err != nil {
		return err
	}
	if !sameItems(list, now) {
		return rejected(errors.New("das Original hat sich beim Verschieben geändert und bleibt deshalb erhalten, die Kopie ist vollständig"))
	}
	return from.remove(ctx)
}

func named(it item, err error) error {
	if err == nil || it.rel == "" {
		return err
	}
	return fmt.Errorf("%s: %w", it.rel, err)
}

func sameItems(a, b []item) bool {
	if len(a) != len(b) {
		return false
	}
	known := make(map[string]item, len(a))
	for _, it := range a {
		known[it.rel] = it
	}
	for _, it := range b {
		old, ok := known[it.rel]
		if !ok || old.isDir != it.isDir || old.size != it.size || !it.isDir && old.mtime != it.mtime {
			return false
		}
	}
	return true
}

type counter struct {
	r    io.Reader
	sent *atomic.Int64
	n    int64
}

func (c *counter) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.n += int64(n)
	c.sent.Add(int64(n))
	return n, err
}

func (m *Manager) copyFile(ctx context.Context, from source, to target, it item, overwrite bool, r *running) error {
	if !overwrite {
		old, ok, err := to.find(ctx, it.rel)
		if err != nil {
			return err
		}
		if ok {
			// An earlier attempt got this far, or somebody else took the name.
			same, err := identical(ctx, from, to, it, old)
			if err != nil {
				return err
			}
			if !same {
				return store.ErrExists
			}
			r.sent.Add(it.size)
			return nil
		}
	}
	src, err := from.open(ctx, it)
	if err != nil {
		return err
	}
	defer src.Close()
	c := &counter{r: src, sent: &r.sent}
	if err := to.put(ctx, it, c); err != nil {
		r.sent.Add(-c.n)
		return err
	}
	return nil
}

func identical(ctx context.Context, from source, to target, it, old item) (bool, error) {
	if old.isDir || old.size != it.size {
		return false, nil
	}
	if it.mtime != 0 && near(old.mtime, it.mtime) {
		return true, nil
	}
	a, err := from.open(ctx, it)
	if err != nil {
		return false, err
	}
	defer a.Close()
	b, err := to.open(ctx, old)
	if err != nil {
		return false, err
	}
	defer b.Close()
	x, y := make([]byte, 256<<10), make([]byte, 256<<10)
	for {
		n, errA := io.ReadFull(a, x)
		k, errB := io.ReadFull(b, y)
		if !bytes.Equal(x[:n], y[:k]) {
			return false, nil
		}
		for _, err := range []error{errA, errB} {
			if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
				return false, err
			}
		}
		if errA != nil || errB != nil {
			return errA != nil && errB != nil, nil
		}
	}
}

// group runs functions side by side and stops with the first error.
type group struct {
	wg     sync.WaitGroup
	slots  chan struct{}
	cancel context.CancelFunc
	once   sync.Once
	ctx    context.Context
	err    error
}

func newGroup(ctx context.Context, n int) (*group, context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	return &group{slots: make(chan struct{}, n), cancel: cancel, ctx: ctx}, ctx
}

func (g *group) fail(err error) { g.once.Do(func() { g.err = err; g.cancel() }) }

func (g *group) run(fn func() error) {
	select {
	case g.slots <- struct{}{}:
	case <-g.ctx.Done():
		g.fail(g.ctx.Err())
		return
	}
	g.wg.Go(func() {
		defer func() { <-g.slots }()
		if err := fn(); err != nil {
			g.fail(err)
		}
	})
}

func (g *group) wait() error {
	g.wg.Wait()
	g.cancel()
	return g.err
}
