package metadata

import (
	"context"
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
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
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
	got, err := store.GetWork(context.Background(), user, work.ID)
	if err != nil || got.EnrichmentStatus != "pending" || got.EnrichmentError != "" {
		t.Fatalf("work: %+v, error: %v", got, err)
	}
}
