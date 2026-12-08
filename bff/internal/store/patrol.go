package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

var ErrPatrolConflict = errors.New("patrol state changed")

const patrolLease = 90 * time.Second

var patrolDeviceID = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)

func PatrolBinding(source string) (device, binding string) {
	u, err := url.Parse(source)
	if err != nil || u.Scheme != "xiaomi" || u.Hostname() == "" {
		return "", ""
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(query["did"]) != 1 || !patrolDeviceID.MatchString(query.Get("did")) {
		return "", ""
	}
	did := query.Get("did")
	if values := query["subdid"]; len(values) > 0 {
		if len(values) != 1 || !patrolDeviceID.MatchString(values[0]) {
			return "", ""
		}
		did = values[0]
	}
	sum := sha256.Sum256([]byte(source))
	return "xiaomi:" + did, hex.EncodeToString(sum[:])
}

type patrolQuerier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func patrolJSON(value any) string {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err) // Patrol records contain only JSON-native types.
	}
	return string(raw)
}

func readPatrolPlan(ctx context.Context, db patrolQuerier, id string) (PatrolPlan, error) {
	var p PatrolPlan
	var raw, device string
	var next int64
	err := db.QueryRowContext(ctx, `SELECT config, device_key, next_at FROM patrol_plans WHERE stream_id=?`, id).Scan(&raw, &device, &next)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &p)
		p.DeviceKey, p.NextAt = device, next
	}
	return p, err
}

func (s *Store) PatrolPlan(ctx context.Context, id string) (PatrolPlan, error) {
	return readPatrolPlan(ctx, s.db, id)
}

