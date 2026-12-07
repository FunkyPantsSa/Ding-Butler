package recorder

import "context"

// MediaReferenced protects every persisted media reference, even an expired
// reference. Database outages/missing shared tables fail closed in the caller.
func (r *Recorder) MediaReferenced(ctx context.Context, key string) (bool, error) {
	var referenced bool
	err := r.db.QueryRowContext(ctx, r.bind(`SELECT
		EXISTS (SELECT 1 FROM media_archive_jobs WHERE path = ?) OR
		EXISTS (SELECT 1 FROM media_refs WHERE path = ?) OR
		EXISTS (SELECT 1 FROM segments WHERE path = ?) OR
		EXISTS (SELECT 1 FROM segment_archives WHERE object_key = ?) OR
		EXISTS (SELECT 1 FROM calibrations c LEFT JOIN media_refs m
		ON c.snapshot_ref = m.ref_id OR c.snapshot_ref = '/api/media/' || m.ref_id
		WHERE c.snapshot_ref = ? OR m.path = ?)`), key, key, key, key, key, key).Scan(&referenced)
	return referenced, err
}
