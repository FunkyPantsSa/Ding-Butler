package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/ding-butler/mi-butler/bff/migrations"
	"google.golang.org/grpc"
)

type qqSnapshotSigner struct {
	mediav1.MediaServiceClient
	url string
}

func (s qqSnapshotSigner) SignMediaURL(_ context.Context, req *mediav1.SignMediaURLRequest, _ ...grpc.CallOption) (*mediav1.SignedURL, error) {
	if req.Path != "snapshots/test.png" {
		return nil, fmt.Errorf("unexpected snapshot path")
	}
	return &mediav1.SignedURL{Url: s.url}, nil
}

type qqSnapshotPaths struct {
	mediav1.MediaServiceClient
	paths map[string]string
}

func (s qqSnapshotPaths) SignMediaURL(_ context.Context, req *mediav1.SignMediaURLRequest, _ ...grpc.CallOption) (*mediav1.SignedURL, error) {
	return &mediav1.SignedURL{Url: s.paths[req.Path]}, nil
}

func TestQQReadSnapshotUsesConfiguredVariant(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for _, ref := range []store.MediaRef{
		{RefID: "ref_snap_evt", BusinessEventID: "evt", Kind: "snapshot", Path: "snapshots/raw.png"},
		{RefID: "ref_snap_boxed_evt", BusinessEventID: "evt", Kind: "annotated_snapshot", Path: "snapshots/boxed.png"},
	} {
		if err := st.InsertMediaRef(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := qqTestImage()
	if err != nil {
		t.Fatal(err)
	}
	boxed := append(bytes.Clone(raw), 0)
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/files/raw.png":
			_, _ = w.Write(raw)
		case "/files/boxed.png":
			_, _ = w.Write(boxed)
		default:
			http.NotFound(w, r)
		}
	}))
	defer media.Close()
	paths := map[string]string{"snapshots/raw.png": "/files/raw.png", "snapshots/boxed.png": "/files/boxed.png"}
	worker := NewWorker(st).WithSnapshotSource(qqSnapshotPaths{paths: paths}, media.URL)
	if got := worker.readAlertSnapshot(ctx, "evt", false); !bytes.Equal(got, raw) {
		t.Fatal("unannotated setting did not select raw snapshot")
	}
	if got := worker.readAlertSnapshot(ctx, "evt", true); !bytes.Equal(got, boxed) {
		t.Fatal("annotation setting did not select boxed snapshot")
	}
	paths["snapshots/boxed.png"] = "/files/missing.png"
	if got := worker.readAlertSnapshot(ctx, "evt", true); !bytes.Equal(got, raw) {
		t.Fatal("unavailable annotation did not fall back to raw snapshot")
	}
}

func TestNewAlertPageAndQQUseIdenticalSnapshotBytes(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	raw, err := qqTestImage()
	if err != nil {
		t.Fatal(err)
	}
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(raw) }))
	defer media.Close()
	worker := NewWorker(st).WithSnapshotSource(qqSnapshotPaths{paths: map[string]string{"images/events/frame.jpg": "/files/images/events/frame.jpg"}}, media.URL)
	for _, variant := range []struct {
		id, kind string
		box      bool
		wantDraw bool
	}{
		{"matched", store.MatchedSnapshotKind, true, true},
		{"plain", store.MatchedSnapshotKind, false, false},
		{"unmatched", "snapshot", true, false},
	} {
		evt := store.BusinessEvent{ID: variant.id, StreamID: "cam1", EventType: "fire", Severity: "high", Status: "open", DedupKey: variant.id,
			TriggerEvidence: map[string]any{"snapshot": store.AlertSnapshotEvidence{
				DetectionID: "trigger", BBox: &store.BBox{X: 0.1, Y: 0.2, W: 0.3, H: 0.4}, Type: "FIRE", WithBox: variant.box,
			}}}
		if _, err := st.InsertBusinessEvent(ctx, evt); err != nil {
			t.Fatal(err)
		}
		if err := st.InsertMediaRef(ctx, store.MediaRef{RefID: "ref_snap_" + evt.ID, BusinessEventID: evt.ID, StreamID: evt.StreamID, Kind: variant.kind, Path: "images/events/frame.jpg"}); err != nil {
			t.Fatal(err)
		}
		page := worker.snapshots.ReadForPage(ctx, evt.ID)
		qq := worker.readAlertSnapshot(ctx, evt.ID, !variant.box)
		if len(page) == 0 || !bytes.Equal(page, qq) || bytes.Equal(page, raw) == variant.wantDraw {
			t.Fatalf("%s snapshot mismatch, page=%d bytes, QQ=%d bytes, want annotation=%t", variant.id, len(page), len(qq), variant.wantDraw)
		}
	}
}

