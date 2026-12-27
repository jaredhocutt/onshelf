package metadata

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"

	"github.com/jduncan-rva/onshelf/internal/db"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jduncan-rva/onshelf/internal/library"
)

func TestRunOnceWithoutStart(t *testing.T) {
	t.Parallel()
	e, store, user, _ := enricherFixture(t, map[string]string{"/search.json": `{"docs":[]}`})
	work, err := store.CreateWork(context.Background(), user, library.CreateWorkInput{Title: "A book"})
	if err != nil {
		t.Fatal(err)
	}
	e.RunOnce(context.Background())
	got, err := store.GetWork(context.Background(), user, work.ID)
	if err != nil || got.EnrichmentStatus != "complete" {
		t.Fatalf("work: %+v, error: %v", got, err)
	}
}

func TestRunOnceCancelsWorkLookup(t *testing.T) {
	t.Parallel()
	e, store, user, _ := enricherFixture(t, map[string]string{"/search.json": `{"docs":[]}`})
	work, err := store.CreateWork(context.Background(), user, library.CreateWorkInput{Title: "Slow"})
	if err != nil {
		t.Fatal(err)
	}
	var assetHits atomic.Int32
	next := e.resolver.coverClient.Transport
	e.resolver.coverClient.Transport = coverTestTransport(func(r *http.Request) (*http.Response, error) { assetHits.Add(1); return next.RoundTrip(r) })
	started := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	e.resolver.cfg.OpenLibraryBase = srv.URL
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.RunOnce(ctx) }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("lookup did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("RunOnce did not return")
	}
	if assetHits.Load() != 0 {
		t.Fatal("asset download started after cancellation")
	}
	got, err := store.GetWork(context.Background(), user, work.ID)
	if err != nil || got.EnrichmentStatus != "pending" || got.EnrichmentError != "" {
		t.Fatalf("work: %+v, error: %v", got, err)
	}
}

func TestRunOnceAllPhases(t *testing.T) {
	t.Parallel()
	e, store, user, _ := enricherFixture(t, map[string]string{
		"/search.json":         `{"docs":[]}`,
		"/search/authors.json": `{"docs":[{"key":"/authors/OL1A","name":"A Writer"}]}`,
		"/authors/OL1A.json":   `{"name":"A Writer","bio":"A biography","photos":[5]}`,
	})
	e.resolver.cfg.WikipediaBase = e.resolver.cfg.OpenLibraryBase
	e.resolver.cfg.WikidataBase = e.resolver.cfg.OpenLibraryBase
	pos := 1.0
	w, err := store.CreateWork(context.Background(), user, library.CreateWorkInput{Title: "A book", Authors: []string{"A Writer"}, SeriesName: "A series", SeriesPosition: &pos})
	if err != nil {
		t.Fatal(err)
	}
	e.RunOnce(context.Background())
	conn := openEnrichmentTestDB(t, e)
	var workStatus, authorStatus, seriesStatus string
	if err := conn.QueryRow(`SELECT enrichment_status FROM works WHERE id=?`, w.ID).Scan(&workStatus); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(`SELECT enrichment_status FROM authors WHERE name='A Writer'`).Scan(&authorStatus); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(`SELECT bibliography_status FROM series WHERE id=?`, w.Series[0].ID).Scan(&seriesStatus); err != nil {
		t.Fatal(err)
	}
	if workStatus != "complete" || authorStatus != "complete" || seriesStatus != "empty" {
		t.Fatalf("statuses: work=%s author=%s series=%s", workStatus, authorStatus, seriesStatus)
	}
}

