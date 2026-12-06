package store

import (
	"context"
	"database/sql"
	"errors"
)

var (
	ErrCurrentCalibration = errors.New("current calibration is protected")
	ErrCalibrationChanged = errors.New("current calibration has changed")
)

func (s *Store) beginCalibrationWrite(ctx context.Context, streamID string) (*Transaction, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	lock := `SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`
	if s.Driver() != "postgres" {
		// Obtain SQLite's writer lock before reading versions, including when
		// multiple Store instances share the database.
		lock = `UPDATE streams SET id = id WHERE id = ?`
	}
	if _, err := tx.ExecContext(ctx, lock, streamID); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func (s *Store) GetCalibrationVersion(ctx context.Context, streamID string, version int) (*Calibration, error) {
	return scanCalibration(s.db.QueryRowContext(ctx, selectCalibration+` WHERE stream_id = ? AND version = ?`, streamID, version))
}

// RestoreCalibrationForApply copies the saved geometry, zone IDs and base map
// into a new version and commits the analyzer retry marker with it.
func (s *Store) RestoreCalibrationForApply(ctx context.Context, streamID string, version, expectedCurrent int) (*Calibration, error) {
	tx, err := s.beginCalibrationWrite(ctx, streamID)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var current int
	err = tx.QueryRowContext(ctx, `SELECT version FROM calibrations WHERE stream_id = ? ORDER BY version DESC LIMIT 1`, streamID).Scan(&current)
	if err != nil {
		return nil, err
	}
	if current != expectedCurrent {
		return nil, ErrCalibrationChanged
	}
	if version == current {
		return nil, ErrCurrentCalibration
	}
	source, err := scanCalibration(tx.QueryRowContext(ctx, selectCalibration+` WHERE stream_id = ? AND version = ?`, streamID, version))
	if err != nil {
		return nil, err
	}
	source.Version = current + 1
	return insertCalibration(ctx, tx, *source, true)
}

func (s *Store) DeleteCalibrationVersion(ctx context.Context, streamID string, version int) error {
	tx, err := s.beginCalibrationWrite(ctx, streamID)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current int
	if err := tx.QueryRowContext(ctx, `SELECT version FROM calibrations WHERE stream_id = ? ORDER BY version DESC LIMIT 1`, streamID).Scan(&current); err != nil {
		return err
	}
	if version == current {
		return ErrCurrentCalibration
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM calibrations WHERE stream_id = ? AND version = ?`, streamID, version)
	if err != nil {
		return err
	}
	if deleted, err := result.RowsAffected(); err != nil {
		return err
	} else if deleted == 0 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

// CleanupCalibrationVersions removes older records up to the previewed cutoff.
// The latest record always stays, including when the analyzer has work pending.
func (s *Store) CleanupCalibrationVersions(ctx context.Context, streamID string, beforeVersion int) (int64, error) {
	tx, err := s.beginCalibrationWrite(ctx, streamID)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `DELETE FROM calibrations WHERE stream_id = ? AND version < ?
		AND version < (SELECT MAX(version) FROM calibrations WHERE stream_id = ?)`, streamID, beforeVersion, streamID)
	if err != nil {
		return 0, err
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return deleted, tx.Commit()
}
