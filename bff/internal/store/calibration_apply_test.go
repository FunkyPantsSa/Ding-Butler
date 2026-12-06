package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

func TestCalibrationAndApplyMarkerRollbackTogether(t *testing.T) {
	st := openTestStore(t, ":memory:")
	ctx := context.Background()
	previous, err := st.GetLatestCalibration(ctx, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`CREATE TRIGGER reject_calibration_marker BEFORE INSERT ON settings WHEN NEW.key = 'stream:calibration:pending:cam1' BEGIN SELECT RAISE(FAIL, 'injected marker failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SaveCalibrationForApply(ctx, "cam1", 0, 640, 360, map[string]any{}, ""); err == nil {
		t.Fatal("save succeeded without durable apply state")
	}
	latest, err := st.GetLatestCalibration(ctx, "cam1")
	if err != nil || latest.Version != previous.Version {
		t.Fatalf("failed marker write committed a partial calibration: latest=%+v err=%v", latest, err)
	}
	if _, err := st.GetSetting(ctx, CalibrationPendingKey("cam1")); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("failed transaction retained pending state: %v", err)
	}
}

func TestConcurrentCalibrationSavesAcrossStoresRetainLatestPending(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shared.db")
	a, b := openTestStore(t, path), openTestStore(t, path)
	ctx := context.Background()
	var wg sync.WaitGroup
	versions := make(chan int, 12)
	for i := 0; i < 12; i++ {
		st := []*Store{a, b}[i%2]
		wg.Add(1)
		go func() {
			defer wg.Done()
			cal, err := st.SaveCalibrationForApply(ctx, "cam1", 0, 640, 360, map[string]any{}, "")
			if err != nil {
				t.Error(err)
				return
			}
			versions <- cal.Version
		}()
	}
	wg.Wait()
	close(versions)
	seen := map[int]bool{}
	for version := range versions {
		if seen[version] {
			t.Errorf("duplicate calibration version: %d", version)
		}
		seen[version] = true
	}
	if len(seen) != 12 {
		t.Fatalf("saved %d versions, want 12", len(seen))
	}
	latest, err := a.GetLatestCalibration(ctx, "cam1")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := b.GetSetting(ctx, CalibrationPendingKey("cam1"))
	if err != nil || pending != strconv.Itoa(latest.Version) {
		t.Fatalf("concurrent saves lost latest work: pending=%q latest=%d err=%v", pending, latest.Version, err)
	}
	if deleted, err := a.DeleteSettingIfValue(ctx, CalibrationPendingKey("cam1"), strconv.Itoa(latest.Version-1)); err != nil || deleted {
		t.Fatalf("late completion deleted latest work: deleted=%v err=%v", deleted, err)
	}
}

func TestMarkLatestCalibrationPendingDoesNotDowngradeNewerMarker(t *testing.T) {
	st := openTestStore(t, ":memory:")
	ctx := context.Background()
	latest, _ := st.GetLatestCalibration(ctx, "cam1")
	newer := strconv.Itoa(latest.Version + 1)
	if err := st.PutSetting(ctx, CalibrationPendingKey("cam1"), newer); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkLatestCalibrationPending(ctx, "cam1"); err != nil {
		t.Fatal(err)
	}
	pending, err := st.GetSetting(ctx, CalibrationPendingKey("cam1"))
	if err != nil || pending != newer {
		t.Fatalf("old snapshot downgraded pending: value=%q err=%v", pending, err)
	}
}
