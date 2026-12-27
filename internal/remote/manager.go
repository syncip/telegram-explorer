package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"telegram-explorer/internal/files"
	"telegram-explorer/internal/store"
)

const sealPurpose = "remote"

// Ref names a file or folder anywhere: "12" is a node of the Telegram storage,
// "r3:/films/a.mkv" a path on the storage with the id 3.
type Ref struct {
	Node   int64
	Remote int64
	Path   string
}

func (r Ref) String() string {
	if r.Remote != 0 {
		return fmt.Sprintf("r%d:%s", r.Remote, r.Path)
	}
	return strconv.FormatInt(r.Node, 10)
}

// ParseRef reads a Ref from a client.
func ParseRef(s string) (Ref, error) {
	bad := errors.New("ungültige Angabe")
	rest, ok := strings.CutPrefix(s, "r")
	if !ok {
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil || id < 1 {
			return Ref{}, bad
		}
		return Ref{Node: id}, nil
	}
	num, p, ok := strings.Cut(rest, ":")
	id, err := strconv.ParseInt(num, 10, 64)
	if !ok || err != nil || id < 1 {
		return Ref{}, bad
	}
	p, err = Clean(p)
	return Ref{Remote: id, Path: p}, err
}

// Info is a storage as clients see it, without any secret.
type Info struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Host    string `json:"host,omitempty"`
	Port    int    `json:"port,omitempty"`
	URL     string `json:"url,omitempty"`
	User    string `json:"user,omitempty"`
	Path    string `json:"path,omitempty"`
	TLS     string `json:"tls,omitempty"`
	Trust   string `json:"trust,omitempty"`
	HasPass bool   `json:"hasPassword"`
	HasKey  bool   `json:"hasKey"`
	// Error is why the last attempt to reach it failed.
	Error string `json:"error,omitempty"`
	// Version grows with every change made here.
	Version int64 `json:"v"`
}

type mount struct {
	info    Info
	fs      FS
	version atomic.Int64
	failure atomic.Value // string
}

// Manager keeps the connections to all storages.
type Manager struct {
	Engine *files.Engine

	mu     sync.Mutex
	mounts map[int64]*mount
	loaded bool

	queue
}

// New creates a manager.
func New(e *files.Engine) *Manager {
	m := &Manager{Engine: e, mounts: map[int64]*mount{}}
	m.queue.init()
	e.Busy = m.busy
	return m
}

func (m *Manager) open(sealed []byte) (Config, error) {
	var c Config
	v := m.Engine.Vault()
	if v == nil {
		return c, files.ErrLocked
	}
	raw, err := v.Open(sealPurpose, sealed)
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(raw, &c)
}

