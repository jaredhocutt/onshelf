package library

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jduncan-rva/onshelf/internal/auth"
)

// testLLMEnabled mirrors llm.EnabledTx, which library tests cannot import.
func testLLMEnabled(ctx context.Context, tx *sql.Tx) (bool, error) {
	var enabled bool
	err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT enabled FROM household_llm_settings WHERE id = 1), 0)`).Scan(&enabled)
	return enabled, err
}

func enableLLM(t *testing.T, s *Store, enabled bool) {
	t.Helper()
	s.SetLLMEnabledLookup(testLLMEnabled)
	if _, err := s.db.Exec(`INSERT INTO household_llm_settings (id, enabled, base_url, model_id, updated_at) VALUES (1, ?, 'http://llm.test/v1', 'm', 0)
		ON CONFLICT(id) DO UPDATE SET enabled = excluded.enabled`, enabled); err != nil {
		t.Fatal(err)
	}
}

func extractionRow(t *testing.T, s *Store, user, work string) (status, jobID string) {
	t.Helper()
	err := s.db.QueryRow(`SELECT status, job_id FROM impression_extractions WHERE user_id = ? AND work_id = ?`, user, work).Scan(&status, &jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return status, jobID
}

func onlyJob(t *testing.T, s *Store) ExtractionJob {
	t.Helper()
	jobs, err := s.ListPendingExtractions(context.Background(), 10)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("pending jobs %+v err=%v", jobs, err)
	}
	return jobs[0]
}

func TestImpressionExtractionEnqueueRules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user := catalogFixture(t)
	w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Secret Title", Status: "reading"})
	if err != nil {
		t.Fatal(err)
	}
	str := func(v string) *string { return &v }

	// Disabled LLM: the save succeeds and records a redacted disabled failure, not pending work.
	ub, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("loved it")})
	if err != nil || ub.ImpressionExtraction == nil || ub.ImpressionExtraction.Status != ExtractionFailed || ub.ImpressionExtraction.Error != ExtractionDisabledError {
		t.Fatalf("disabled save: %+v err=%v", ub.ImpressionExtraction, err)
	}
	if jobs, err := s.ListPendingExtractions(ctx, 10); err != nil || len(jobs) != 0 {
		t.Fatalf("disabled pending %+v err=%v", jobs, err)
	}

	enableLLM(t, s, true)
	ub, err = s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("loved the ending")})
	if err != nil || ub.ImpressionExtraction == nil || ub.ImpressionExtraction.Status != ExtractionPending {
		t.Fatalf("enqueue: %+v err=%v", ub, err)
	}
	_, queued := extractionRow(t, s, user, w.ID)
	// Unchanged reflection, status-only writes, and manual read runs never re-enqueue.
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("loved the ending"), Status: str("read")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReadRun(ctx, user, w.ID, ReadRunInput{Status: "finished", FinishedAt: "2026-01-02"}); err != nil {
		t.Fatal(err)
	}
	if st, id := extractionRow(t, s, user, w.ID); st != ExtractionPending || id != queued {
		t.Fatalf("re-enqueued: %s job %s", st, id)
	}
	d, err := s.GetWork(ctx, user, w.ID)
	if err != nil || d.UserBook.ImpressionExtraction == nil || d.UserBook.ImpressionExtraction.Status != ExtractionPending {
		t.Fatalf("GetWork extraction: %+v err=%v", d.UserBook.ImpressionExtraction, err)
	}

	// A manual (locked) impression drops the job; later reflection edits stay unqueued.
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Impression: &Impression{Moods: []string{"sad"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("on reflection, sad")}); err != nil {
		t.Fatal(err)
	}
	if st, _ := extractionRow(t, s, user, w.ID); st != "" {
		t.Fatalf("locked impression queued %q", st)
	}

	// An import-style write with a locked legacy impression and reflection skips too.
	w2, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Imported"})
	if err != nil {
		t.Fatal(err)
	}
	imp, overflow := LegacyImpression([]string{"dark"}, "fast")
	if _, err := s.UpsertUserState(ctx, user, w2.ID, UserStateInput{Reflection: str("imported review"), Impression: imp, ImpressionOverflow: overflow}); err != nil {
		t.Fatal(err)
	}
	if st, _ := extractionRow(t, s, user, w2.ID); st != "" {
		t.Fatalf("imported locked impression queued %q", st)
	}
}

func TestImpressionExtractionPromptAndApply(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user := catalogFixture(t)
	enableLLM(t, s, true)
	rating := 4.5
	w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Secret Title", Description: "Secret blurb", Authors: []string{"Secret Author"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE works SET genres_json = '["Fantasy"]' WHERE id = ?`, w.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReadRun(ctx, user, w.ID, ReadRunInput{Status: "finished", Format: "audiobook", FinishedAt: "2026-01-02"}); err != nil {
		t.Fatal(err)
	}
	str := func(v string) *string { return &v }
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Rating: &rating, Reflection: str("narrator carried it")}); err != nil {
		t.Fatal(err)
	}
	job := onlyJob(t, s)
	raw, _ := json.Marshal(job.Prompt())
	for _, secret := range []string{"Secret Title", "Secret blurb", "Secret Author"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("prompt leaks %q: %s", secret, raw)
		}
	}
	if want := `{"disposition":"read","rating":4.5,"format":"audiobook","genres":["Fantasy"],"reflection":"narrator carried it"}`; string(raw) != want {
		t.Fatalf("prompt %s want %s", raw, want)
	}

	// Invalid output is rejected with a fixed message that never echoes model values.
	const sentinel = "sk-echoed-secret narrator carried it"
	if err := s.ApplyExtraction(ctx, job, &Impression{Moods: []string{sentinel}}); err != nil {
		t.Fatal(err)
	}
	d, _ := s.GetWork(ctx, user, w.ID)
	if e := d.UserBook.ImpressionExtraction; d.UserBook.Impression != nil || e.Status != ExtractionFailed || e.Error != "model returned an invalid impression" || strings.Contains(e.Error, "sk-echoed") {
		t.Fatalf("invalid applied: %+v %+v", d.UserBook.Impression, e)
	}

	// Re-extract queues a new job; a valid result applies unlocked.
	if _, err := s.RequestImpressionExtraction(ctx, user, w.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyExtraction(ctx, onlyJob(t, s), &Impression{Summary: "Great narration", Worked: []string{"narration"}}); err != nil {
		t.Fatal(err)
	}
	d, _ = s.GetWork(ctx, user, w.ID)
	if d.UserBook.Impression == nil || d.UserBook.Impression.Summary != "Great narration" || d.UserBook.ImpressionLocked || d.UserBook.ImpressionExtraction.Status != ExtractionSucceeded {
		t.Fatalf("apply: %+v locked=%v %+v", d.UserBook.Impression, d.UserBook.ImpressionLocked, d.UserBook.ImpressionExtraction)
	}
}

func TestImpressionExtractionStaleWriteGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user := catalogFixture(t)
	enableLLM(t, s, true)
	w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Guarded", Status: "read"})
	if err != nil {
		t.Fatal(err)
	}
	str := func(v string) *string { return &v }
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("first take")}); err != nil {
		t.Fatal(err)
	}
	result := &Impression{Summary: "stale"}

	// Reflection edited after the worker claimed the job: the stale result is discarded.
	stale := onlyJob(t, s)
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("second take")}); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyExtraction(ctx, stale, result); err != nil {
		t.Fatal(err)
	}
	if st, id := extractionRow(t, s, user, w.ID); st != ExtractionPending || id == stale.JobID {
		t.Fatalf("stale job recorded: %s job %s", st, id)
	}

	// Reflection cleared then restored to the same text: the job is recreated
	// with a new identity, so the slow original result cannot consume it.
	claimed := onlyJob(t, s)
	for _, text := range []string{" ", "second take"} {
		if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str(text)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.ApplyExtraction(ctx, claimed, result); err != nil {
		t.Fatal(err)
	}
	if st, id := extractionRow(t, s, user, w.ID); st != ExtractionPending || id == claimed.JobID {
		t.Fatalf("recreated job consumed by stale result: %s job %s", st, id)
	}
	// Same for a manual impression edit followed by Re-extract.
	claimed = onlyJob(t, s)
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Impression: &Impression{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestImpressionExtraction(ctx, user, w.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyExtraction(ctx, claimed, result); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.GetWork(ctx, user, w.ID); d.UserBook.Impression == nil || d.UserBook.Impression.Summary == "stale" || d.UserBook.ImpressionExtraction.Status != ExtractionPending {
		t.Fatalf("re-extract consumed by stale result: %+v %+v", d.UserBook.Impression, d.UserBook.ImpressionExtraction)
	}
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str(" ")}); err != nil {
		t.Fatal(err)
	}

	// Impression locked behind the job's back (still the current job): skipped, not written.
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("third take")}); err != nil {
		t.Fatal(err)
	}
	claimed = onlyJob(t, s)
	if _, err := s.db.Exec(`UPDATE user_books SET impression_locked = 1 WHERE user_id = ?`, user); err != nil {
		t.Fatal(err)
	}
	if err := s.ApplyExtraction(ctx, claimed, result); err != nil {
		t.Fatal(err)
	}
	d, _ := s.GetWork(ctx, user, w.ID)
	if d.UserBook.Impression.Summary == "stale" || d.UserBook.ImpressionExtraction.Status != ExtractionSkipped {
		t.Fatalf("locked guard: %+v %+v", d.UserBook.Impression, d.UserBook.ImpressionExtraction)
	}

	// Re-extract clears the lock and requires a reflection.
	ub, err := s.RequestImpressionExtraction(ctx, user, w.ID)
	if err != nil || ub.ImpressionLocked || ub.ImpressionExtraction.Status != ExtractionPending {
		t.Fatalf("re-extract: %+v err=%v", ub, err)
	}
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RequestImpressionExtraction(ctx, user, w.ID); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("empty reflection re-extract err=%v", err)
	}
	if _, err := s.RequestImpressionExtraction(ctx, "someone-else", w.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user re-extract err=%v", err)
	}
}

