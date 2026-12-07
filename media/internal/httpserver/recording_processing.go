package httpserver

import (
	"errors"
	"net/http"

	"github.com/ding-butler/mi-butler/media/internal/recorder"
)

func (s *Server) handleRecordingProcessing(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		storageJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if s.rec == nil {
		storageJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "录像服务暂不可用"})
		return
	}
	if r.Method == http.MethodPost {
		var settings recorder.RecordingProcessing
		if !storageBody(w, r, &settings) {
			return
		}
		err := s.rec.SetRecordingProcessing(r.Context(), settings)
		if errors.Is(err, recorder.ErrRecordingProcessing) {
			storageJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择有效的编码策略，并填写 5–120 秒的整数分段时长"})
			return
		}
		if err != nil {
			storageJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "录像处理设置保存失败"})
			return
		}
	}
	storageJSON(w, http.StatusOK, map[string]any{
		"settings":          s.rec.RecordingProcessing(),
		"ffmpeg_available":  s.rec.HasFFmpeg(),
		"ffprobe_available": s.rec.HasFFprobe(),
		"h264_encoder":      s.rec.H264Encoder(),
		"relay_running":     s.rtc != nil && s.rtc.IsRunning(),
		"workers":           s.rec.RecordingWorkers(),
		"preview_frames": map[string]uint64{
			"analyzer":    s.previewAnalyzer.Load(),
			"relay":       s.previewRelay.Load(),
			"mock":        s.previewMock.Load(),
			"unavailable": s.previewUnavailable.Load(),
		},
	})
}
