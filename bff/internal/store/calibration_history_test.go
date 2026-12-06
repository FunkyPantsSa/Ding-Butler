package store_test

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"testing"

	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
)

func TestCalibrationHistoryConcurrentRestoreAndCleanup(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			st := openCalibrationHistoryTestStore(t, driver)
			ctx := context.Background()
			current, err := st.SaveCalibration(ctx, "cam1", 0, 640, 360, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			start := make(chan struct{})
			restored := make(chan error, 1)
			pruned := make(chan error, 1)
			go func() {
				<-start
				_, err := st.RestoreCalibrationForApply(ctx, "cam1", 1, current.Version)
				restored <- err
			}()
			go func() {
				<-start
				count, err := st.CleanupCalibrationVersions(ctx, "cam1", current.Version)
				if err == nil && count != 1 {
					t.Errorf("cleanup removed %d versions, want 1", count)
				}
				pruned <- err
			}()
			close(start)
			restoreErr, cleanupErr := <-restored, <-pruned
			if cleanupErr != nil || restoreErr != nil && !errors.Is(restoreErr, sql.ErrNoRows) {
				t.Fatalf("restore error: %v, cleanup error: %v", restoreErr, cleanupErr)
			}
			items, err := st.ListCalibrations(ctx, "cam1")
			if err != nil {
				t.Fatal(err)
			}
			pending, pendingErr := st.GetSetting(ctx, store.CalibrationPendingKey("cam1"))
			if restoreErr == nil {
				if len(items) != 2 || items[0].Version != current.Version+1 || items[1].Version != current.Version || pendingErr != nil || pending != strconv.Itoa(current.Version+1) {
					t.Fatalf("restore left inconsistent history or pending work: items=%+v pending=%q err=%v", items, pending, pendingErr)
				}
			} else if len(items) != 1 || items[0].Version != current.Version || !errors.Is(pendingErr, sql.ErrNoRows) {
				t.Fatalf("missing source left partial changes: items=%+v pending=%q err=%v", items, pending, pendingErr)
			}
		})
	}
}

func openCalibrationHistoryTestStore(t *testing.T, driver string) *store.Store {
	t.Helper()
	if driver == "postgres" {
		return postgresStore(t)
	}
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}