func (s *Store) SavePatrolPlan(ctx context.Context, p PatrolPlan) (PatrolPlan, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE patrol_plans SET revision=revision WHERE stream_id=?`, p.StreamID); err != nil {
		return p, err
	}
	old, err := readPatrolPlan(ctx, tx, p.StreamID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return p, err
	}
	if p.Revision != old.Revision {
		return p, ErrPatrolConflict
	}
	var source string
	if err := tx.QueryRowContext(ctx, `SELECT internal_rtsp_url FROM streams WHERE id=?`, p.StreamID).Scan(&source); err != nil {
		return p, err
	}
	if _, binding := PatrolBinding(source); binding != p.SourceHash {
		return p, ErrPatrolConflict
	}
	copiedViews := make(map[string]string)
	version := func(position *PatrolPosition, candidates []PatrolPosition) {
		position.ViewRef = ""
		position.Version = uuid.NewString()
		if !position.Reset && old.SourceHash == p.SourceHash && old.ProviderBinding == p.ProviderBinding {
			for _, prior := range candidates {
				sameRegion := prior.Region == nil && position.Region == nil ||
					prior.Region != nil && position.Region != nil && *prior.Region == *position.Region
				if prior.Token == position.Token && prior.Provider == position.Provider {
					if sameRegion {
						position.Version = prior.Version
					} else {
						copiedViews[position.Version] = prior.Version
					}
					break
				}
			}
		}
		position.Reset = false
	}
	version(&p.Home, []PatrolPosition{old.Home})
	for i := range p.Points {
		version(&p.Points[i], old.Points)
	}
	p.Revision++
	if p.Enabled {
		p.NextAt = time.Now().Add(time.Duration(p.Interval) * time.Second).UnixMilli()
		if old.Enabled && old.Interval == p.Interval {
			p.NextAt = old.NextAt
		}
	} else {
		p.NextAt = 0
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO patrol_plans(stream_id,revision,device_key,enabled,next_at,config)
	 VALUES(?,?,?,?,?,?) ON CONFLICT(stream_id) DO UPDATE SET revision=excluded.revision,device_key=excluded.device_key,
	 enabled=excluded.enabled,next_at=excluded.next_at,config=excluded.config WHERE patrol_plans.revision=?`,
		p.StreamID, p.Revision, p.DeviceKey, patrolBool(p.Enabled), p.NextAt, patrolJSON(p), old.Revision)
	if err := patrolChanged(res, err); err != nil {
		return p, err
	}
	for version, prior := range copiedViews {
		if _, err := tx.ExecContext(ctx, `INSERT INTO patrol_references(stream_id,version,view_ref,latest_ref,captured_at)
		 SELECT stream_id,?,view_ref,'',0 FROM patrol_references WHERE stream_id=? AND version=?`, version, p.StreamID, prior); err != nil {
			return p, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO patrol_alternate_views(stream_id,version,view_ref,captured_at)
		 SELECT stream_id,?,view_ref,captured_at FROM patrol_alternate_views WHERE stream_id=? AND version=?`, version, p.StreamID, prior); err != nil {
			return p, err
		}
	}
	if old.Enabled && !p.Enabled {
		if _, err := tx.ExecContext(ctx, `UPDATE patrol_runs SET stop_requested=1 WHERE stream_id=? AND phase<>'done'`, p.StreamID); err != nil {
			return p, err
		}
	}
	if err := prunePatrolReferences(ctx, tx, p); err != nil {
		return p, err
	}
	if err := tx.Commit(); err != nil {
		return p, err
	}
	return s.PatrolPlanWithViews(ctx, p.StreamID)
}

func patrolBool(value bool) int {
	if value {
		return 1
	}
	return 0
}

func patrolChanged(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrPatrolConflict
	}
	return err
}

func (s *Store) PatrolPlanWithViews(ctx context.Context, id string) (PatrolPlan, error) {
	p, err := s.PatrolPlan(ctx, id)
	if err != nil {
		return p, err
	}
	for i := -1; i < len(p.Points); i++ {
		point := &p.Home
		if i >= 0 {
			point = &p.Points[i]
		}
		err := s.db.QueryRowContext(ctx, `SELECT view_ref FROM patrol_references WHERE stream_id=? AND version=?`, id, point.Version).Scan(&point.ViewRef)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return p, err
		}
	}
	return p, nil
}

func (s *Store) DuePatrols(ctx context.Context, now int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT stream_id FROM patrol_plans WHERE enabled=1 AND next_at<=? ORDER BY next_at LIMIT 32`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) QueuePatrol(ctx context.Context, streamID, key string, now int64) (string, error) {
	scheduled := key == ""
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE patrol_plans SET revision=revision WHERE stream_id=?`, streamID); err != nil {
		return "", err
	}
	p, err := readPatrolPlan(ctx, tx, streamID)
	if err != nil {
		return "", err
	}
	trigger := "manual"
	if scheduled {
		if !p.Enabled || p.NextAt > now {
			return "", nil
		}
		trigger = "scheduled"
		key = trigger + ":" + strconv.FormatInt(p.NextAt, 10)
		if _, err := tx.ExecContext(ctx, `UPDATE patrol_plans SET next_at=? WHERE stream_id=?`, now+int64(p.Interval)*1000, streamID); err != nil {
			return "", err
		}
	} else {
		key = trigger + ":" + key
	}
	var id string
	err = tx.QueryRowContext(ctx, `SELECT id FROM patrol_runs WHERE stream_id=? AND trigger_key=?`, streamID, key).Scan(&id)
	if err == nil {
		return id, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	err = tx.QueryRowContext(ctx, `SELECT run_id FROM patrol_requests WHERE stream_id=? AND request_key=?`, streamID, key).Scan(&id)
	if err == nil {
		return id, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	// Every trigger and device-side manual takeover locks this same row.
	if _, err := tx.ExecContext(ctx, `INSERT INTO patrol_control(device_key) VALUES(?) ON CONFLICT(device_key) DO UPDATE SET device_key=excluded.device_key`, p.DeviceKey); err != nil {
		return "", err
	}
	var owner string
	var epoch, until int64
	if err := tx.QueryRowContext(ctx, `SELECT owner,epoch,lease_until FROM patrol_control WHERE device_key=?`, p.DeviceKey).Scan(&owner, &epoch, &until); err != nil {
		return "", err
	}
	phase, reason, returned := "queued", "", "pending"
	finished := int64(0)
	if owner != "" {
		var active, activeStream string
		err := tx.QueryRowContext(ctx, `SELECT id,stream_id FROM patrol_runs WHERE id=? AND phase<>'done'`, owner).Scan(&active, &activeStream)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if active != "" || until > now {
			if !scheduled {
				if active != "" && activeStream == streamID {
					// Remember this key even when the caller joined an already active run.
					if _, err := tx.ExecContext(ctx, `INSERT INTO patrol_requests(stream_id, request_key, run_id)
					 VALUES(?,?,?) ON CONFLICT(stream_id,request_key) DO NOTHING`, streamID, key, active); err != nil {
						return "", err
					}
					return active, tx.Commit()
				}
				return "", ErrPatrolConflict
			}
			phase, reason, returned, finished = "done", "device_busy", "not_required", now
		}
	}
	id = "patrol_" + uuid.NewString()
	if _, err := tx.ExecContext(ctx, `INSERT INTO patrol_runs
	 (id,stream_id,device_key,trigger_key,trigger_source,config,created_at,finished_at,phase,return_state,reason,epoch)
	 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, id, streamID, p.DeviceKey, key, trigger, patrolJSON(p), now, finished, phase, returned, reason, epoch+1); err != nil {
		return "", err
	}
	if phase == "queued" {
		if _, err := tx.ExecContext(ctx, `UPDATE patrol_control SET owner=?,epoch=epoch+1,lease_until=? WHERE device_key=?`,
			id, now+patrolLease.Milliseconds(), p.DeviceKey); err != nil {
			return "", err
		}
		for i := -1; i < len(p.Points); i++ {
			if _, err := tx.ExecContext(ctx, `INSERT INTO patrol_points(run_id,ordinal) VALUES(?,?)`, id, i); err != nil {
				return "", err
			}
		}
	}
	return id, tx.Commit()
}