func TestQQImagesUseOfficialUploadAndMediaMessage(t *testing.T) {
	ctx := context.Background()
	png, err := qqTestImage()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.InsertMediaRef(ctx, store.MediaRef{RefID: "ref_snap_evt", BusinessEventID: "evt", StreamID: "cam1", Kind: "snapshot", Path: "snapshots/test.png"}); err != nil {
		t.Fatal(err)
	}
	_, err = st.InsertBusinessEvent(ctx, store.BusinessEvent{
		ID: "evt", StreamID: "cam1", EventType: "cat_zone", DedupKey: "evt", DetectionEventIDs: []string{"det-evt"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.InsertDetectionEvent(ctx, store.DetectionEventRow{
		EventID: "det-evt", StreamID: "cam1", Type: "PET", BBoxJSON: `{"x":0.125,"y":0.25,"w":0.5,"h":0.5}`,
	}); err != nil {
		t.Fatal(err)
	}
	target := QQSettings{AppID: "12345", AppSecret: "test-qq-app-secret", TargetType: "group", TargetOpenID: "GROUP_OPENID", IncludeSnapshot: true}
	for _, tt := range []struct {
		name, field, event, expectedScope       string
		alterTarget, image, rejectUpload, boxes bool
	}{
		{"synthetic test", "qq_image_test_target", "no-camera", "groups", false, true, false, false},
		{"signed snapshot", "qq_snapshot_target", "evt", "users", false, true, false, false},
		{"stored detection is drawn on snapshot", "qq_snapshot_target", "evt", "groups", false, true, false, true},
		{"missing snapshot falls back to text", "qq_snapshot_target", "missing", "groups", false, false, false, false},
		{"changed target only gets text", "qq_snapshot_target", "evt", "groups", true, false, false, false},
		{"rejected upload falls back to text", "qq_snapshot_target", "evt", "groups", false, false, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			calls := make(chan string, 4)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls <- r.URL.Path
				switch r.URL.Path {
				case "/app/getAppAccessToken":
					fmt.Fprint(w, `{"access_token":"test-token","expires_in":7200}`)
				case "/v2/" + tt.expectedScope + "/GROUP_OPENID/files":
					var body struct {
						Type   int    `json:"file_type"`
						Data   []byte `json:"file_data"`
						Direct *bool  `json:"srv_send_msg"`
					}
					if r.Header.Get("Authorization") != "QQBot test-token" || json.NewDecoder(r.Body).Decode(&body) != nil || body.Type != 1 || body.Direct == nil || *body.Direct {
						t.Error("invalid image upload")
					}
					if tt.boxes {
						img, err := jpeg.Decode(bytes.NewReader(body.Data))
						if err != nil {
							t.Errorf("decode annotated upload: %v", err)
						} else {
							red, green, blue, _ := img.At(160, 90).RGBA()
							outside, _, _, _ := img.At(160, 80).RGBA()
							if img.Bounds().Dx() != 640 || img.Bounds().Dy() != 360 || red < 0x9000 || green < 0x5000 || blue > 0x6000 || outside > 0x4000 {
								t.Errorf("uploaded image did not contain the stored pet box at the expected position: %v, (%d, %d, %d), outside red %d", img.Bounds(), red, green, blue, outside)
							}
						}
					} else if !bytes.Equal(body.Data, png) {
						t.Error("unannotated upload changed the original image")
					}
					if tt.rejectUpload {
						fmt.Fprint(w, `{"err_code":304080}`)
						return
					}
					fmt.Fprint(w, `{"file_info":"image-ticket"}`)
				case "/v2/" + tt.expectedScope + "/GROUP_OPENID/messages":
					var message qqMessage
					if json.NewDecoder(r.Body).Decode(&message) != nil || message.Content == "" || (tt.image && (message.Type != 7 || message.Media == nil || message.Media.FileInfo != "image-ticket")) || (!tt.image && (message.Type != 0 || message.Media != nil)) {
						t.Errorf("invalid notification: %+v", message)
					}
					fmt.Fprint(w, `{"id":"image-message"}`)
				default:
					http.NotFound(w, r)
				}
			}))
			defer upstream.Close()
			media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/files/snapshots/test.png" || r.URL.Query().Get("sig") != "opaque" {
					t.Error("invalid signed snapshot URL")
				}
				w.Write(png)
			}))
			defer media.Close()
			cfg := target
			cfg.IncludeDetectionBoxes = tt.boxes
			if tt.expectedScope == "users" {
				cfg.TargetType = "private"
			}
			fingerprint := cfg.TargetFingerprint()
			if tt.alterTarget {
				fingerprint = "another-target"
			}
			worker := NewWorker(st).WithSnapshotSource(qqSnapshotSigner{url: "https://public.example.invalid/files/snapshots/test.png?sig=opaque"}, media.URL)
			worker.qq = &qqClient{baseURL: upstream.URL, client: upstream.Client()}
			payload, _ := json.Marshal(map[string]string{"summary": "测试告警", tt.field: fingerprint})
			err := worker.deliver(ctx, store.OutboxItem{Channel: QQChannel, BusinessEventID: tt.event, PayloadJSON: string(payload)}, Settings{Channels: []string{QQChannel}, QQBot: cfg})
			if err != nil {
				t.Fatal(err)
			}
			wantCalls := []string{"/app/getAppAccessToken"}
			if tt.image || tt.rejectUpload {
				wantCalls = append(wantCalls, "/v2/"+tt.expectedScope+"/GROUP_OPENID/files")
			}
			wantCalls = append(wantCalls, "/v2/"+tt.expectedScope+"/GROUP_OPENID/messages")
			if len(calls) != len(wantCalls) {
				t.Fatalf("API calls = %d, want %v", len(calls), wantCalls)
			}
			for _, want := range wantCalls {
				if got := <-calls; got != want {
					t.Errorf("API path = %s, want %s", got, want)
				}
			}
		})
	}
}

