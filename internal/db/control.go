package db

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed control_schema.sql
var controlSchema string

// OpenControl opens the instance registry without applying household migrations.
func OpenControl(path string) (*Control, error) {
	if path == ":memory:" {
		return nil, fmt.Errorf("open control: in-memory databases are not supported")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, fmt.Errorf("create control directory: %w", err)
	}
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		return nil, fmt.Errorf("open control: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(controlSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize control: %w", err)
	}
	return &Control{db}, nil
}

type Control struct{ db *sql.DB }

func (c *Control) Close() error { return c.db.Close() }

type Family struct {
	ID, Name, Status     string
	CreatedAt, UpdatedAt int64
}

func (c *Control) CreateFamily(ctx context.Context, name, status string) (Family, error) {
	now := time.Now().UnixMilli()
	f := Family{NewID(), name, status, now, now}
	_, err := c.db.ExecContext(ctx, `INSERT INTO families VALUES (?, ?, ?, ?, ?)`, f.ID, f.Name, f.Status, f.CreatedAt, f.UpdatedAt)
	if err != nil {
		return Family{}, fmt.Errorf("create family: %w", err)
	}
	return f, nil
}
func (c *Control) Family(ctx context.Context, id string) (Family, error) {
	var f Family
	err := c.db.QueryRowContext(ctx, `SELECT id, name, status, created_at, updated_at FROM families WHERE id = ?`, id).Scan(&f.ID, &f.Name, &f.Status, &f.CreatedAt, &f.UpdatedAt)
	if err != nil {
		return Family{}, fmt.Errorf("lookup family: %w", err)
	}
	return f, nil
}
func (c *Control) UpdateFamily(ctx context.Context, id, name, status string) error {
	res, err := c.db.ExecContext(ctx, `UPDATE families SET name = ?, status = ?, updated_at = ? WHERE id = ?`, name, status, time.Now().UnixMilli(), id)
	if err != nil {
		return fmt.Errorf("update family: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

type ControlRoute struct{ FamilyID, UserID string }

func (c *Control) RegisterEmail(ctx context.Context, email, familyID, userID string) error {
	_, err := c.db.ExecContext(ctx, `INSERT INTO email_routes VALUES (?, ?, ?)`, strings.ToLower(strings.TrimSpace(email)), familyID, userID)
	if err != nil {
		return fmt.Errorf("register email: %w", err)
	}
	return nil
}
func (c *Control) LookupEmail(ctx context.Context, email string) (ControlRoute, error) {
	var r ControlRoute
	err := c.db.QueryRowContext(ctx, `SELECT family_id, user_id FROM email_routes WHERE email = ?`, strings.ToLower(strings.TrimSpace(email))).Scan(&r.FamilyID, &r.UserID)
	if err != nil {
		return r, fmt.Errorf("lookup email: %w", err)
	}
	return r, nil
}
func (c *Control) RegisterSSO(ctx context.Context, issuer, subject, familyID, userID string) error {
	_, err := c.db.ExecContext(ctx, `INSERT INTO sso_routes VALUES (?, ?, ?, ?)`, issuer, subject, familyID, userID)
	if err != nil {
		return fmt.Errorf("register SSO: %w", err)
	}
	return nil
}
func (c *Control) LookupSSO(ctx context.Context, issuer, subject string) (ControlRoute, error) {
	var r ControlRoute
	err := c.db.QueryRowContext(ctx, `SELECT family_id, user_id FROM sso_routes WHERE issuer = ? AND subject = ?`, issuer, subject).Scan(&r.FamilyID, &r.UserID)
	if err != nil {
		return r, fmt.Errorf("lookup SSO: %w", err)
	}
	return r, nil
}
func (c *Control) SetInstanceAdmin(ctx context.Context, familyID, userID string, granted bool) error {
	var err error
	if granted {
		_, err = c.db.ExecContext(ctx, `INSERT OR IGNORE INTO instance_admins VALUES (?, ?)`, familyID, userID)
	} else {
		_, err = c.db.ExecContext(ctx, `DELETE FROM instance_admins WHERE family_id = ? AND user_id = ?`, familyID, userID)
	}
	if err != nil {
		return fmt.Errorf("set instance admin: %w", err)
	}
	return nil
}
func (c *Control) IsInstanceAdmin(ctx context.Context, familyID, userID string) (bool, error) {
	var exists bool
	err := c.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM instance_admins WHERE family_id = ? AND user_id = ?)`, familyID, userID).Scan(&exists)
	return exists, err
}

type ControlOpenWarnings struct {
	Enabled                                                                                 bool
	ActiveDir, InstalledVersion, SchemaVersion, TaxonomyVersion, GeneratedAt, ContributeURL string
	SQLiteSHA256, TaxonomySHA256, NoticeSHA256, CountsJSON, LastError                       string
	LastCheckedAt, LastSyncedAt, UpdatedAt                                                  int64
}

func (c *Control) OpenWarnings(ctx context.Context) (ControlOpenWarnings, error) {
	var s ControlOpenWarnings
	err := c.db.QueryRowContext(ctx, `SELECT enabled, active_dir, installed_version, schema_version, taxonomy_version, generated_at, contribute_url, sqlite_sha256, taxonomy_sha256, notice_sha256, counts_json, last_error, last_checked_at, last_synced_at, updated_at FROM openwarnings_state WHERE id = 1`).Scan(&s.Enabled, &s.ActiveDir, &s.InstalledVersion, &s.SchemaVersion, &s.TaxonomyVersion, &s.GeneratedAt, &s.ContributeURL, &s.SQLiteSHA256, &s.TaxonomySHA256, &s.NoticeSHA256, &s.CountsJSON, &s.LastError, &s.LastCheckedAt, &s.LastSyncedAt, &s.UpdatedAt)
	if err != nil {
		return s, fmt.Errorf("load OpenWarnings state: %w", err)
	}
	return s, nil
}
func (c *Control) SetOpenWarnings(ctx context.Context, s ControlOpenWarnings) error {
	_, err := c.db.ExecContext(ctx, `UPDATE openwarnings_state SET enabled=?, active_dir=?, installed_version=?, schema_version=?, taxonomy_version=?, generated_at=?, contribute_url=?, sqlite_sha256=?, taxonomy_sha256=?, notice_sha256=?, counts_json=?, last_error=?, last_checked_at=?, last_synced_at=?, updated_at=? WHERE id=1`, s.Enabled, s.ActiveDir, s.InstalledVersion, s.SchemaVersion, s.TaxonomyVersion, s.GeneratedAt, s.ContributeURL, s.SQLiteSHA256, s.TaxonomySHA256, s.NoticeSHA256, s.CountsJSON, s.LastError, s.LastCheckedAt, s.LastSyncedAt, s.UpdatedAt)
	if err != nil {
		return fmt.Errorf("save OpenWarnings state: %w", err)
	}
	return nil
}
