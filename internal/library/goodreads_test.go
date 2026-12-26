package library

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type goodreadsRunRow struct {
	ID         string
	Status     string
	FinishedAt string
	Source     string
	SourceKey  string
	CreatedAt  int64
}

func listGoodreadsRunRows(t *testing.T, store *Store, userID, workID string) []goodreadsRunRow {
	t.Helper()
	rows, err := store.db.QueryContext(context.Background(), `
		SELECT id, status, finished_at, source, source_key, created_at
		FROM read_runs WHERE user_id = ? AND work_id = ? ORDER BY id
	`, userID, workID)
	if err != nil {
		t.Fatalf("query read runs: %v", err)
	}
	defer func() { _ = rows.Close() }()

	var out []goodreadsRunRow
	for rows.Next() {
		var r goodreadsRunRow
		if err := rows.Scan(&r.ID, &r.Status, &r.FinishedAt, &r.Source, &r.SourceKey, &r.CreatedAt); err != nil {
			t.Fatalf("scan read run: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate read runs: %v", err)
	}
	return out
}

func TestReconcileGoodreadsRunsEmptyRequestIsNoop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, userID, c, _ := copiesFixture(t)
	workID := c.WorkID

	if _, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, []ReadRunInput{{SourceKey: "gr-1", FinishedAt: "2026-01-05"}}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	before := listGoodreadsRunRows(t, store, userID, workID)
	if len(before) != 1 {
		t.Fatalf("seed rows = %d, want 1", len(before))
	}

	n, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, nil)
	if err != nil {
		t.Fatalf("reconcile empty: %v", err)
	}
	if n != 0 {
		t.Fatalf("inserted = %d, want 0", n)
	}
	if after := listGoodreadsRunRows(t, store, userID, workID); !reflect.DeepEqual(before, after) {
		t.Fatalf("rows changed on empty request:\nbefore=%+v\nafter=%+v", before, after)
	}
}

func TestReconcileGoodreadsRunsDefaultsBlankStatusToFinished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, userID, c, _ := copiesFixture(t)
	workID := c.WorkID

	n, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, []ReadRunInput{
		{Status: "   ", SourceKey: "gr-blank", FinishedAt: "2026-03-01"},
	})
	if err != nil {
		t.Fatalf("reconcile blank status: %v", err)
	}
	if n != 1 {
		t.Fatalf("inserted = %d, want 1", n)
	}
	rows := listGoodreadsRunRows(t, store, userID, workID)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	got := rows[0]
	if got.Status != "finished" || got.FinishedAt != "2026-03-01" || got.Source != "goodreads" || got.SourceKey != "gr-blank" {
		t.Fatalf("row = %+v, want finished goodreads run keyed gr-blank dated 2026-03-01", got)
	}
}

func TestReconcileGoodreadsRunsRejectsInvalidSnapshotsBeforeMutation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   []ReadRunInput
	}{
		{
			name: "reading status",
			in: []ReadRunInput{
				{SourceKey: "gr-3"},
				{SourceKey: "gr-4", Status: "reading"},
			},
		},
		{
			name: "dnf status",
			in: []ReadRunInput{
				{SourceKey: "gr-3"},
				{SourceKey: "gr-4", Status: "dnf"},
			},
		},
		{
			name: "blank source key",
			in: []ReadRunInput{
				{SourceKey: "gr-3"},
				{SourceKey: "   "},
			},
		},
		{
			name: "multiple dated runs",
			in: []ReadRunInput{
				{SourceKey: "gr-1", FinishedAt: "2026-02-01"},
				{SourceKey: "gr-3", FinishedAt: "2026-03-01"},
				{SourceKey: "gr-4", FinishedAt: "2026-04-01"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store, userID, c, _ := copiesFixture(t)
			workID := c.WorkID

			if _, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, []ReadRunInput{
				{SourceKey: "gr-1", FinishedAt: "2026-01-05"},
				{SourceKey: "gr-2"},
			}); err != nil {
				t.Fatalf("seed: %v", err)
			}
			before := listGoodreadsRunRows(t, store, userID, workID)
			if len(before) != 2 {
				t.Fatalf("seed rows = %d, want 2", len(before))
			}

			n, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, tc.in)
			if !errors.Is(err, ErrInvalidInput) {
				t.Fatalf("err = %v, want ErrInvalidInput", err)
			}
			if n != 0 {
				t.Fatalf("inserted = %d, want 0", n)
			}
			if after := listGoodreadsRunRows(t, store, userID, workID); !reflect.DeepEqual(before, after) {
				t.Fatalf("rows changed on rejected snapshot:\nbefore=%+v\nafter=%+v", before, after)
			}
		})
	}
}

