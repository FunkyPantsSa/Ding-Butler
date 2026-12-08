package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
	"github.com/ding-butler/mi-butler/bff/internal/store"
)

const (
	maxQQImageBytes        = 3 << 20
	maxSnapshotSourceBytes = 8 << 20
)

// An upload failure occurs before any message was sent to the chat.
type qqImageUploadError struct{ error }

func (e qqImageUploadError) Unwrap() error { return e.error }

func (c *qqClient) sendImage(ctx context.Context, cfg QQSettings, caption string, data []byte) error {
	if err := cfg.Validate(true); err != nil {
		return err
	}
	if len(data) == 0 || len(data) > maxQQImageBytes {
		return qqError("QQ 图片为空或超过 3 MiB")
	}
	if !isQQImage(data) {
		return qqError("QQ 告警图片必须为 PNG 或 JPEG")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	upload, err := c.authorizedRequest(ctx, cfg, "QQ 图片上传失败", http.MethodPost, cfg.targetPath()+"/files", struct {
		FileType   int    `json:"file_type"`
		FileData   []byte `json:"file_data"`
		SendDirect bool   `json:"srv_send_msg"`
	}{FileType: 1, FileData: data})
	if err != nil {
		return qqImageUploadError{err}
	}
	if upload.FileInfo == "" {
		return qqImageUploadError{qqError("QQ 图片上传未返回 file_info")}
	}
	return c.sendMessage(ctx, cfg, qqMessage{Type: 7, Content: caption, Media: &qqMedia{FileInfo: upload.FileInfo}})
}

func isQQImage(data []byte) bool {
	typ := http.DetectContentType(data)
	return typ == "image/png" || typ == "image/jpeg"
}

var qqSnapshotHTTP = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type AlertSnapshots struct {
	st        *store.Store
	media     mediav1.MediaServiceClient
	mediaBase string
}

func NewAlertSnapshots(st *store.Store, media mediav1.MediaServiceClient, internalBase string) AlertSnapshots {
	return AlertSnapshots{st: st, media: media, mediaBase: internalBase}
}

func (w *Worker) readAlertSnapshot(ctx context.Context, eventID string, withBoxes bool) []byte {
	return w.snapshots.read(ctx, eventID, withBoxes)
}

func (s AlertSnapshots) ReadForPage(ctx context.Context, eventID string) []byte {
	if s.st == nil {
		return nil
	}
	return s.read(ctx, eventID, s.pageUsesBoxes(ctx))
}

func (s AlertSnapshots) pageUsesBoxes(ctx context.Context) bool {
	var settings Settings
	if raw, err := s.st.GetSetting(ctx, "notifications"); err == nil {
		_ = json.Unmarshal([]byte(raw), &settings)
	}
	return !slices.Contains(settings.Channels, QQChannel) || !settings.QQBot.IncludeSnapshot || settings.QQBot.IncludeDetectionBoxes
}

// DirectPageRef returns an existing image when the browser can use it as-is.
// An on-demand detection overlay still has to be rendered by the server.
func (s AlertSnapshots) DirectPageRef(ctx context.Context, eventID string) (string, bool) {
	event, err := s.st.GetBusinessEvent(ctx, eventID)
	if err != nil {
		return "", false
	}
	policy, stored := event.SnapshotEvidence()
	withBoxes := policy.WithBox
	if !stored {
		withBoxes = s.pageUsesBoxes(ctx)
	}
	raw := "ref_snap_" + eventID
	_, hasRaw := s.snapshotRef(ctx, eventID, raw, "snapshot")
	if withBoxes && hasRaw && event.BBox != nil {
		return "", false
	}
	if withBoxes && !stored {
		boxed := "ref_snap_boxed_" + eventID
		if _, ok := s.snapshotRef(ctx, eventID, boxed, "annotated_snapshot"); ok {
			return boxed, true
		}
	}
	return raw, hasRaw
}

func (s AlertSnapshots) read(ctx context.Context, eventID string, withBoxes bool) []byte {
	if s.media == nil || eventID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	event, err := s.st.GetBusinessEvent(ctx, eventID)
	storedPolicy := false
	if err == nil {
		if evidence, ok := event.SnapshotEvidence(); ok {
			withBoxes = evidence.WithBox
			storedPolicy = true
		}
	}
	raw := s.readSnapshotRef(ctx, eventID, "ref_snap_"+eventID, "snapshot")
	if !withBoxes {
		return fitAlertSnapshot(raw)
	}
	if len(raw) != 0 && err == nil && event.BBox != nil {
		if annotated := drawAlertSnapshotBox(raw, *event.BBox, event.BBoxType); len(annotated) != 0 {
			return annotated
		}
		return fitAlertSnapshot(raw)
	}
	if storedPolicy {
		return fitAlertSnapshot(raw)
	}
	// Previously archived alerts can still have a usable annotated image.
	if img := s.readSnapshotRef(ctx, eventID, "ref_snap_boxed_"+eventID, "annotated_snapshot"); len(img) != 0 {
		return fitAlertSnapshot(img)
	}
	return fitAlertSnapshot(raw)
}

func decodeAlertSnapshot(raw []byte) image.Image {
	const maxSnapshotPixels = 64 * 1024 * 1024
	config, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || config.Width < 1 || config.Height < 1 || config.Width > maxSnapshotPixels/config.Height {
		return nil
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	return img
}

func fitAlertSnapshot(raw []byte) []byte {
	if len(raw) <= maxQQImageBytes {
		return raw
	}
	if img := decodeAlertSnapshot(raw); img != nil {
		return encodeAlertSnapshot(img)
	}
	return nil
}

func drawAlertSnapshotBox(raw []byte, box store.BBox, kind string) []byte {
	for _, value := range []float64{box.X, box.Y, box.W, box.H} {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return nil
		}
	}
	left, top := min(1, max(0, box.X)), min(1, max(0, box.Y))
	right, bottom := min(1, box.X+box.W), min(1, box.Y+box.H)
	if right <= left || bottom <= top {
		return nil
	}
	src := decodeAlertSnapshot(raw)
	if src == nil {
		return nil
	}
	width, height := src.Bounds().Dx(), src.Bounds().Dy()
	frameWidth, frameHeight := float64(width), float64(height)
	rect := image.Rect(
		int(math.Floor(left*frameWidth)), int(math.Floor(top*frameHeight)),
		int(math.Ceil(right*frameWidth)), int(math.Ceil(bottom*frameHeight)),
	)
	if rect.Empty() {
		return nil
	}
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(img, img.Bounds(), src, src.Bounds().Min, draw.Src)
	shade := color.RGBA{0x94, 0xa3, 0xb8, 255}
	switch kind {
	case "PERSON", "POSE":
		shade = color.RGBA{0x38, 0xbd, 0xf8, 255}
	case "PET":
		shade = color.RGBA{0xf5, 0x9e, 0x0b, 255}
	case "SMOKE":
		shade = color.RGBA{0xc4, 0xb5, 0xfd, 255}
	case "FIRE":
		shade = color.RGBA{0xf8, 0x71, 0x71, 255}
	}
	stroke := min(max(2, min(width, height)/180), rect.Dx(), rect.Dy())
	border := image.NewUniform(shade)
	for _, edge := range []image.Rectangle{
		image.Rect(rect.Min.X, rect.Min.Y, rect.Max.X, rect.Min.Y+stroke),
		image.Rect(rect.Min.X, rect.Max.Y-stroke, rect.Max.X, rect.Max.Y),
		image.Rect(rect.Min.X, rect.Min.Y, rect.Min.X+stroke, rect.Max.Y),
		image.Rect(rect.Max.X-stroke, rect.Min.Y, rect.Max.X, rect.Max.Y),
	} {
		draw.Draw(img, edge, border, image.Point{}, draw.Src)
	}
	return encodeAlertSnapshot(img)
}

func encodeAlertSnapshot(img image.Image) []byte {
	var encoded bytes.Buffer
	for _, quality := range []int{85, 70, 50, 35} {
		encoded.Reset()
		if err := jpeg.Encode(&encoded, img, &jpeg.Options{Quality: quality}); err == nil && encoded.Len() <= maxQQImageBytes {
			return encoded.Bytes()
		}
	}
	return nil
}

func (s AlertSnapshots) snapshotRef(ctx context.Context, eventID, refID, kind string) (*store.MediaRef, bool) {
	ref, err := s.st.GetMediaRef(ctx, refID)
	return ref, err == nil && ref.BusinessEventID == eventID && (ref.Kind == kind || kind == "snapshot" && ref.Kind == store.MatchedSnapshotKind)
}

func (s AlertSnapshots) readSnapshotRef(ctx context.Context, eventID, refID, kind string) []byte {
	ref, ok := s.snapshotRef(ctx, eventID, refID, kind)
	if !ok {
		return nil
	}
	signed, err := s.media.SignMediaURL(ctx, &mediav1.SignMediaURLRequest{Path: ref.Path, TtlSeconds: 30})
	if err != nil {
		return nil
	}
	target, err := url.Parse(signed.GetUrl())
	if err != nil || target.User != nil {
		return nil
	}
	// Local media URLs may use a browser-facing address, so fetch the signed
	// path on the internal service. An S3 signature includes its own host.
	if target.Query().Get("X-Amz-Signature") == "" {
		base, err := url.Parse(s.mediaBase)
		if err != nil || !strings.HasPrefix(target.Path, "/files/") {
			return nil
		}
		target.Scheme, target.Host = base.Scheme, base.Host
	}
	if target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil
	}
	resp, err := qqSnapshotHTTP.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSnapshotSourceBytes+1))
	if err != nil || len(data) > maxSnapshotSourceBytes || !isQQImage(data) {
		return nil
	}
	return data
}

func qqTestImage() ([]byte, error) {
	img := image.NewRGBA(image.Rect(0, 0, 640, 360))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{27, 39, 58, 255}), image.Point{}, draw.Src)
	for i, swatch := range []color.Color{
		color.RGBA{113, 205, 194, 255}, color.RGBA{108, 157, 229, 255}, color.RGBA{248, 194, 104, 255},
	} {
		left := 56 + i*184
		draw.Draw(img, image.Rect(left, 112, left+160, 248), image.NewUniform(swatch), image.Point{}, draw.Src)
	}
	var encoded bytes.Buffer
	err := png.Encode(&encoded, img)
	return encoded.Bytes(), err
}
