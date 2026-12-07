package recorder

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestRecordingProcessingPersistsAndRestartsOnlyRecordingWorker(t *testing.T) {
	r, _ := newTestRecorder(t)
	ctx := context.Background()
	r.EnsureStream(ctx, "cam1", "mock://cam1", true)
	r.mu.Lock()
	old := r.streamState["cam1"]
	r.mu.Unlock()
	request := RecordingProcessing{SegmentSeconds: 60, VideoMode: "h264"}
	if err := r.SetRecordingProcessing(ctx, request); err != nil {
		t.Fatal(err)
	}
	select {
	case <-old.done:
	case <-time.After(3 * time.Second):
		t.Fatal("previous recording worker did not stop")
	}
	r.mu.Lock()
	replacement := r.streamState["cam1"]
	r.mu.Unlock()
	if replacement.done == old.done || replacement.ctx.Err() != nil {
		t.Fatal("recording worker was not replaced")
	}
	if err := r.SetRecordingProcessing(ctx, request); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	same := r.streamState["cam1"].done == replacement.done
	r.mu.Unlock()
	if !same {
		t.Fatal("saving unchanged settings reset the recorder again")
	}
	if err := r.SetRecordingProcessing(ctx, RecordingProcessing{SegmentSeconds: 121, VideoMode: "original"}); !errors.Is(err, ErrRecordingProcessing) {
		t.Fatalf("invalid duration returned %v", err)
	}
	root := r.dataRoot()
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(filepath.Join(root, "media.db"), filepath.Join(root, "segments"), filepath.Join(root, "snapshots"), filepath.Join(root, "clips"), 5, 120, true, "")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := reopened.RecordingProcessing(); got != request {
		t.Fatalf("settings after reopening = %+v, want %+v", got, request)
	}
}

func TestRecordingProcessingKeepsUnknownVideoInOriginalMode(t *testing.T) {
	if got := chooseRecordingTracks(recordingTracks{}, "original", false); got.video != "copy" {
		t.Fatalf("unknown video was not copied in original mode: %+v", got)
	}
	if got := chooseRecordingTracks(recordingTracks{video: "hevc", aac: true}, "h264", true); got.video != "transcode" || !got.aac {
		t.Fatalf("compatibility mode did not select H.264 conversion: %+v", got)
	}
	if got := chooseRecordingTracks(recordingTracks{video: "hevc"}, "original", false); got.video != "hevc" {
		t.Fatalf("original mode lost the HEVC codec: %+v", got)
	}
}
