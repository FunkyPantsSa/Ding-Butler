package recorder

import (
	"path"
	"time"
)

// SnapshotPurpose separates calibration base images from ordinary snapshots
// and event evidence before either the local or object-storage write.
type SnapshotPurpose string

const (
	SnapshotDefault     SnapshotPurpose = "snapshot"
	SnapshotCalibration SnapshotPurpose = "calibration"
	SnapshotEvent       SnapshotPurpose = "event"
)

// Keep archive hours in Beijing time even when the service runs in a UTC
// container. A fixed zone avoids requiring a system timezone database.
var archiveLocation = time.FixedZone("Asia/Shanghai", 8*60*60)

func archivedMediaPath(category, streamID, filename string, capturedAt time.Time) string {
	return path.Join(category, capturedAt.In(archiveLocation).Format("2006/01/02/15"), streamID, filename)
}
