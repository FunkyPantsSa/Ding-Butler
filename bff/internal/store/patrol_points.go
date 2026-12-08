package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const patrolPointColumns = `ordinal,capture_state,vision_state,model_state,image_ref,previous_ref,result`

func scanPatrolPoint(row interface{ Scan(...any) error }, withExpiry bool) (PatrolPoint, error) {
	var p, state PatrolPoint
	var raw string
	fields := []any{&state.Ordinal, &state.Capture, &state.Vision, &state.ModelState, &state.ImageRef, &state.PreviousRef, &raw}
	if withExpiry {
		fields = append(fields, &state.ImageExpired, &state.PreviousExpired)
	}
	if err := row.Scan(fields...); err != nil {
		return p, err
	}
	err := json.Unmarshal([]byte(raw), &p)
	p.Ordinal, p.Capture, p.Vision, p.ModelState = state.Ordinal, state.Capture, state.Vision, state.ModelState
	p.ImageRef, p.PreviousRef = state.ImageRef, state.PreviousRef
	p.ImageExpired, p.PreviousExpired = state.ImageExpired, state.PreviousExpired
	return p, err
}

func (s *Store) PatrolPoints(ctx context.Context, id string, expiry bool) ([]PatrolPoint, error) {
	columns := patrolPointColumns
	if expiry {
		columns += `,image_ref<>'' AND NOT EXISTS(SELECT 1 FROM media_refs m WHERE m.ref_id=p.image_ref),
		 previous_ref<>'' AND NOT EXISTS(SELECT 1 FROM media_refs m WHERE m.ref_id=p.previous_ref)`
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM patrol_points p WHERE run_id=? ORDER BY ordinal`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PatrolPoint
	for rows.Next() {
		p, err := scanPatrolPoint(rows, expiry)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) PatrolCapture(ctx context.Context, r PatrolRun, ordinal int) (PatrolPoint, error) {
	var result PatrolPoint
	var raw string
	ref := PatrolFrameRef(r.ID, ordinal)
	err := s.db.QueryRowContext(ctx, `SELECT metadata FROM patrol_captures WHERE ref_id=?`, ref).Scan(&raw)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &result)
		result.ImageRef, result.Ordinal = ref, ordinal
	}
	return result, err
}

func (s *Store) SavePatrolCapture(ctx context.Context, r PatrolRun, p PatrolPoint) error {
	res, err := s.db.ExecContext(ctx, `UPDATE patrol_points SET capture_state=?,vision_state=?,model_state=?,image_ref=?,previous_ref=?,result=?
	 WHERE run_id=? AND ordinal=? AND EXISTS (SELECT 1 FROM patrol_runs WHERE id=? AND worker=? AND epoch=? AND phase<>'done')`,
		p.Capture, p.Vision, p.ModelState, p.ImageRef, p.PreviousRef, patrolJSON(p), r.ID, p.Ordinal, r.ID, r.Worker, r.Epoch)
	return patrolChanged(res, err)
}

func refreshPatrolPins(ctx context.Context, tx *Transaction, id string) error {
	_, err := tx.ExecContext(ctx, `UPDATE media_refs SET kind=CASE WHEN
	 EXISTS(SELECT 1 FROM patrol_references t WHERE t.view_ref=media_refs.ref_id OR t.latest_ref=media_refs.ref_id)
	 OR EXISTS(SELECT 1 FROM patrol_alternate_views t WHERE t.view_ref=media_refs.ref_id)
	 OR EXISTS(SELECT 1 FROM patrol_points p JOIN patrol_runs r ON r.id=p.run_id
	  WHERE (p.image_ref=media_refs.ref_id OR p.previous_ref=media_refs.ref_id) AND
	   (r.phase<>'done' OR p.vision_state='pending' OR p.model_state='pending'))
	 THEN 'patrol_protected' ELSE 'patrol' END WHERE kind IN ('patrol','patrol_protected')
	 AND (ref_id IN (SELECT image_ref FROM patrol_points WHERE run_id=? UNION SELECT previous_ref FROM patrol_points WHERE run_id=?)
	 OR ref_id LIKE ?)`, id, id, id+"_%")
	return err
}

func prunePatrolReferences(ctx context.Context, tx *Transaction, plan PatrolPlan) error {
	var busy bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM patrol_runs r WHERE r.stream_id=?
	 AND (r.phase<>'done' OR EXISTS(SELECT 1 FROM patrol_points p WHERE p.run_id=r.id AND p.vision_state='pending')))`,
		plan.StreamID).Scan(&busy)
	if err != nil || busy {
		return err
	}
	query := `DELETE FROM patrol_references WHERE stream_id=? AND version NOT IN (?`
	args := []any{plan.StreamID, plan.Home.Version}
	for _, position := range plan.Points {
		query += ",?"
		args = append(args, position.Version)
	}
	if _, err := tx.ExecContext(ctx, query+")", args...); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE media_refs SET kind='patrol' WHERE stream_id=? AND kind='patrol_protected'
	 AND NOT EXISTS(SELECT 1 FROM patrol_references t WHERE t.view_ref=media_refs.ref_id OR t.latest_ref=media_refs.ref_id)
	 AND NOT EXISTS(SELECT 1 FROM patrol_alternate_views t WHERE t.view_ref=media_refs.ref_id)
	 AND NOT EXISTS(SELECT 1 FROM patrol_points p JOIN patrol_runs r ON r.id=p.run_id
	  WHERE (p.image_ref=media_refs.ref_id OR p.previous_ref=media_refs.ref_id) AND
	   (r.phase<>'done' OR p.vision_state='pending' OR p.model_state='pending'))`, plan.StreamID)
	return err
}

type PatrolReference struct {
	View, Latest   string
	CapturedAt     int64
	ViewCapturedAt int64
	Alternate      string
}

func (s *Store) PatrolReference(ctx context.Context, streamID, version string) (PatrolReference, error) {
	return readPatrolReference(ctx, s.db, streamID, version)
}

func readPatrolReference(ctx context.Context, db patrolQuerier, streamID, version string) (PatrolReference, error) {
	var p PatrolReference
	err := db.QueryRowContext(ctx, `SELECT r.view_ref,r.latest_ref,r.captured_at,COALESCE(m.start_wall_ms,0),COALESCE(a.view_ref,'')
	 FROM patrol_references r LEFT JOIN media_refs m ON m.ref_id=r.view_ref
	 LEFT JOIN patrol_alternate_views a ON a.stream_id=r.stream_id AND a.version=r.version
	 WHERE r.stream_id=? AND r.version=?`,
		streamID, version).Scan(&p.View, &p.Latest, &p.CapturedAt, &p.ViewCapturedAt, &p.Alternate)
	return p, err
}

func (s *Store) ConfirmPatrolView(ctx context.Context, streamID, runID string, ordinal int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE patrol_plans SET revision=revision WHERE stream_id=?`, streamID); err != nil {
		return err
	}
	plan, err := readPatrolPlan(ctx, tx, streamID)
	if err != nil {
		return err
	}
	run, err := scanPatrolRun(tx.QueryRowContext(ctx, `SELECT `+patrolRunColumns+` FROM patrol_runs WHERE stream_id=? AND id=?`, streamID, runID))
	if err != nil {
		return err
	}
	if ordinal < -1 || ordinal >= len(run.Plan.Points) || run.Phase != "done" || run.Reason == "manual_takeover" {
		return ErrPatrolConflict
	}
	version := run.Position(ordinal).Version
	current := plan.Home.Version == version && ordinal == -1
	for _, position := range plan.Points {
		current = current || ordinal >= 0 && position.Version == version
	}
	if !current {
		return ErrPatrolConflict
	}
	p, err := scanPatrolPoint(tx.QueryRowContext(ctx, `SELECT `+patrolPointColumns+` FROM patrol_points WHERE run_id=? AND ordinal=?`, runID, ordinal), false)
	if err != nil {
		return err
	}
	if p.Vision == "reference" || p.Vision == "verified" {
		return nil
	}
	alternate := p.Capture == "captured" && p.Vision == "unclear" && p.Reason == "position_unconfirmed" &&
		(p.Comparison.Reason == "infrared_switch" || p.Comparison.Reason == "alignment_failed")
	if (p.Vision != "awaiting_confirmation" && !alternate) || p.ImageRef == "" {
		return ErrPatrolConflict
	}
	res, err := tx.ExecContext(ctx, `UPDATE media_refs SET kind='patrol_protected' WHERE ref_id=?`, p.ImageRef)
	if err := patrolChanged(res, err); err != nil {
		return err
	}
	if alternate {
		res, err = tx.ExecContext(ctx, `INSERT INTO patrol_alternate_views(stream_id,version,view_ref,captured_at)
		 VALUES(?,?,?,?) ON CONFLICT(stream_id,version) DO UPDATE SET view_ref=excluded.view_ref,captured_at=excluded.captured_at
		 WHERE patrol_alternate_views.captured_at<excluded.captured_at`, streamID, version, p.ImageRef, p.Frame.CapturedAt)
		if err := patrolChanged(res, err); err != nil {
			return err
		}
		if ordinal >= 0 {
			if _, err := tx.ExecContext(ctx, `UPDATE patrol_references SET latest_ref=?,captured_at=?
			 WHERE stream_id=? AND version=? AND captured_at<?`, p.ImageRef, p.Frame.CapturedAt, streamID, version, p.Frame.CapturedAt); err != nil {
				return err
			}
		}
		p.PreviousRef, p.PreviousAt, p.Comparison = "", 0, PatrolComparison{}
	} else {
		res, err = tx.ExecContext(ctx, `INSERT INTO patrol_references(stream_id,version,view_ref,latest_ref,captured_at)
		 VALUES(?,?,?,?,?) ON CONFLICT(stream_id,version) DO NOTHING`, streamID, version, p.ImageRef, p.ImageRef, p.Frame.CapturedAt)
		if err := patrolChanged(res, err); err != nil {
			return err
		}
	}
	state := "reference"
	if ordinal == -1 {
		state = "verified"
		if _, err := tx.ExecContext(ctx, `UPDATE patrol_runs SET return_state='confirmed_by_user',reason=CASE WHEN reason='return_unconfirmed' THEN '' ELSE reason END
		 WHERE id=? AND return_state IN ('awaiting_confirmation','unconfirmed')`, runID); err != nil {
			return err
		}
	}
	p.Reason = ""
	if _, err := tx.ExecContext(ctx, `UPDATE patrol_points SET vision_state=?,previous_ref=?,result=? WHERE run_id=? AND ordinal=?`, state, p.PreviousRef, patrolJSON(p), runID, ordinal); err != nil {
		return err
	}
	if alternate {
		if err := prunePatrolReferences(ctx, tx, plan); err != nil {
			return err
		}
	}
	return tx.Commit()
}

