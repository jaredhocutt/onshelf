package openwarnings

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// StateStore persists the household's OpenWarnings settings and release metadata.
type StateStore interface {
	Load(context.Context) (State, error)
	SetEnabled(context.Context, bool) error
	RecordChecked(context.Context, string) error
	RecordInstalled(context.Context, *Manifest, string) error
	ClearInstalled(context.Context, string) error
}

type sqliteStateStore struct{ db *sql.DB }

func (s *sqliteStateStore) SetEnabled(ctx context.Context, enabled bool) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE household_openwarnings_settings SET enabled = ?, updated_at = ? WHERE id = 1`, boolInt(enabled), time.Now().UnixMilli()); err != nil {
		return fmt.Errorf("update OpenWarnings settings: %w", err)
	}
	return nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// State contains the persisted settings and installed release metadata.
type State struct {
	Enabled                                                       bool
	ActiveDir, Version, SchemaVersion, TaxonomyVersion            string
	GeneratedAt, ContributeURL, SQLiteSHA, TaxonomySHA, NoticeSHA string
	CountsJSON, LastError                                         string
	LastCheckedAt, LastSyncedAt                                   int64
}

func (s *sqliteStateStore) Load(ctx context.Context) (State, error) {
	var r State
	err := s.db.QueryRowContext(ctx, `SELECT enabled, active_dir, installed_version, schema_version, taxonomy_version,
 generated_at, contribute_url, sqlite_sha256, taxonomy_sha256, notice_sha256, counts_json, last_error, last_checked_at, last_synced_at
 FROM household_openwarnings_settings WHERE id = 1`).Scan(&r.Enabled, &r.ActiveDir, &r.Version, &r.SchemaVersion, &r.TaxonomyVersion,
		&r.GeneratedAt, &r.ContributeURL, &r.SQLiteSHA, &r.TaxonomySHA, &r.NoticeSHA, &r.CountsJSON, &r.LastError, &r.LastCheckedAt, &r.LastSyncedAt)
	if err != nil {
		return State{}, fmt.Errorf("load OpenWarnings settings: %w", err)
	}
	return r, nil
}

func (s *sqliteStateStore) RecordChecked(ctx context.Context, lastError string) error {
	now := time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx, `UPDATE household_openwarnings_settings SET last_checked_at = ?, last_error = ?, updated_at = ? WHERE id = 1`, now, lastError, now)
	return err
}

func (s *sqliteStateStore) RecordInstalled(ctx context.Context, m *Manifest, dir string) error {
	counts, err := json.Marshal(m.Counts)
	if err != nil {
		return err
	}
	gz, _ := m.artifact(artifactSQLiteGz)
	tax, _ := m.artifact(artifactTaxonomy)
	notice, _ := m.artifact(artifactNotice)
	now := time.Now().UnixMilli()
	_, err = s.db.ExecContext(ctx, `UPDATE household_openwarnings_settings SET active_dir = ?, installed_version = ?, schema_version = ?,
 taxonomy_version = ?, generated_at = ?, contribute_url = ?, sqlite_sha256 = ?, taxonomy_sha256 = ?, notice_sha256 = ?, counts_json = ?,
 last_checked_at = ?, last_synced_at = ?, last_error = '', updated_at = ? WHERE id = 1`,
		dir, m.Version, m.SchemaVersion, m.TaxonomyVersion, m.GeneratedAt, m.ContributeURL, gz.SHA256, tax.SHA256, notice.SHA256,
		string(counts), now, now, now)
	if err != nil {
		return fmt.Errorf("record installed release: %w", err)
	}
	return nil
}

func (s *sqliteStateStore) ClearInstalled(ctx context.Context, lastError string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE household_openwarnings_settings SET active_dir = '', installed_version = '', schema_version = '',
 taxonomy_version = '', generated_at = '', contribute_url = '', sqlite_sha256 = '', taxonomy_sha256 = '', notice_sha256 = '',
 counts_json = '{}', last_error = ?, updated_at = ? WHERE id = 1`, lastError, time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("clear OpenWarnings install: %w", err)
	}
	return nil
}
