// Package tenant manages leases on per-family SQLite databases.
package tenant

import (
	"container/list"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"

	"github.com/jduncan-rva/onshelf/internal/db"
)

var (
	ErrClosed        = errors.New("tenant pool is closed")
	ErrFull          = errors.New("all tenant pool handles are in use")
	ErrOutstanding   = errors.New("tenant pool has outstanding leases")
	ErrInvalidFamily = errors.New("invalid family ID")

	familyID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// Pool caches at most capacity family handles. Its storage tree must not be
// modified concurrently by another process.
type Pool struct {
	mu       sync.Mutex
	root     string
	capacity int
	closed   bool
	handles  map[string]*handle
	idle     list.List // oldest idle handle first
}

type handle struct {
	id     string
	db     *sql.DB
	covers string
	refs   int
	idle   *list.Element
}

// Lease keeps DB open until Release. Do not use DB after Release.
type Lease struct {
	DB        *sql.DB
	CoversDir string
	release   func() error
}

// Release relinquishes the lease. It is safe to call more than once.
func (l *Lease) Release() error { return l.release() }

// NewPool creates the families root if needed. dataDir must be non-empty.
func NewPool(dataDir string, capacity int) (*Pool, error) {
	if dataDir == "" || capacity < 1 {
		return nil, fmt.Errorf("tenant pool requires a data directory and positive capacity")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("create tenant data directory: %w", err)
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, fmt.Errorf("locate tenant data directory: %w", err)
	}
	base, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve tenant data directory: %w", err)
	}
	root := filepath.Join(base, "families")
	if err := ensureDir(root); err != nil {
		return nil, err
	}
	return &Pool{root: root, capacity: capacity, handles: make(map[string]*handle)}, nil
}

// Acquire returns ErrFull when capacity is reached and no handle is idle.
func (p *Pool) Acquire(id string) (*Lease, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, ErrClosed
	}
	if !familyID.MatchString(id) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidFamily, id)
	}
	h := p.handles[id]
	if h == nil {
		var err error
		h, err = p.open(id)
		if err != nil {
			return nil, fmt.Errorf("open family %q: %w", id, err)
		}
		p.handles[id] = h
	}
	if h.idle != nil {
		p.idle.Remove(h.idle)
		h.idle = nil
	}
	h.refs++
	return &Lease{DB: h.db, CoversDir: h.covers, release: sync.OnceValue(func() error {
		return p.release(h)
	})}, nil
}

func (p *Pool) open(id string) (*handle, error) {
	if len(p.handles) == p.capacity {
		oldest := p.idle.Front()
		if oldest == nil {
			return nil, ErrFull
		}
		if err := p.remove(oldest.Value.(*handle)); err != nil {
			return nil, err
		}
	}
	dir := filepath.Join(p.root, id)
	covers := filepath.Join(dir, "covers")
	for _, path := range []string{p.root, dir, covers} {
		if err := ensureDir(path); err != nil {
			return nil, err
		}
	}
	path := filepath.Join(dir, "onshelf.db")
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := checkPath(path+suffix, false); err != nil {
			return nil, err
		}
	}
	conn, err := db.Open(path)
	if err != nil {
		return nil, err
	}
	return &handle{id: id, db: conn, covers: covers}, nil
}

// Reject symlinks rather than allowing aliases between family directories.
func checkPath(path string, directory bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %q: %w", path, err)
	}
	if (directory && !info.IsDir()) || (!directory && !info.Mode().IsRegular()) {
		return fmt.Errorf("unexpected file type at %q: %s", path, info.Mode())
	}
	return nil
}

func ensureDir(path string) error {
	if err := checkPath(path, true); err != nil {
		return err
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create directory %q: %w", path, err)
	}
	return nil
}

func (p *Pool) release(h *handle) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	h.refs--
	if h.refs > 0 {
		return nil
	}
	if p.closed {
		return p.remove(h)
	}
	h.idle = p.idle.PushBack(h)
	return nil
}

func (p *Pool) remove(h *handle) error {
	delete(p.handles, h.id)
	if h.idle != nil {
		p.idle.Remove(h.idle)
	}
	if err := h.db.Close(); err != nil {
		return fmt.Errorf("close family %q: %w", h.id, err)
	}
	return nil
}

// Close rejects new acquires and closes idle handles. Outstanding leases
// remain usable and close their handles when the final lease is released.
func (p *Pool) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	var errs []error
	outstanding := 0
	for _, h := range p.handles {
		if h.refs != 0 {
			outstanding += h.refs
		} else if err := p.remove(h); err != nil {
			errs = append(errs, err)
		}
	}
	if outstanding != 0 {
		errs = append(errs, fmt.Errorf("%w: %d", ErrOutstanding, outstanding))
	}
	return errors.Join(errs...)
}