type PatrolTask struct {
	Run   PatrolRun
	Point PatrolPoint
}

func (s *Store) ClaimPatrolAnalysis(ctx context.Context, worker string, model bool) (PatrolTask, error) {
	now := time.Now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PatrolTask{}, err
	}
	defer tx.Rollback()
	condition := `p.vision_state='pending' AND p.capture_state='captured' AND NOT EXISTS (
	 SELECT 1 FROM patrol_runs older WHERE older.stream_id=r.stream_id AND
	  (older.created_at<r.created_at OR (older.created_at=r.created_at AND older.id<r.id))
	  AND (older.phase<>'done' OR EXISTS(SELECT 1 FROM patrol_points prev WHERE prev.run_id=older.id AND prev.vision_state='pending')))`
	if model {
		condition = `p.model_state='pending' AND p.vision_state='changed'`
	}
	var runID string
	var ordinal int
	err = tx.QueryRowContext(ctx, `UPDATE patrol_points SET worker=?,lease_until=? WHERE (run_id,ordinal)=
	 (SELECT p.run_id,p.ordinal FROM patrol_points p JOIN patrol_runs r ON r.id=p.run_id
	 WHERE p.ordinal>=0 AND p.lease_until<=? AND r.phase='done' AND `+condition+`
	 ORDER BY r.created_at,r.id,p.ordinal LIMIT 1) AND lease_until<=? RETURNING run_id,ordinal`,
		worker, now+patrolLease.Milliseconds(), now, now).Scan(&runID, &ordinal)
	if err != nil {
		return PatrolTask{}, err
	}
	run, err := scanPatrolRun(tx.QueryRowContext(ctx, `SELECT `+patrolRunColumns+` FROM patrol_runs WHERE id=?`, runID))
	if err != nil {
		return PatrolTask{}, err
	}
	p, err := scanPatrolPoint(tx.QueryRowContext(ctx, `SELECT `+patrolPointColumns+` FROM patrol_points WHERE run_id=? AND ordinal=?`, runID, ordinal), false)
	if err != nil {
		return PatrolTask{}, err
	}
	return PatrolTask{Run: run, Point: p}, tx.Commit()
}

