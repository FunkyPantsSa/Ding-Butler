package recorder

import (
	"context"
	"path"
	"strings"
	"testing"
	"time"
)

func TestExportClipWithLongStreamID(t *testing.T) {
	r, st := newTestRecorder(t)
	streamID := strings.Repeat("a", 200)
	before := time.Now()
	clipID, key, _, err := r.ExportClip(context.Background(), streamID, 3000, 4000, 1000, 1000)
	if err != nil {
		t.Fatalf("export for a stream ID that fits a directory component: %v", err)
	}
	assertDatedMediaPath(t, key, "images/clip-previews", streamID, ".jpg", before, time.Now())
	if path.Base(key) != clipID+".jpg" {
		t.Fatalf("clip ID %q does not match path %q", clipID, key)
	}
	assertStoredContent(t, r, st, key)
}