// editGoodreadsRunStatus simulates a user editing an imported keyed run to a
// non-finished status; the source key stays reserved under the uniqueness index.
func editGoodreadsRunStatus(t *testing.T, store *Store, userID, workID, key, status string) {
	t.Helper()
	for _, r := range listGoodreadsRunRows(t, store, userID, workID) {
		if r.SourceKey == key {
			if _, err := store.UpdateReadRun(context.Background(), userID, r.ID, ReadRunPatch{Status: status}); err != nil {
				t.Fatalf("edit run %s to %s: %v", key, status, err)
			}
			return
		}
	}
	t.Fatalf("no run keyed %s", key)
}

func TestReconcileGoodreadsRunsSkipsOccupiedKeys(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		seed     []ReadRunInput
		editKey  string
		status   string
		snapshot []ReadRunInput
	}{
		{
			name:     "dated key edited to reading",
			seed:     []ReadRunInput{{SourceKey: "gr-d", FinishedAt: "2026-01-05"}},
			editKey:  "gr-d",
			status:   "reading",
			snapshot: []ReadRunInput{{SourceKey: "gr-d", FinishedAt: "2026-01-05"}},
		},
		{
			name:     "undated key edited to dnf",
			seed:     []ReadRunInput{{SourceKey: "gr-d", FinishedAt: "2026-01-05"}, {SourceKey: "gr-u"}},
			editKey:  "gr-u",
			status:   "dnf",
			snapshot: []ReadRunInput{{SourceKey: "gr-d", FinishedAt: "2026-01-05"}, {SourceKey: "gr-u"}},
		},
		{
			// Two finished runs remain after the edit, so a count-2 snapshot dated
			// gr-new would update gr-old in place onto the occupied key.
			name: "same-count in-place update onto edited key",
			seed: []ReadRunInput{
				{SourceKey: "gr-old", FinishedAt: "2025-06-01"},
				{SourceKey: "gr-u1"},
				{SourceKey: "gr-u2"},
			},
			editKey:  "gr-u2",
			status:   "dnf",
			snapshot: []ReadRunInput{{SourceKey: "gr-u2", FinishedAt: "2026-02-01"}, {SourceKey: "gr-u1"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store, userID, c, _ := copiesFixture(t)
			workID := c.WorkID

			if _, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, tc.seed); err != nil {
				t.Fatalf("seed: %v", err)
			}
			if got := len(listGoodreadsRunRows(t, store, userID, workID)); got != len(tc.seed) {
				t.Fatalf("seed rows = %d, want %d", got, len(tc.seed))
			}
			editGoodreadsRunStatus(t, store, userID, workID, tc.editKey, tc.status)
			before := listGoodreadsRunRows(t, store, userID, workID)

			n, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, tc.snapshot)
			if err != nil {
				t.Fatalf("replay: %v", err)
			}
			if n != 0 {
				t.Fatalf("inserted = %d, want 0", n)
			}
			if after := listGoodreadsRunRows(t, store, userID, workID); !reflect.DeepEqual(before, after) {
				t.Fatalf("rows changed on replay:\nbefore=%+v\nafter=%+v", before, after)
			}
		})
	}
}

func TestReconcileGoodreadsRunsUnoccupiedSnapshotStillReconciles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, userID, c, _ := copiesFixture(t)
	workID := c.WorkID

	if _, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, []ReadRunInput{{SourceKey: "gr-old", FinishedAt: "2025-06-01"}, {SourceKey: "gr-r"}}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	editGoodreadsRunStatus(t, store, userID, workID, "gr-r", "reading")

	// Same finished count (1): the fresh dated key re-dates gr-old in place.
	n, err := store.ReconcileGoodreadsRuns(ctx, userID, workID, []ReadRunInput{{SourceKey: "gr-new", FinishedAt: "2026-02-01"}})
	if err != nil {
		t.Fatalf("redate: %v", err)
	}
	if n != 0 {
		t.Fatalf("redate inserted = %d, want 0", n)
	}
	// Finished count grows to 2: a fresh undated key is inserted.
	n, err = store.ReconcileGoodreadsRuns(ctx, userID, workID, []ReadRunInput{{SourceKey: "gr-new", FinishedAt: "2026-02-01"}, {SourceKey: "gr-u"}})
	if err != nil {
		t.Fatalf("grow: %v", err)
	}
	if n != 1 {
		t.Fatalf("grow inserted = %d, want 1", n)
	}

	got := map[string]string{}
	for _, r := range listGoodreadsRunRows(t, store, userID, workID) {
		got[r.SourceKey] = r.Status + "@" + r.FinishedAt
	}
	want := map[string]string{"gr-r": "reading@", "gr-new": "finished@2026-02-01", "gr-u": "finished@"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("runs = %v, want %v", got, want)
	}
}