func openEnrichmentTestDB(t *testing.T, e *Enricher) *sql.DB {
	t.Helper()
	conn, err := db.Open(filepath.Join(filepath.Dir(e.resolver.cfg.CoversDir), "onshelf.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestRunOnceCancelsLaterPhases(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"author", "series"} {
		t.Run(phase, func(t *testing.T) {
			e, store, user, _ := enricherFixture(t, nil)
			pos := 1.0
			_, err := store.CreateWork(context.Background(), user, library.CreateWorkInput{Title: "A book", Authors: []string{"A Writer"}, SeriesName: "A series", SeriesPosition: &pos})
			if err != nil {
				t.Fatal(err)
			}
			conn := openEnrichmentTestDB(t, e)
			if _, err := conn.Exec(`UPDATE works SET enrichment_status='complete'`); err != nil {
				t.Fatal(err)
			}
			if phase == "series" {
				if _, err := conn.Exec(`UPDATE authors SET enrichment_status='complete'`); err != nil {
					t.Fatal(err)
				}
			}
			var assetHits atomic.Int32
			next := e.resolver.coverClient.Transport
			e.resolver.coverClient.Transport = coverTestTransport(func(r *http.Request) (*http.Response, error) { assetHits.Add(1); return next.RoundTrip(r) })
			started := make(chan struct{})
			release := make(chan struct{})
			var once sync.Once
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				once.Do(func() { close(started) })
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}))
			t.Cleanup(srv.Close)
			defer close(release)
			if phase == "author" {
				e.resolver.cfg.OpenLibraryBase = srv.URL
			} else {
				e.resolver.cfg.HardcoverURL = srv.URL
				e.resolver.cfg.HardcoverToken = "test"
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); e.RunOnce(ctx) }()
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				cancel()
				t.Fatal("lookup did not start")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("RunOnce did not return")
			}
			if assetHits.Load() != 0 {
				t.Fatal("asset download started after cancellation")
			}
			var status, message string
			query := `SELECT enrichment_status, enrichment_error FROM authors LIMIT 1`
			if phase == "series" {
				query = `SELECT bibliography_status, bibliography_error FROM series LIMIT 1`
			}
			if err := conn.QueryRow(query).Scan(&status, &message); err != nil {
				t.Fatal(err)
			}
			if status != "pending" || message != "" {
				t.Fatalf("status=%q error=%q", status, message)
			}
			entries, err := os.ReadDir(e.resolver.cfg.CoversDir)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("unexpected assets: %v", entries)
			}
		})
	}
}

func TestRunOnceReclaimsCanceledAssets(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		kind   string
		during bool
	}{{"cover", false}, {"photo", false}, {"cover", true}, {"photo", true}} {
		kind := scenario.kind
		t.Run(fmt.Sprintf("%s/during=%t", kind, scenario.during), func(t *testing.T) {
			routes := map[string]string{
				"/isbn/9780441172719.json": `{"title":"Dune","covers":[7]}`,
				"/search/authors.json":     `{"docs":[{"key":"/authors/OL1A","name":"A Writer"}]}`,
				"/authors/OL1A.json":       `{"name":"A Writer","bio":"A biography","photos":[5]}`,
			}
			e, store, user, _ := enricherFixture(t, routes)
			e.resolver.cfg.WikipediaBase = e.resolver.cfg.OpenLibraryBase
			e.resolver.cfg.WikidataBase = e.resolver.cfg.OpenLibraryBase
			input := library.CreateWorkInput{Title: "Dune", ISBN: "9780441172719"}
			if kind == "photo" {
				input = library.CreateWorkInput{Title: "Dune", Authors: []string{"A Writer"}}
			}
			w, err := store.CreateWork(context.Background(), user, input)
			if err != nil {
				t.Fatal(err)
			}
			conn := openEnrichmentTestDB(t, e)
			if kind == "photo" {
				if _, err := conn.Exec(`UPDATE works SET enrichment_status='complete'`); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var written bool
			next := e.resolver.coverClient.Transport
			e.resolver.coverClient.Transport = coverTestTransport(func(req *http.Request) (*http.Response, error) {
				resp, err := next.RoundTrip(req)
				if err != nil {
					return nil, err
				}
				if scenario.during {
					resp.Body = &cancelReadBody{ReadCloser: resp.Body, cancel: cancel}
					return resp, nil
				}
				resp.Body = &closeHookBody{ReadCloser: resp.Body, onClose: func() {
					entries, _ := os.ReadDir(e.resolver.cfg.CoversDir)
					written = len(entries) > 0
					cancel()
				}}
				return resp, nil
			})
			e.RunOnce(ctx)
			if !scenario.during && !written {
				t.Fatal("asset was not written before cancellation")
			}
			entries, err := os.ReadDir(e.resolver.cfg.CoversDir)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Fatalf("orphan assets: %v", entries)
			}
			var status, message string
			query := `SELECT enrichment_status,enrichment_error FROM works WHERE id=?`
			args := []any{w.ID}
			if kind == "photo" {
				query = `SELECT enrichment_status,enrichment_error FROM authors LIMIT 1`
				args = nil
			}
			if err := conn.QueryRow(query, args...).Scan(&status, &message); err != nil {
				t.Fatal(err)
			}
			if status != "pending" || message != "" {
				t.Fatalf("status=%q error=%q", status, message)
			}
		})
	}
}

type cancelReadBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelReadBody) Read(p []byte) (int, error) { b.cancel(); return 0, context.Canceled }
