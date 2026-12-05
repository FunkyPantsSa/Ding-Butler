package httpserver

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/recorder"
)

func (s *Server) handleRecordingExport(w http.ResponseWriter, r *http.Request) {
	if !storageMethod(w, r, http.MethodPost) {
		return
	}
	if s.rec == nil {
		storageJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "recorder unavailable"})
		return
	}
	var input struct {
		StreamID    string `json:"stream_id"`
		StartWallMS int64  `json:"start_wall_ms"`
		EndWallMS   int64  `json:"end_wall_ms"`
	}
	if !storageBody(w, r, &input) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Minute)
	defer cancel()
	result, err := s.rec.ExportRecordingRange(ctx, input.StreamID, input.StartWallMS, input.EndWallMS)
	if err != nil {
		status := http.StatusServiceUnavailable
		message := "录像拼接失败；请检查媒体服务、录像文件和 RustFS / S3。"
		switch {
		case errors.Is(err, recorder.ErrRecordingExportRequest):
			status, message = http.StatusBadRequest, "请选择有效的摄像头和不超过 24 小时的起止时间。"
		case errors.Is(err, recorder.ErrRecordingExportUnavailable):
			status, message = http.StatusConflict, "录像拼接需要配置 RustFS / S3 和 ffmpeg。"
		case errors.Is(err, recorder.ErrRecordingExportCoverage):
			status, message = http.StatusConflict, "所选时间范围没有完整录像或包含中断，请调整时间范围后重试。"
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			status, message = http.StatusRequestTimeout, "录像拼接已取消或超时，请缩短时间范围后重试。"
		}
		storageJSON(w, status, map[string]string{"error": message})
		return
	}
	storageJSON(w, http.StatusOK, result)
}
