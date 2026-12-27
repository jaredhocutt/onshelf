package tenant

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func newTestPool(t *testing.T, dir string, capacity int) *Pool {
	t.Helper()
	p, err := NewPool(dir, capacity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	return p
}

func acquire(t *testing.T, p *Pool, id string) *Lease {
	t.Helper()
	l, err := p.Acquire(id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { release(t, l) })
	return l
}

func release(t *testing.T, l *Lease) {
	t.Helper()
	if err := l.Release(); err != nil {
		t.Error(err)
	}
}

func symlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func TestPoolRejectsInvalidIDs(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 1)
	for _, id := range []string{"", ".", "..", "../other", "/tmp", "a/b", `a\b`, "a%2fb", "å"} {
		if _, err := p.Acquire(id); !errors.Is(err, ErrInvalidFamily) {
			t.Errorf("Acquire(%q) = %v; want ErrInvalidFamily", id, err)
		}
	}
}

func TestPoolRejectsSymlinkEscapes(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"families", "families/family", "families/family/covers", "families/family/onshelf.db"} {
		t.Run(target, func(t *testing.T) {
			dir, outside := t.TempDir(), t.TempDir()
			path := filepath.Join(dir, target)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			symlink(t, outside, path)
			if target == "families" {
				if p, err := NewPool(dir, 1); err == nil {
					t.Cleanup(func() { _ = p.Close() })
					t.Fatal("accepted a symlink at families root")
				}
			} else {
				p := newTestPool(t, dir, 1)
				if l, err := p.Acquire("family"); err == nil {
					release(t, l)
					t.Fatal("accepted a symlink at", target)
				}
			}
			entries, err := os.ReadDir(outside)
			if err != nil || len(entries) != 0 {
				t.Fatalf("outside directory changed: %v, %v", entries, err)
			}
		})
	}
}

func TestPoolEvictsLeastRecentlyUsedIdleHandle(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newTestPool(t, dir, 3)
	active := acquire(t, p, "active")
	first := acquire(t, p, "first")
	second := acquire(t, p, "second")
	if _, err := p.Acquire("third"); !errors.Is(err, ErrFull) {
		t.Fatalf("Acquire at capacity: got %v, want ErrFull", err)
	}
	release(t, first)
	release(t, second)
	firstAgain := acquire(t, p, "first")
	if firstAgain.DB != first.DB {
		t.Fatal("did not reuse cached handle")
	}
	release(t, firstAgain)

	third := acquire(t, p, "third")
	if err := second.DB.Ping(); err == nil {
		t.Error("least recently used idle database is still open")
	}
	for _, l := range []*Lease{active, first, third} {
		if err := l.DB.Ping(); err != nil {
			t.Error(err)
		}
	}
	want := filepath.Join(dir, "families", "third")
	info, err := os.Stat(third.CoversDir)
	if third.CoversDir != filepath.Join(want, "covers") || err != nil || !info.IsDir() {
		t.Fatalf("covers directory = %q: %v", third.CoversDir, err)
	}
	if _, err := os.Stat(filepath.Join(want, "onshelf.db")); err != nil {
		t.Fatal(err)
	}
}

func TestPoolConcurrentLeases(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 2)
	shared := acquire(t, p, "shared")
	other := acquire(t, p, "other")
	if shared.DB == other.DB {
		t.Fatal("distinct families share a database handle")
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 6 {
		for id, want := range map[string]*sql.DB{"shared": shared.DB, "other": other.DB} {
			wg.Go(func() {
				<-start
				l, err := p.Acquire(id)
				if err != nil {
					t.Error(err)
					return
				}
				defer release(t, l)
				if l.DB != want {
					t.Errorf("family %s did not reuse its handle", id)
				}
				if err := l.DB.Ping(); err != nil {
					t.Error(err)
				}
			})
		}
	}
	close(start)
	wg.Wait()
}

func TestPoolCloseDrainsOutstandingLeases(t *testing.T) {
	t.Parallel()
	p := newTestPool(t, t.TempDir(), 2)
	first := acquire(t, p, "active")
	last := acquire(t, p, "active")
	idle := acquire(t, p, "idle")
	release(t, idle)
	if err := p.Close(); !errors.Is(err, ErrOutstanding) {
		t.Fatalf("Close = %v; want ErrOutstanding", err)
	}
	if _, err := p.Acquire("active"); !errors.Is(err, ErrClosed) {
		t.Fatalf("Acquire after Close = %v; want ErrClosed", err)
	}
	if err := idle.DB.Ping(); err == nil {
		t.Error("idle handle survived shutdown")
	}
	release(t, first)
	release(t, first)
	if err := last.DB.Ping(); err != nil {
		t.Fatalf("outstanding lease became unusable: %v", err)
	}
	release(t, last)
	if err := last.DB.Ping(); err == nil {
		t.Error("handle survived final release")
	}
}
