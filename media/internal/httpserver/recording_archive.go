package httpserver

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/ding-butler/mi-butler/media/internal/recorder"
)

func (s *Server) handleRecordingStorage(w http.ResponseWriter, r *http.Request) {
	if !storageMethod(w, r, http.MethodGet) {
		return
	}
	if s.rec == nil {
		storageJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "recorder unavailable"})
		return
	}
	result, err := s.rec.RecordingStorageStatus(r.Context())
	if err != nil {
		storageJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "recording storage status unavailable"})
		return
	}
	storageJSON(w, http.StatusOK, result)
}

func (s *Server) handleRecordingCachePolicy(w http.ResponseWriter, r *http.Request) {
	if !storageMethod(w, r, http.MethodPost) {
		return
	}
	if s.rec == nil {
		storageJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "录像服务暂不可用"})
		return
	}
	var input struct {
		LocalCacheMinutes int `json:"local_cache_minutes"`
	}
	if !storageBody(w, r, &input) {
		return
	}
	policy, err := s.rec.SetRecordingCacheMinutes(r.Context(), input.LocalCacheMinutes)
	if errors.Is(err, recorder.ErrRecordingCacheMinutes) {
		storageJSON(w, http.StatusBadRequest, map[string]string{"error": "本地录像保留时长须为 10–525600 分钟的整数"})
		return
	}
	if err != nil {
		storageJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "无法保存本地录像保留时长"})
		return
	}
	storageJSON(w, http.StatusOK, policy)
}

func (s *Server) handleRecordingArchive(w http.ResponseWriter, r *http.Request) {
	if !storageMethod(w, r, http.MethodPost) {
		return
	}
	if s.rec == nil {
		storageJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "recorder unavailable"})
		return
	}
	var body *struct{}
	if !storageBody(w, r, &body) {
		return
	}
	if body == nil {
		storageJSON(w, http.StatusBadRequest, map[string]string{"error": "request body must be an object"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 55*time.Second)
	defer cancel()
	result, err := s.rec.ArchivePendingRecordings(ctx, 100)
	if err != nil {
		code := http.StatusServiceUnavailable
		message := "录像归档暂不可用；请检查媒体服务、对象存储和共享数据库。"
		if errors.Is(err, recorder.ErrRecordingArchiveBusy) {
			code = http.StatusConflict
			message = "已有录像归档批次正在执行，请稍后刷新状态。"
		}
		if errors.Is(err, recorder.ErrRecordingArchiveUnavailable) {
			code = http.StatusConflict
			message = "当前未配置录像对象存储。"
		}
		storageJSON(w, code, map[string]string{"error": message})
		return
	}
	storageJSON(w, http.StatusOK, result)
}
