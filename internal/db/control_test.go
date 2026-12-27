package db

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
)

func TestControlPersistence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "control.db")
	c, err := OpenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := c.CreateFamily(ctx, "House", "active")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.UpdateFamily(ctx, f.ID, "Home", "suspended"); err != nil {
		t.Fatal(err)
	}
	if err := c.RegisterEmail(ctx, " User@Example.COM ", f.ID, "user"); err != nil {
		t.Fatal(err)
	}
	if err := c.RegisterSSO(ctx, "issuer", "subject", f.ID, "user"); err != nil {
		t.Fatal(err)
	}
	if err := c.SetInstanceAdmin(ctx, f.ID, "user", true); err != nil {
		t.Fatal(err)
	}
	state := ControlOpenWarnings{Enabled: true, ActiveDir: "releases/a", InstalledVersion: "v1", SchemaVersion: "s", TaxonomyVersion: "t", GeneratedAt: "date", ContributeURL: "url", SQLiteSHA256: "a", TaxonomySHA256: "b", NoticeSHA256: "c", CountsJSON: "{}", LastError: "error", LastCheckedAt: 1, LastSyncedAt: 2, UpdatedAt: 3}
	if err := c.SetOpenWarnings(ctx, state); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c, err = OpenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	got, err := c.Family(ctx, f.ID)
	if err != nil || got.Name != "Home" || got.Status != "suspended" || got.CreatedAt != f.CreatedAt || got.UpdatedAt < f.UpdatedAt {
		t.Fatalf("family: %+v %v", got, err)
	}
	if err := c.RegisterEmail(ctx, "user@example.com", f.ID, "other"); err == nil {
		t.Fatal("duplicate email accepted")
	}
	if err := c.RegisterSSO(ctx, "issuer", "subject", f.ID, "other"); err == nil {
		t.Fatal("duplicate SSO accepted")
	}
	for _, lookup := range []func() (ControlRoute, error){func() (ControlRoute, error) { return c.LookupEmail(ctx, " USER@example.com ") }, func() (ControlRoute, error) { return c.LookupSSO(ctx, "issuer", "subject") }} {
		r, err := lookup()
		if err != nil || r != (ControlRoute{f.ID, "user"}) {
			t.Fatalf("route: %+v %v", r, err)
		}
	}
	if _, err := c.LookupSSO(ctx, "Issuer", "subject"); err == nil {
		t.Fatal("issuer unexpectedly normalized")
	}
	admin, err := c.IsInstanceAdmin(ctx, f.ID, "user")
	if err != nil || !admin {
		t.Fatalf("admin: %v %v", admin, err)
	}
	actual, err := c.OpenWarnings(ctx)
	if err != nil || actual != state {
		t.Fatalf("state: %+v %v", actual, err)
	}
	var n int
	if err := c.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'schema_migrations'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("household schema: %d %v", n, err)
	}
}

func TestControlCompetingRegistrations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "control.db")
	a, err := OpenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	b, err := OpenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	f, err := a.CreateFamily(ctx, "house", "active")
	if err != nil {
		t.Fatal(err)
	}
	for _, sso := range []bool{false, true} {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, c := range []*Control{a, b} {
			wg.Add(1)
			go func(i int, c *Control) {
				defer wg.Done()
				if sso {
					errs[i] = c.RegisterSSO(ctx, "i", "s", f.ID, string(rune('a'+i)))
				} else {
					errs[i] = c.RegisterEmail(ctx, " X@EXAMPLE.COM ", f.ID, string(rune('a'+i)))
				}
			}(i, c)
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("registration errors: %v", errs)
		}
		var route ControlRoute
		if sso {
			route, err = a.LookupSSO(ctx, "i", "s")
		} else {
			route, err = a.LookupEmail(ctx, "x@example.com")
		}
		winner := "a"
		if errs[1] == nil {
			winner = "b"
		}
		if err != nil || route != (ControlRoute{f.ID, winner}) {
			t.Fatalf("winner: %+v %v", route, err)
		}
	}
}