const patrolRunColumns = `id,stream_id,device_key,trigger_source,config,created_at,finished_at,phase,return_state,
 calibration_state,reason,stop_requested,current_ordinal,epoch,worker`

func scanPatrolRun(row interface{ Scan(...any) error }) (PatrolRun, error) {
	var r PatrolRun
	var raw, device string
	var stop int
	err := row.Scan(&r.ID, &r.StreamID, &device, &r.Trigger, &raw, &r.CreatedAt, &r.FinishedAt, &r.Phase, &r.ReturnState,
		&r.Calibration, &r.Reason, &stop, &r.Current, &r.Epoch, &r.Worker)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &r.Plan)
		r.Plan.DeviceKey, r.Stop = device, stop != 0
	}
	return r, err
}

func (s *Store) PatrolRun(ctx context.Context, streamID, id string) (PatrolRun, error) {
	r, err := scanPatrolRun(s.db.QueryRowContext(ctx, `SELECT `+patrolRunColumns+` FROM patrol_runs WHERE stream_id=? AND id=?`, streamID, id))
	if err != nil {
		return r, err
	}
	r.Points, err = s.PatrolPoints(ctx, id, true)
	for _, point := range r.Points {
		if point.Ordinal >= 0 {
			r.Summary.add(point.Capture, point.Vision, point.ModelState, 1)
		}
	}
	return r, err
}

func (s *Store) PatrolHistory(ctx context.Context, stream, cursor, filter string, limit int) ([]PatrolRun, string, error) {
	query := `SELECT ` + patrolRunColumns + ` FROM patrol_runs r WHERE stream_id=?`
	args := []any{stream}
	if cursor != "" {
		var at int64
		if err := s.db.QueryRowContext(ctx, `SELECT created_at FROM patrol_runs WHERE stream_id=? AND id=?`, stream, cursor).Scan(&at); err != nil {
			return nil, "", err
		}
		query += ` AND (created_at<? OR (created_at=? AND id<?))`
		args = append(args, at, at, cursor)
	}
	switch filter {
	case "changed":
		query += ` AND EXISTS (SELECT 1 FROM patrol_points p WHERE p.run_id=r.id AND p.vision_state='changed')`
	case "failed":
		query += ` AND (reason<>'' OR EXISTS (SELECT 1 FROM patrol_points p WHERE p.run_id=r.id AND (p.capture_state='failed' OR p.vision_state='unclear')))`
	case "return_pending":
		query += ` AND return_state IN ('unconfirmed','awaiting_confirmation','pending','returning')`
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY created_at DESC,id DESC LIMIT ?`, append(args, limit+1)...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	out := make([]PatrolRun, 0, limit)
	for rows.Next() {
		r, err := scanPatrolRun(rows)
		if err != nil {
			return nil, "", err
		}
		out = append(out, r)
	}
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].ID
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, "", err
	}
	return out, next, s.loadPatrolSummaries(ctx, out)
}

func (s *Store) loadPatrolSummaries(ctx context.Context, runs []PatrolRun) error {
	if len(runs) == 0 {
		return nil
	}
	byID := make(map[string]*PatrolRunSummary, len(runs))
	args := make([]any, len(runs))
	slots := make([]string, len(runs))
	for i := range runs {
		id := runs[i].ID
		byID[id], args[i], slots[i] = &runs[i].Summary, id, "?"
	}
	rows, err := s.db.QueryContext(ctx, `SELECT run_id,capture_state,vision_state,model_state,COUNT(*)
	 FROM patrol_points WHERE ordinal>=0 AND run_id IN (`+strings.Join(slots, ",")+`)
	 GROUP BY run_id,capture_state,vision_state,model_state`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, capture, vision, model string
		var count int
		if err := rows.Scan(&id, &capture, &vision, &model, &count); err != nil {
			return err
		}
		byID[id].add(capture, vision, model, count)
	}
	return rows.Err()
}

func (s *Store) StopPatrol(ctx context.Context, streamID, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE patrol_runs SET stop_requested=1 WHERE stream_id=? AND id=? AND phase IN ('queued','capturing')`, streamID, id)
	return err
}

