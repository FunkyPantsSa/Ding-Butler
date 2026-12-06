package notify

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	mediav1 "github.com/ding-butler/mi-butler/api/gen/go/media/v1"
)

const maxQQImageBytes = 3 << 20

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

func (w *Worker) readAlertSnapshot(ctx context.Context, eventID string, withBoxes bool) []byte {
	if w.media == nil || eventID == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if withBoxes {
		if img := w.readSnapshotRef(ctx, eventID, "ref_snap_boxed_"+eventID, "annotated_snapshot"); len(img) != 0 {
			return img
		}
	}
	return w.readSnapshotRef(ctx, eventID, "ref_snap_"+eventID, "snapshot")
}

func (w *Worker) readSnapshotRef(ctx context.Context, eventID, refID, kind string) []byte {
	ref, err := w.st.GetMediaRef(ctx, refID)
	if err != nil || ref.Kind != kind || ref.BusinessEventID != eventID {
		return nil
	}
	signed, err := w.media.SignMediaURL(ctx, &mediav1.SignMediaURLRequest{Path: ref.Path, TtlSeconds: 30})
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
		base, err := url.Parse(w.mediaBase)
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
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxQQImageBytes+1))
	if err != nil || len(data) > maxQQImageBytes || !isQQImage(data) {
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