func TestImpressionExtractionBackfillIsCallerScoped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice := catalogFixture(t)
	bob, err := auth.NewStore(s.db).CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	str := func(v string) *string { return &v }
	works := map[string]string{}
	for _, title := range []string{"plain", "locked", "has-impression", "empty"} {
		w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: title, Status: "read"})
		if err != nil {
			t.Fatal(err)
		}
		works[title] = w.ID
	}
	// Saved while disabled: recorded as failed (disabled), not pending, and still eligible for backfill.
	for _, u := range []string{alice, bob.ID} {
		revealTo(t, s, u, works["plain"])
		if _, err := s.UpsertUserState(ctx, u, works["plain"], UserStateInput{Reflection: str("thoughts")}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.UpsertUserState(ctx, alice, works["locked"], UserStateInput{Reflection: str("x"), Impression: &Impression{}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, alice, works["has-impression"], UserStateInput{Reflection: str("x")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE user_books SET impression_json = '{"summary":"auto","moods":[],"pace":null,"worked":[],"dragged":[],"dnf_reason":null,"keep":null}' WHERE user_id = ? AND work_id = ?`, alice, works["has-impression"]); err != nil {
		t.Fatal(err)
	}
	if n, err := s.BackfillImpressionExtractions(ctx, alice); err != nil || n != 1 {
		t.Fatalf("backfill n=%d err=%v", n, err)
	}
	if n, err := s.BackfillImpressionExtractions(ctx, alice); err != nil || n != 0 {
		t.Fatalf("repeat backfill n=%d err=%v", n, err)
	}
	if st, _ := extractionRow(t, s, alice, works["plain"]); st != ExtractionPending {
		t.Fatalf("alice plain %q", st)
	}
	if st, _ := extractionRow(t, s, bob.ID, works["plain"]); st != ExtractionFailed {
		t.Fatalf("bob touched: %q", st)
	}
}

func TestImpressionExtractionHouseholdIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, alice := catalogFixture(t)
	bob, err := auth.NewStore(s.db).CreateUser(ctx, "bob@example.test", "Bob", "password123", "member")
	if err != nil {
		t.Fatal(err)
	}
	enableLLM(t, s, true)
	w, err := s.CreateWork(ctx, alice, CreateWorkInput{Title: "Shared Work", Authors: []string{"Some Author"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE works SET genres_json = '["Sci-Fi"]' WHERE id = ?`, w.ID); err != nil {
		t.Fatal(err)
	}
	revealTo(t, s, bob.ID, w.ID)

	str := func(v string) *string { return &v }
	aliceRating, bobRating := 4.25, 1.5
	if _, err := s.AddReadRun(ctx, alice, w.ID, ReadRunInput{Status: "finished", Format: "hardcover", FinishedAt: "2026-01-10"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddReadRun(ctx, bob.ID, w.ID, ReadRunInput{Status: "dnf", Format: "audiobook", FinishedAt: "2026-02-20"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, alice, w.ID, UserStateInput{Status: str("read"), Rating: &aliceRating, Reflection: str("alice quiet reflection")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpsertUserState(ctx, bob.ID, w.ID, UserStateInput{Status: str("dnf"), Rating: &bobRating, Reflection: str("bob blunt reflection")}); err != nil {
		t.Fatal(err)
	}

	jobs, err := s.ListPendingExtractions(ctx, 10)
	if err != nil || len(jobs) != 2 {
		t.Fatalf("pending jobs len=%d %+v err=%v", len(jobs), jobs, err)
	}
	byUser := map[string]ExtractionJob{}
	for _, j := range jobs {
		byUser[j.UserID] = j
	}
	cases := []struct {
		userID     string
		status     string
		rating     float64
		format     string
		reflection string
		wantJSON   string
		forbid     []string
	}{
		{
			userID:     alice,
			status:     "read",
			rating:     aliceRating,
			format:     "hardcover",
			reflection: "alice quiet reflection",
			wantJSON:   `{"disposition":"read","rating":4.25,"format":"hardcover","genres":["Sci-Fi"],"reflection":"alice quiet reflection"}`,
			forbid:     []string{"bob blunt reflection", "audiobook", `"disposition":"dnf"`, `"rating":1.5`},
		},
		{
			userID:     bob.ID,
			status:     "dnf",
			rating:     bobRating,
			format:     "audiobook",
			reflection: "bob blunt reflection",
			wantJSON:   `{"disposition":"dnf","rating":1.5,"format":"audiobook","genres":["Sci-Fi"],"reflection":"bob blunt reflection"}`,
			forbid:     []string{"alice quiet reflection", "hardcover", `"disposition":"read"`, `"rating":4.25`},
		},
	}
	for _, tc := range cases {
		j, ok := byUser[tc.userID]
		if !ok {
			t.Fatalf("missing job for user %s", tc.userID)
		}
		if j.WorkID != w.ID || j.Status != tc.status || j.Rating == nil || *j.Rating != tc.rating || j.Format != tc.format || j.Reflection != tc.reflection {
			t.Fatalf("job mismatch for %s: %+v", tc.userID, j)
		}
		raw, err := json.Marshal(j.Prompt())
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != tc.wantJSON {
			t.Fatalf("prompt for %s:\ngot:  %s\nwant: %s", tc.userID, raw, tc.wantJSON)
		}
		for _, leaked := range tc.forbid {
			if strings.Contains(string(raw), leaked) {
				t.Fatalf("prompt for %s leaked %q: %s", tc.userID, leaked, raw)
			}
		}
	}
}

func TestImpressionExtractionStatusChangeInvalidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	str := func(v string) *string { return &v }

	cases := []struct {
		name       string
		fromStatus string
		toStatus   string
		priorJSON  string
		wantPrior  string
		result     *Impression
		forbid     []string
	}{
		{
			name:       "dnf_to_read_rejects_dnf_reason",
			fromStatus: "dnf",
			toStatus:   "read",
			result:     &Impression{Summary: "dropped for pacing", DNFReason: str("pacing")},
			forbid:     []string{"dropped for pacing", "pacing", "dnf_reason"},
		},
		{
			name:       "read_to_dnf_rejects_reread_keep",
			fromStatus: "read",
			toStatus:   "dnf",
			priorJSON:  `{"summary":"prior note","moods":["dark"],"pace":null,"worked":[],"dragged":[],"dnf_reason":null,"keep":null}`,
			wantPrior:  "prior note",
			result:     &Impression{Summary: "would reread", Keep: str("reread")},
			forbid:     []string{"would reread", "reread", "keep"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := ValidateImpression(tc.result, tc.fromStatus); err != nil {
				t.Fatalf("expected result to be valid for %s: %v", tc.fromStatus, err)
			}
			s, user := catalogFixture(t)
			enableLLM(t, s, true)
			w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: tc.name, Status: tc.fromStatus})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("honest thoughts")}); err != nil {
				t.Fatal(err)
			}
			if tc.priorJSON != "" {
				if _, err := s.db.Exec(`UPDATE user_books SET impression_json = ?, impression_locked = 0 WHERE user_id = ? AND work_id = ?`, tc.priorJSON, user, w.ID); err != nil {
					t.Fatal(err)
				}
			}
			job := onlyJob(t, s)
			if job.Status != tc.fromStatus {
				t.Fatalf("queued job status %q want %q", job.Status, tc.fromStatus)
			}

			// Status-only change leaves the pending job intact.
			if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Status: str(tc.toStatus)}); err != nil {
				t.Fatal(err)
			}
			if st, id := extractionRow(t, s, user, w.ID); st != ExtractionPending || id != job.JobID {
				t.Fatalf("status-only change altered job: status=%q id=%q want=%q", st, id, job.JobID)
			}

			if err := s.ApplyExtraction(ctx, job, tc.result); err != nil {
				t.Fatal(err)
			}
			d, err := s.GetWork(ctx, user, w.ID)
			if err != nil {
				t.Fatal(err)
			}
			if d.UserBook.Status != tc.toStatus {
				t.Fatalf("stored status %q want %q", d.UserBook.Status, tc.toStatus)
			}
			if tc.wantPrior == "" {
				if d.UserBook.Impression != nil {
					t.Fatalf("rejected impression persisted: %+v", d.UserBook.Impression)
				}
			} else if d.UserBook.Impression == nil || d.UserBook.Impression.Summary != tc.wantPrior || d.UserBook.Impression.Keep != nil || d.UserBook.Impression.DNFReason != nil {
				t.Fatalf("prior impression altered: %+v", d.UserBook.Impression)
			}
			e := d.UserBook.ImpressionExtraction
			if e == nil || e.Status != ExtractionFailed || e.Error != "model returned an invalid impression" {
				t.Fatalf("extraction outcome: %+v", e)
			}
			for _, secret := range tc.forbid {
				if strings.Contains(e.Error, secret) {
					t.Fatalf("extraction error %q echoed %q", e.Error, secret)
				}
			}
		})
	}
}

func TestLLMEnabledLookupSemantics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, user := catalogFixture(t)
	str := func(v string) *string { return &v }
	boom := errors.New("lookup boom")

	// Unconfigured and missing-settings lookups are explicitly disabled on both queue paths.
	w, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Unconfigured"})
	if err != nil {
		t.Fatal(err)
	}
	if ub, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("hi")}); err != nil || ub.ImpressionExtraction.Status != ExtractionFailed {
		t.Fatalf("unconfigured reflection: %+v err=%v", ub, err)
	}
	s.SetLLMEnabledLookup(testLLMEnabled) // no settings row
	if ub, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("hi again")}); err != nil || ub.ImpressionExtraction.Status != ExtractionFailed {
		t.Fatalf("missing settings reflection: %+v err=%v", ub, err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT index_tags_status FROM works WHERE id = ?`, w.ID).Scan(&status); err != nil || status != "" {
		t.Fatalf("disabled tag status %q err=%v", status, err)
	}

	// Lookup errors propagate and roll back both writes.
	s.SetLLMEnabledLookup(func(context.Context, *sql.Tx) (bool, error) { return false, boom })
	if _, err := s.UpsertUserState(ctx, user, w.ID, UserStateInput{Reflection: str("rolled back")}); !errors.Is(err, boom) {
		t.Fatalf("reflection err=%v", err)
	}
	var reflection string
	if err := s.db.QueryRow(`SELECT reflection FROM user_books WHERE user_id = ? AND work_id = ?`, user, w.ID).Scan(&reflection); err != nil || reflection != "hi again" {
		t.Fatalf("reflection not rolled back: %q err=%v", reflection, err)
	}
	if _, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Rolled Back Work"}); !errors.Is(err, boom) {
		t.Fatalf("create work err=%v", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM works WHERE title = 'Rolled Back Work'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("work not rolled back: n=%d err=%v", n, err)
	}

	// Enabled queues tag indexing on the create path.
	enableLLM(t, s, true)
	w2, err := s.CreateWork(ctx, user, CreateWorkInput{Title: "Enabled Work"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT index_tags_status FROM works WHERE id = ?`, w2.ID).Scan(&status); err != nil || status != "pending" {
		t.Fatalf("enabled tag status %q err=%v", status, err)
	}
}
