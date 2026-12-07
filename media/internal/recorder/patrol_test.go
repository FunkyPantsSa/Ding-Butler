package recorder

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPatrolOutputStartsAtDecodedKeyframe(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clip := filepath.Join(t.TempDir(), "gop.mkv")
	output, err := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=96x64:rate=5", "-frames:v", "15",
		"-c:v", "mpeg4", "-g", "5", "-bf", "0", "-threads", "1", clip).CombinedOutput()
	if err != nil {
		t.Fatalf("encode fixture: %v: %s", err, output)
	}
	// Start the sampler inside a GOP while leaving the decoder able to
	// process those frames. Only the decoded keyframe may open output.
	output, err = exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-i", clip,
		"-vf", "trim=start_frame=2,showinfo@before,"+patrolKeyframeFilter+",showinfo@after",
		"-f", "null", "-").CombinedOutput()
	if err != nil {
		t.Fatalf("sample fixture: %v: %s", err, output)
	}
	var input, sampled []string
	for _, line := range strings.Split(string(output), "\n") {
		if !strings.Contains(line, "iskey:") {
			continue
		}
		if strings.Contains(line, "showinfo@before") {
			input = append(input, line)
		}
		if strings.Contains(line, "showinfo@after") {
			sampled = append(sampled, line)
		}
	}
	if len(input) == 0 || !strings.Contains(input[0], "iskey:0") {
		t.Fatal("fixture must pass an inter frame to the sampler first")
	}
	if len(sampled) < 2 || !strings.Contains(sampled[0], "iskey:1") || !strings.Contains(sampled[1], "iskey:0") {
		t.Fatalf("sampler must wait for a keyframe and keep later inter frames: %v", sampled)
	}
}

func TestPatrolSamplesExcludeBufferedAndInvalidFrames(t *testing.T) {
	jpg, err := RenderSyntheticFrame("fixture", time.Unix(10, 0), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var data bytes.Buffer
	writer := multipart.NewWriter(&data)
	for i := range 9 {
		part, err := writer.CreatePart(textproto.MIMEHeader{"Content-Type": {"image/jpeg"}})
		if err != nil {
			t.Fatal(err)
		}
		frame := jpg
		if i == 4 {
			frame = []byte("corrupt")
		}
		if _, err := part.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	base := time.Now()
	arrivals := []int{0, 10, 30, 400, 800, 810, 830, 1200, 1250}
	i := 0
	frames, err := readPatrolFrames(multipart.NewReader(bytes.NewReader(data.Bytes()), writer.Boundary()), func() time.Time {
		at := base.Add(time.Duration(arrivals[i]) * time.Millisecond)
		i++
		return at
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 3 || frames[0].Sequence != 4 || frames[1].Sequence != 6 || frames[2].Sequence != 8 {
		t.Fatalf("buffered, first-GOP, or bad frame was accepted: sequences %d/%d/%d", frames[0].Sequence, frames[1].Sequence, frames[2].Sequence)
	}
	fresh := func() ([]PatrolFrame, error) {
		clock := base
		return readPatrolFrames(multipart.NewReader(bytes.NewReader(data.Bytes()), writer.Boundary()), func() time.Time {
			clock = clock.Add(400 * time.Millisecond)
			return clock
		})
	}
	reconnected, err := fresh()
	if err != nil || reconnected[0].Session == frames[0].Session || reconnected[0].Sequence != 2 {
		t.Fatalf("reconnect reused old session or sequence: %v", err)
	}
}

func TestPatrolDeviceFenceChecksStopManualAndEpoch(t *testing.T) {
	dir := t.TempDir()
	r, err := New(filepath.Join(dir, "media.db"), filepath.Join(dir, "segments"), filepath.Join(dir, "snapshots"), filepath.Join(dir, "clips"), 60, 120, false, "")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx := context.Background()
	schema, err := os.ReadFile("../../../bff/migrations/001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.db.ExecContext(ctx, string(schema)); err != nil {
		t.Fatal(err)
	}
	runID := "patrol_" + uuid.NewString()
	lease := time.Now().Add(time.Minute).UnixMilli()
	for _, query := range []struct {
		text string
		args []any
	}{
		{`INSERT INTO patrol_control(device_key,owner,epoch,lease_until) VALUES('xiaomi:shared',?,6,?)`, []any{runID, lease}},
		{`INSERT INTO patrol_runs(id,stream_id,device_key,trigger_key,trigger_source,config,created_at,phase,epoch,current_ordinal,lease_until)
		VALUES(?,'cam','xiaomi:shared','key','manual','{}',1,'capturing',6,0,?)`, []any{runID, lease}},
	} {
		if _, err := r.db.ExecContext(ctx, query.text, query.args...); err != nil {
			t.Fatal(err)
		}
	}
	command := PatrolCommand{RunID: runID, Epoch: 6, Ordinal: 0}
	const device = "xiaomi:shared"
	if !r.PatrolCommandAllowed(ctx, device, "cam", command, false) || r.PatrolCommandAllowed(ctx, device, "other", command, false) {
		t.Fatal("valid device command rejected or a different stream admitted")
	}
	if _, err := r.db.ExecContext(ctx, `UPDATE patrol_runs SET stop_requested=1 WHERE id=?`, runID); err != nil {
		t.Fatal(err)
	}
	if r.PatrolCommandAllowed(ctx, device, "cam", command, false) || !r.PatrolCommandAllowed(ctx, device, "cam", command, true) {
		t.Fatal("stop didn't distinguish movement from collecting already accepted evidence")
	}
	if _, err := r.db.ExecContext(ctx, `UPDATE patrol_runs SET phase='returning',current_ordinal=-1 WHERE id=?`, runID); err != nil {
		t.Fatal(err)
	}
	command.Ordinal = -1
	if !r.PatrolCommandAllowed(ctx, device, "cam", command, false) {
		t.Fatal("stop prevented return")
	}
	oldManual, err := r.TakeOverPatrol(ctx, device)
	if err != nil {
		t.Fatal(err)
	}
	newManual, err := r.TakeOverPatrol(ctx, device)
	if err != nil {
		t.Fatal(err)
	}
	r.ReleaseManualPatrol(ctx, device, oldManual)
	if r.PatrolCommandAllowed(ctx, device, "cam", command, false) || r.ManualPatrolAllowed(ctx, device, oldManual) ||
		!r.ManualPatrolAllowed(ctx, device, newManual) {
		t.Fatal("manual takeover allowed a queued stale command or released newer ownership")
	}
	r.ReleaseManualPatrol(ctx, device, newManual)
	if r.PatrolCommandAllowed(ctx, device, "cam", command, false) {
		t.Fatal("old automatic command was revived by manual release")
	}
}