func (s *Store) CompletePatrolAnalysis(ctx context.Context, task PatrolTask, worker string, advance, model bool) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	run, p := task.Run, task.Point
	// Serialize reference and plan changes before committing the comparison.
	if _, err := tx.ExecContext(ctx, `UPDATE patrol_plans SET revision=revision WHERE stream_id=?`, run.StreamID); err != nil {
		return err
	}
	if p.ModelState == "pending" && !model {
		if _, err := tx.ExecContext(ctx, `INSERT INTO settings(key,value_json,updated_at) VALUES('patrol:model_queue','0',0)
		 ON CONFLICT(key) DO UPDATE SET value_json=excluded.value_json`); err != nil {
			return err
		}
		var queued int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM patrol_points WHERE model_state='pending'`).Scan(&queued); err != nil {
			return err
		}
		if queued >= 12 {
			p.ModelState, p.Model = "skipped", PatrolModel{State: "skipped", Reason: "model_queue_full"}
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE patrol_points SET vision_state=?,model_state=?,previous_ref=?,result=?,worker='',lease_until=0
	 WHERE run_id=? AND ordinal=? AND worker=? AND lease_until>?`, p.Vision, p.ModelState, p.PreviousRef, patrolJSON(p), run.ID, p.Ordinal, worker, time.Now().UnixMilli())
	if err := patrolChanged(res, err); err != nil {
		return err
	}
	if advance {
		referenceColumn := "latest_ref"
		if run.Plan.FixedReference() {
			referenceColumn = "view_ref"
		}
		res, err := tx.ExecContext(ctx, `UPDATE patrol_references SET latest_ref=?,captured_at=?
		 WHERE stream_id=? AND version=? AND `+referenceColumn+`=? AND captured_at<?`, p.ImageRef, p.Frame.CapturedAt, run.StreamID,
			run.Position(p.Ordinal).Version, p.PreviousRef, p.Frame.CapturedAt)
		if err := patrolChanged(res, err); err != nil {
			return fmt.Errorf("advance patrol reference: %w", err)
		}
	}
	if err := refreshPatrolPins(ctx, tx, run.ID); err != nil {
		return err
	}
	plan, err := readPatrolPlan(ctx, tx, run.StreamID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err == nil {
		if err := prunePatrolReferences(ctx, tx, plan); err != nil {
			return err
		}
	}
	return tx.Commit()
}