func (s *Store) ClaimPatrol(ctx context.Context, worker string, now int64) (PatrolRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PatrolRun{}, err
	}
	defer tx.Rollback()
	// Begin with a single write statement for SQLite and PostgreSQL alike.
	r, err := scanPatrolRun(tx.QueryRowContext(ctx, `UPDATE patrol_runs SET worker=?,lease_until=?
	 WHERE id=(SELECT id FROM patrol_runs WHERE phase<>'done' AND lease_until<=?
	 ORDER BY created_at,id LIMIT 1) AND lease_until<=? RETURNING `+patrolRunColumns, worker, now+patrolLease.Milliseconds(), now, now))
	if err != nil {
		return r, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE patrol_control SET epoch=epoch+1,lease_until=?
	 WHERE device_key=? AND owner=? AND epoch=?`, now+patrolLease.Milliseconds(), r.Plan.DeviceKey, r.ID, r.Epoch)
	if err != nil {
		return r, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return r, err
	}
	if n == 1 {
		r.Epoch++
		if _, err := tx.ExecContext(ctx, `UPDATE patrol_runs SET epoch=? WHERE id=?`, r.Epoch, r.ID); err != nil {
			return r, err
		}
	}
	return r, tx.Commit()
}

func (s *Store) PatrolOwnership(ctx context.Context, r PatrolRun, now int64) (owned, stop bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM patrol_control c WHERE c.device_key=r.device_key
	 AND c.owner=r.id AND c.epoch=r.epoch AND c.lease_until>?), r.stop_requested<>0 FROM patrol_runs r
	 WHERE r.id=? AND r.worker=? AND r.epoch=? AND r.lease_until>?`, now, r.ID, r.Worker, r.Epoch, now).Scan(&owned, &stop)
	return
}

func (s *Store) PatrolStep(ctx context.Context, r PatrolRun, phase string, ordinal int, windows []PatrolWindow) error {
	now := time.Now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE patrol_runs SET phase=?,current_ordinal=?,lease_until=?,
	 return_state=CASE WHEN ?='returning' THEN 'returning' ELSE return_state END
	 WHERE id=? AND worker=? AND epoch=? AND lease_until>? AND (?='returning' OR stop_requested=0)`,
		phase, ordinal, now+patrolLease.Milliseconds(), phase, r.ID, r.Worker, r.Epoch, now, phase)
	if err := patrolChanged(res, err); err != nil {
		return err
	}
	res, err = tx.ExecContext(ctx, `UPDATE patrol_control SET lease_until=? WHERE device_key=? AND owner=? AND epoch=? AND lease_until>?`,
		now+patrolLease.Milliseconds(), r.Plan.DeviceKey, r.ID, r.Epoch, now)
	if err := patrolChanged(res, err); err != nil {
		return err
	}
	for _, window := range windows {
		if _, err := tx.ExecContext(ctx, `INSERT INTO patrol_windows(run_id,stream_id,started_at,calibration_version,calibration_eligible)
		 VALUES(?,?,?,?,?) ON CONFLICT DO NOTHING`, r.ID, window.StreamID, now, window.Version, patrolBool(window.Eligible)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) FinishPatrol(ctx context.Context, r PatrolRun, returned, calibration, reason string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE patrol_runs SET phase='done',finished_at=?,return_state=?,calibration_state=?,reason=?,current_ordinal=-1
	 WHERE id=? AND worker=? AND epoch=? AND lease_until>?`, time.Now().UnixMilli(), returned, calibration, reason, r.ID, r.Worker, r.Epoch, time.Now().UnixMilli())
	if err := patrolChanged(res, err); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE patrol_control SET owner='',lease_until=0 WHERE device_key=? AND owner=? AND epoch=?`, r.Plan.DeviceKey, r.ID, r.Epoch); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE patrol_points SET capture_state='skipped',vision_state='skipped'
	 WHERE run_id=? AND capture_state='pending'`, r.ID); err != nil {
		return err
	}
	if err := refreshPatrolPins(ctx, tx, r.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM patrol_captures WHERE ref_id LIKE ?`, r.ID+"_%"); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) PatrolWindows(ctx context.Context, r PatrolRun) ([]PatrolWindow, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT stream_id,calibration_version,calibration_eligible<>0,ended_at FROM patrol_windows WHERE run_id=?`, r.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PatrolWindow
	for rows.Next() {
		var w PatrolWindow
		if err := rows.Scan(&w.StreamID, &w.Version, &w.Eligible, &w.EndedAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) PatrolViewBlocked(ctx context.Context, streamID string, observationMS int64) (bool, error) {
	var blocked bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM patrol_windows WHERE stream_id=? AND
	 (ended_at=0 OR (? >= started_at AND ? <= ended_at)))`, streamID, observationMS, observationMS).Scan(&blocked)
	return blocked, err
}

func (s *Store) ClosePatrolWindow(ctx context.Context, r PatrolRun, streamID string, version int) error {
	res, err := s.db.ExecContext(ctx, `UPDATE patrol_windows SET ended_at=? WHERE stream_id=? AND ended_at=0
	 AND EXISTS (SELECT 1 FROM patrol_control c WHERE c.device_key=? AND c.owner=? AND c.epoch=? AND c.lease_until>?)
	 AND run_id IN (SELECT id FROM patrol_runs WHERE device_key=?)
	 AND COALESCE((SELECT MAX(version) FROM calibrations WHERE stream_id=?),0)=?`,
		time.Now().UnixMilli(), streamID, r.Plan.DeviceKey, r.ID, r.Epoch, time.Now().UnixMilli(),
		r.Plan.DeviceKey, streamID, version)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err == nil && changed == 0 {
		return ErrPatrolConflict
	}
	return err
}

// Explicit user calibration can re-establish the view after an unverified return.
func (s *Store) ResolvePatrolWindows(ctx context.Context, streamID string, viewObservedAt int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE patrol_windows SET ended_at=? WHERE stream_id=? AND ended_at=0
	 AND NOT EXISTS (SELECT 1 FROM patrol_windows active JOIN patrol_runs r ON r.id=active.run_id
	  WHERE active.stream_id=? AND active.ended_at=0 AND (r.phase<>'done' OR r.finished_at>?))`,
		time.Now().UnixMilli(), streamID, streamID, viewObservedAt)
	return err
}

