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
	state := ControlOpenWarnings{Enabled: false, ActiveDir: "releases/a", InstalledVersion: "v1", SchemaVersion: "s", TaxonomyVersion: "t", GeneratedAt: "date", ContributeURL: "url", SQLiteSHA256: "a", TaxonomySHA256: "b", NoticeSHA256: "c", CountsJSON: `{"warnings":42}`, LastError: "error", LastCheckedAt: 1, LastSyncedAt: 2, UpdatedAt: 3}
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
	other, err := c.CreateFamily(ctx, "Other", "active")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RegisterEmail(ctx, "user@example.com", other.ID, "other"); err == nil {
		t.Fatal("duplicate email accepted")
	}
	if err := c.RegisterSSO(ctx, "issuer", "subject", other.ID, "other"); err == nil {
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
	other, err := a.CreateFamily(ctx, "other", "active")
	if err != nil {
		t.Fatal(err)
	}
	families := []string{f.ID, other.ID}
	for _, sso := range []bool{false, true} {
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, c := range []*Control{a, b} {
			wg.Add(1)
			go func(i int, c *Control) {
				defer wg.Done()
				if sso {
					errs[i] = c.RegisterSSO(ctx, "i", "s", families[i], string(rune('a'+i)))
				} else {
					errs[i] = c.RegisterEmail(ctx, " X@EXAMPLE.COM ", families[i], string(rune('a'+i)))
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
		winnerFamily := f.ID
		if errs[1] == nil {
			winner = "b"
			winnerFamily = other.ID
		}
		if err != nil || route != (ControlRoute{winnerFamily, winner}) {
			t.Fatalf("winner: %+v %v", route, err)
		}
	}
}

func TestControlValidationAndHouseholdIndependence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := OpenControl(":memory:"); err == nil {
		t.Fatal("in-memory control accepted")
	}
	c, err := OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	household, err := Open(filepath.Join(dir, "household.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = household.Close() })
	f, err := c.CreateFamily(ctx, "House", "active")
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []struct{ id, role string }{{"admin", "admin"}, {"member", "member"}} {
		if _, err := household.Exec(`INSERT INTO users (id,email,display_name,password_hash,role,created_at,updated_at) VALUES (?, ?, ?, '', ?, 1, 1)`, u.id, u.id+"@example.com", u.id, u.role); err != nil {
			t.Fatal(err)
		}
	}
	checkAdmin := func(user string, want bool) {
		t.Helper()
		got, err := c.IsInstanceAdmin(ctx, f.ID, user)
		if err != nil || got != want {
			t.Fatalf("admin %s: %v, %v", user, got, err)
		}
	}
	checkAdmin("admin", false)
	checkAdmin("member", false)
	if err := c.SetInstanceAdmin(ctx, "missing", "member", true); err == nil {
		t.Fatal("unknown family accepted")
	}
	for i := 0; i < 2; i++ {
		if err := c.SetInstanceAdmin(ctx, f.ID, "member", true); err != nil {
			t.Fatal(err)
		}
	}
	checkAdmin("member", true)
	checkAdmin("admin", false)
	if err := c.SetInstanceAdmin(ctx, f.ID, "member", false); err != nil {
		t.Fatal(err)
	}
	checkAdmin("member", false)
	state := ControlOpenWarnings{Enabled: false, CountsJSON: `{"total":7}`, ActiveDir: "release"}
	if err := c.SetOpenWarnings(ctx, state); err != nil {
		t.Fatal(err)
	}
	var enabled bool
	var counts string
	if err := household.QueryRow(`SELECT enabled, counts_json FROM household_openwarnings_settings WHERE id=1`).Scan(&enabled, &counts); err != nil || !enabled || counts != "{}" {
		t.Fatalf("household state: %v %q %v", enabled, counts, err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c, err = OpenControl(filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.OpenWarnings(ctx)
	if err != nil || got != state {
		t.Fatalf("control state: %+v %v", got, err)
	}
	invalid := []func() error{
		func() error { _, err := c.CreateFamily(ctx, " ", "active"); return err },
		func() error { _, err := c.CreateFamily(ctx, "name", ""); return err },
		func() error { return c.UpdateFamily(ctx, f.ID, "name", " ") },
		func() error { return c.RegisterEmail(ctx, " \t", f.ID, "u") },
		func() error { return c.RegisterEmail(ctx, "a", f.ID, "") },
		func() error { return c.RegisterSSO(ctx, "", "subject", f.ID, "u") },
		func() error { return c.RegisterSSO(ctx, "issuer", "", f.ID, "u") },
		func() error { return c.RegisterSSO(ctx, "issuer", "subject", f.ID, "") },
		func() error { return c.SetInstanceAdmin(ctx, f.ID, "", true) },
		func() error { return c.SetInstanceAdmin(ctx, f.ID, "", false) },
	}
	for i, fn := range invalid {
		if err := fn(); err == nil {
			t.Errorf("invalid input %d accepted", i)
		}
	}
}
