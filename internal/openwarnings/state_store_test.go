package openwarnings

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

type fakeStateStore struct {
	state                 State
	installErr, enableErr error
}

func (f *fakeStateStore) Load(context.Context) (State, error) { return f.state, nil }
func (f *fakeStateStore) SetEnabled(_ context.Context, enabled bool) error {
	if f.enableErr != nil {
		return f.enableErr
	}
	f.state.Enabled = enabled
	return nil
}
func (f *fakeStateStore) RecordChecked(ctx context.Context, msg string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f.state.LastCheckedAt = time.Now().UnixMilli()
	f.state.LastError = msg
	return nil
}
func (f *fakeStateStore) RecordInstalled(_ context.Context, m *Manifest, dir string) error {
	if f.installErr != nil {
		return f.installErr
	}
	f.state.ActiveDir = dir
	f.state.Version = m.Version
	f.state.TaxonomyVersion = m.TaxonomyVersion
	f.state.LastError = ""
	return nil
}
func (f *fakeStateStore) ClearInstalled(_ context.Context, msg string) error {
	f.state.ActiveDir = ""
	f.state.Version = ""
	f.state.LastError = msg
	return nil
}

func TestStateStoreService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := &fakeStateStore{state: State{CountsJSON: "{}"}}
	_, mirror := newMirror(t, newRelease(t, "1.0.0"))
	svc, err := NewService(ctx, Config{DataDir: t.TempDir(), StateStore: store, BaseURL: mirror.URL})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	store.enableErr = errors.New("enable failed")
	if err := svc.SetEnabled(ctx, true); err == nil {
		t.Fatal("expected enable failure")
	}
	select {
	case <-svc.wake:
		t.Fatal("woke after failed persistence")
	default:
	}
	store.enableErr = nil
	if err := svc.SetEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-svc.wake:
	default:
		t.Fatal("enable did not wake")
	}
	if err := svc.SetEnabled(ctx, false); err != nil {
		t.Fatal(err)
	}
	st, err := svc.Status(ctx)
	if err != nil || st.Enabled {
		t.Fatalf("status: %+v, %v", st, err)
	}
	store.installErr = errors.New("install failed")
	if err := svc.SyncNow(ctx); !errors.Is(err, ErrSyncFailed) {
		t.Fatalf("sync: %v", err)
	}
	entries, err := os.ReadDir(svc.releases)
	if err != nil || len(entries) != 0 {
		t.Fatalf("release cleanup: %v, %v", entries, err)
	}
	if store.state.LastCheckedAt == 0 || store.state.LastError == "" {
		t.Fatalf("failure not recorded: %+v", store.state)
	}
	store.installErr = nil
	if err := svc.SyncNow(ctx); err != nil {
		t.Fatal(err)
	}
	st, err = svc.Status(ctx)
	if err != nil || !st.Installed || st.Version != "1.0.0" {
		t.Fatalf("installed status: %+v, %v", st, err)
	}
}

func TestStateStoreValidationAndClear(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if _, err := NewService(ctx, Config{DataDir: t.TempDir()}); err == nil {
		t.Fatal("missing store accepted")
	}
	store := &fakeStateStore{state: State{ActiveDir: "missing", Version: "old", CountsJSON: "{}"}}
	if _, err := NewService(ctx, Config{StateStore: store}); err == nil {
		t.Fatal("missing data dir accepted")
	}
	svc, err := NewService(ctx, Config{DataDir: t.TempDir(), StateStore: store})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	st, err := svc.Status(ctx)
	if err != nil || st.Installed || st.TaxonomySource != "embedded" || store.state.ActiveDir != "" || store.state.LastError == "" {
		t.Fatalf("clear: %+v, %+v, %v", st, store.state, err)
	}
}