func PatrolFrameRef(runID string, ordinal int) string {
	return fmt.Sprintf("%s_%d", runID, ordinal+1)
}

func (s *Store) RenewPatrol(ctx context.Context, r PatrolRun) error {
	now := time.Now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE patrol_runs SET lease_until=? WHERE id=? AND worker=? AND epoch=? AND lease_until>? AND phase<>'done'`,
		now+patrolLease.Milliseconds(), r.ID, r.Worker, r.Epoch, now)
	if err := patrolChanged(res, err); err != nil {
		return err
	}
	res, err = tx.ExecContext(ctx, `UPDATE patrol_control SET lease_until=? WHERE device_key=? AND owner=? AND epoch=? AND lease_until>?`,
		now+patrolLease.Milliseconds(), r.Plan.DeviceKey, r.ID, r.Epoch, now)
	if err := patrolChanged(res, err); err != nil {
		return err
	}
	return tx.Commit()
}

// A previous unverified return can be resolved by a later verified visit if
// the original calibration still matches and no manual command intervened.
func (s *Store) OriginalPatrolWindow(ctx context.Context, streamID, device string) (PatrolWindow, error) {
	w := PatrolWindow{StreamID: streamID}
	err := s.db.QueryRowContext(ctx, `SELECT w.calibration_version,w.calibration_eligible<>0 AND c.manual_at<w.started_at
	 FROM patrol_windows w JOIN patrol_runs r ON r.id=w.run_id JOIN patrol_control c ON c.device_key=r.device_key
	 WHERE w.stream_id=? AND w.ended_at=0 AND r.device_key=? ORDER BY w.started_at LIMIT 1`, streamID, device).Scan(&w.Version, &w.Eligible)
	return w, err
}

func (s *Store) DisablePatrolPlan(ctx context.Context, streamID string, revision int64) (PatrolPlan, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PatrolPlan{}, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE patrol_plans SET enabled=0,next_at=0,revision=revision+1 WHERE stream_id=? AND revision=?`, streamID, revision)
	if err := patrolChanged(res, err); err != nil {
		return PatrolPlan{}, err
	}
	plan, err := readPatrolPlan(ctx, tx, streamID)
	if err != nil {
		return plan, err
	}
	plan.Revision, plan.Enabled, plan.NextAt = revision+1, false, 0
	if _, err := tx.ExecContext(ctx, `UPDATE patrol_plans SET config=? WHERE stream_id=?`, patrolJSON(plan), streamID); err != nil {
		return plan, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE patrol_runs SET stop_requested=1 WHERE stream_id=? AND phase<>'done'`, streamID); err != nil {
		return plan, err
	}
	if err := tx.Commit(); err != nil {
		return plan, err
	}
	return s.PatrolPlanWithViews(ctx, streamID)
}