func TestQQRequiredSnapshotWaitsWithoutSendingTextAndRetriesImageUpload(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(":memory:", migrations.Schema)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	cfg := Settings{Channels: []string{QQChannel}, QQBot: QQSettings{
		AppID: "12345", AppSecret: "test-qq-app-secret", TargetType: "group", TargetOpenID: "GROUP_OPENID",
		IncludeSnapshot: true, WaitForSnapshot: true,
	}}
	raw, _ := json.Marshal(cfg)
	if err := st.PutSetting(ctx, "notifications", string(raw)); err != nil {
		t.Fatal(err)
	}
	png, err := qqTestImage()
	if err != nil {
		t.Fatal(err)
	}
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(png)
	}))
	defer media.Close()
	var uploads, messages atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/getAppAccessToken":
			fmt.Fprint(w, `{"access_token":"test-token","expires_in":7200}`)
		case "/v2/groups/GROUP_OPENID/files":
			if uploads.Add(1) == 1 {
				fmt.Fprint(w, `{"err_code":304080}`)
				return
			}
			fmt.Fprint(w, `{"file_info":"ready-image"}`)
		case "/v2/groups/GROUP_OPENID/messages":
			messages.Add(1)
			var message qqMessage
			if json.NewDecoder(r.Body).Decode(&message) != nil || message.Type != 7 ||
				message.Media == nil || message.Media.FileInfo != "ready-image" {
				t.Errorf("QQ received a message without the expected image: %+v", message)
			}
			fmt.Fprint(w, `{"id":"delivered"}`)
		default:
			t.Errorf("unexpected QQ endpoint %s", r.URL.Path)
		}
	}))
	defer upstream.Close()
	worker := NewWorker(st).WithSnapshotSource(qqSnapshotSigner{url: "/files/snapshots/test.png"}, media.URL)
	worker.qq = &qqClient{baseURL: upstream.URL, client: upstream.Client()}
	payload, _ := json.Marshal(map[string]string{"summary": "宠物进入区域", "qq_snapshot_target": cfg.QQBot.TargetFingerprint()})
	item := store.OutboxItem{
		ID: "queued", BusinessEventID: "event", Channel: QQChannel, PayloadJSON: string(payload),
		Status: "pending", CreatedAt: time.Now().UnixMilli(),
	}
	if err := st.EnqueueOutbox(ctx, item); err != nil {
		t.Fatal(err)
	}
	current := func() store.OutboxItem {
		t.Helper()
		items, err := st.ListOutbox(ctx, 5)
		if err != nil {
			t.Fatal(err)
		}
		for _, candidate := range items {
			if candidate.ID == item.ID {
				return candidate
			}
		}
		t.Fatal("queued item missing")
		return store.OutboxItem{}
	}
	retry := func() {
		t.Helper()
		if err := st.RetryOutboxItem(ctx, item.ID); err != nil {
			t.Fatal(err)
		}
		worker.flushOnce(ctx)
	}
	worker.flushOnce(ctx)
	if got := current(); got.Status != "pending" || got.Attempts != 0 || got.LastError != errQQSnapshotPending.Error() ||
		got.NextAttemptAt <= item.CreatedAt || uploads.Load() != 0 || messages.Load() != 0 {
		t.Fatalf("missing snapshot should stay queued without sending: %+v", got)
	}
	if err := st.InsertMediaRef(ctx, store.MediaRef{
		RefID: "ref_snap_event", BusinessEventID: "event", Kind: "snapshot", Path: "snapshots/test.png",
	}); err != nil {
		t.Fatal(err)
	}
	retry()
	if got := current(); got.Status != "pending" || got.Attempts != 1 || uploads.Load() != 1 || messages.Load() != 0 {
		t.Fatalf("failed upload should retry as an image without sending text: %+v", got)
	}
	retry()
	if got := current(); got.Status != "sent" || got.Attempts != 2 || got.LastError != "" || uploads.Load() != 2 || messages.Load() != 1 {
		t.Fatalf("ready snapshot should send exactly one image notification: %+v", got)
	}
	item.ID, item.BusinessEventID = "expired", "event-without-image"
	item.CreatedAt = time.Now().Add(-qqSnapshotWaitLimit - time.Minute).UnixMilli()
	if err := st.EnqueueOutbox(ctx, item); err != nil {
		t.Fatal(err)
	}
	worker.flushOnce(ctx)
	if got := current(); got.Status != "failed" || got.Attempts != 0 || got.LastError == "" || messages.Load() != 1 {
		t.Fatalf("expired wait should stop without sending a message: %+v", got)
	}
}