func (m *Manager) seal(c Config) ([]byte, error) {
	v := m.Engine.Vault()
	if v == nil {
		return nil, files.ErrLocked
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	return v.Seal(sealPurpose, raw)
}

func describe(r *store.Remote, c Config) Info {
	return Info{ID: r.ID, Name: r.Name, Kind: r.Kind, Host: c.Host, Port: c.Port, URL: c.URL, User: c.User, Path: c.Path, TLS: c.TLS, Trust: c.Trust,
		HasPass: c.Password != "", HasKey: c.Key != ""}
}

// load reads the storages once; m.mu must be held.
func (m *Manager) load() error {
	if m.loaded {
		return nil
	}
	list, err := m.Engine.Store.Remotes()
	if err != nil {
		return err
	}
	for _, r := range list {
		c, err := m.open(r.Config)
		if errors.Is(err, files.ErrLocked) {
			return err
		}
		m.mounts[r.ID] = newMount(r, c, err)
	}
	m.loaded = true
	return nil
}

func newMount(r *store.Remote, c Config, err error) *mount {
	mt := &mount{info: describe(r, c)}
	if err == nil {
		mt.fs, err = Dial(c)
	}
	if err != nil {
		mt.failure.Store(err.Error())
	}
	return mt
}

// List returns all storages in the order they were added.
func (m *Manager) List() ([]Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.load(); err != nil {
		return nil, err
	}
	out := make([]Info, 0, len(m.mounts))
	for _, mt := range m.mounts {
		out = append(out, mt.view())
	}
	sortInfos(out)
	return out, nil
}

func (mt *mount) view() Info {
	info := mt.info
	info.Version = mt.version.Load()
	info.Error, _ = mt.failure.Load().(string)
	return info
}

func (m *Manager) mount(id int64) (*mount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.load(); err != nil {
		return nil, err
	}
	mt := m.mounts[id]
	if mt == nil {
		return nil, fmt.Errorf("Speicher: %w", store.ErrNotFound)
	}
	return mt, nil
}

// Info returns one storage.
func (m *Manager) Info(id int64) (Info, error) {
	mt, err := m.mount(id)
	if err != nil {
		return Info{}, err
	}
	return mt.view(), nil
}

// FS returns the files of a storage.
func (m *Manager) FS(id int64) (FS, error) {
	mt, err := m.mount(id)
	if err != nil {
		return nil, err
	}
	if mt.fs == nil {
		return nil, errors.New(mt.view().Error)
	}
	return watched{mt.fs, mt}, nil
}

// Changed notes that something on a storage was changed.
func (m *Manager) Changed(id int64) {
	if mt, err := m.mount(id); err == nil {
		mt.version.Add(1)
	}
}

// Input is what a client sends to add or change a storage.
type Input struct {
	Config
	Name string `json:"name"`
}

func (in *Input) check() error {
	in.Name = strings.TrimSpace(in.Name)
	if err := in.Config.Validate(); err != nil {
		return err
	}
	if in.Name == "" {
		return errors.New("Name fehlt")
	}
	if len(in.Name) > 80 {
		return errors.New("Name ist zu lang")
	}
	return nil
}

// probe connects once, so that nobody saves a storage that does not work.
func probe(ctx context.Context, c Config) error {
	f, err := Dial(c)
	if err != nil {
		return err
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if _, err := f.List(ctx, "/"); err != nil {
		if errors.Is(err, store.ErrNotFound) && c.Path != "" {
			return fmt.Errorf("Der Ordner „%s“ existiert auf dem Server nicht", c.Path)
		}
		return offline(err)
	}
	return nil
}

// Add checks a new storage and stores it.
func (m *Manager) Add(ctx context.Context, in Input) (Info, error) {
	if err := in.check(); err != nil {
		return Info{}, err
	}
	if err := probe(ctx, in.Config); err != nil {
		return Info{}, err
	}
	sealed, err := m.seal(in.Config)
	if err != nil {
		return Info{}, err
	}
	r := &store.Remote{Name: in.Name, Kind: in.Kind, Config: sealed}
	if r.ID, err = m.Engine.Store.AddRemote(r); err != nil {
		return Info{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.load(); err != nil {
		return Info{}, err
	}
	mt := m.mounts[r.ID]
	if mt == nil {
		mt = newMount(r, in.Config, nil)
		m.mounts[r.ID] = mt
	}
	return mt.view(), nil
}

// Update changes a storage. Empty secrets keep the stored ones, but only while
// they go to the same server: nobody may send them elsewhere by changing the
// address.
func (m *Manager) Update(ctx context.Context, id int64, in Input) (Info, error) {
	r, err := m.Engine.Store.Remote(id)
	if err != nil {
		return Info{}, err
	}
	old, err := m.open(r.Config)
	if errors.Is(err, files.ErrLocked) {
		return Info{}, err
	}
	in.Kind = r.Kind
	if err := in.check(); err != nil {
		return Info{}, err
	}
	same := in.Host == old.Host && in.Port == old.Port && in.URL == old.URL && in.TLS == old.TLS && in.User == old.User
	if in.Password == "" && in.Key == "" {
		if !same && (old.Password != "" || old.Key != "") {
			return Info{}, errors.New("Server, Benutzer oder Verschlüsselung sind anders, bitte die Zugangsdaten neu eingeben")
		}
		in.Password, in.Key, in.KeyPassphrase = old.Password, old.Key, old.KeyPassphrase
	}
	if in.Trust == "" && in.Host == old.Host && in.Port == old.Port && in.URL == old.URL {
		in.Trust = old.Trust
	}
	if err := probe(ctx, in.Config); err != nil {
		return Info{}, err
	}
	if r.Config, err = m.seal(in.Config); err != nil {
		return Info{}, err
	}
	r.Name = in.Name
	if err := m.Engine.Store.UpdateRemote(r); err != nil {
		return Info{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.load(); err != nil {
		return Info{}, err
	}
	mt := newMount(r, in.Config, nil)
	if before := m.mounts[id]; before != nil {
		mt.version.Store(before.version.Load() + 1)
		if before.fs != nil {
			before.fs.Close()
		}
	}
	m.mounts[id] = mt
	return mt.view(), nil
}

// Delete disconnects a storage. Its files stay on the server.
func (m *Manager) Delete(id int64) error {
	if _, err := m.mount(id); err != nil {
		return err
	}
	if err := m.dropTransfers(id); err != nil {
		return err
	}
	if err := m.Engine.Store.DeleteRemote(id); err != nil {
		return err
	}
	m.mu.Lock()
	mt := m.mounts[id]
	delete(m.mounts, id)
	m.mu.Unlock()
	if mt != nil && mt.fs != nil {
		return mt.fs.Close()
	}
	return nil
}

// Close ends all connections.
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, mt := range m.mounts {
		if mt.fs != nil {
			mt.fs.Close()
		}
	}
	m.mounts, m.loaded = map[int64]*mount{}, false
}
