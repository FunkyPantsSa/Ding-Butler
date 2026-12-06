package httpserver

import (
	"errors"
	"net/http"
	"strings"

	"github.com/ding-butler/mi-butler/media/internal/recorder"
)

func retentionError(w http.ResponseWriter, err error) {
	status, message := http.StatusServiceUnavailable, "无法完成统一清理请求，请检查共享数据库、本地目录和 RustFS 状态"
	switch {
	case errors.Is(err, recorder.ErrRetentionRequest):
		status, message = http.StatusBadRequest, "保留时长应为 1 到 87600 小时的整数，删除需要明确确认"
	case errors.Is(err, recorder.ErrRetentionJob):
		status, message = http.StatusNotFound, "清理预览或任务已失效，请重新预览"
	case errors.Is(err, recorder.ErrRetentionPreview):
		status, message = http.StatusConflict, "清理预览已过期或存储配置有变化，请重新预览"
	case errors.Is(err, recorder.ErrRetentionConflict):
		status, message = http.StatusConflict, "已有清理任务正在执行，或所选任务已无法继续"
	}
	storageJSON(w, status, map[string]string{"error": message})
}

func (s *Server) handleRetentionPreview(w http.ResponseWriter, r *http.Request) {
	if !storageMethod(w, r, http.MethodPost) {
		return
	}
	if s.rec == nil {
		retentionError(w, nil)
		return
	}
	var input struct {
		RetainHours int `json:"retain_hours"`
	}
	if !storageBody(w, r, &input) {
		return
	}
	job, err := s.rec.PreviewRetention(r.Context(), input.RetainHours)
	if err != nil {
		retentionError(w, err)
		return
	}
	storageJSON(w, http.StatusOK, job)
}

func (s *Server) handleRetentionJobs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		storageJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if s.rec == nil {
		retentionError(w, nil)
		return
	}
	if r.Method == http.MethodGet {
		job, err := s.rec.LatestRetention(r.Context())
		if err != nil {
			retentionError(w, err)
			return
		}
		storageJSON(w, http.StatusOK, job)
		return
	}
	var input struct {
		PreviewID string `json:"preview_id"`
		Confirm   bool   `json:"confirm"`
	}
	if !storageBody(w, r, &input) {
		return
	}
	job, err := s.rec.StartRetention(r.Context(), input.PreviewID, input.Confirm, false)
	if err != nil {
		retentionError(w, err)
		return
	}
	storageJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleRetentionJob(w http.ResponseWriter, r *http.Request) {
	id, action, hasAction := strings.Cut(strings.TrimPrefix(r.URL.Path, "/storage/retention/jobs/"), "/")
	if !recorder.ValidRecordingCleanupJobID(id) || hasAction && action != "resume" || r.URL.EscapedPath() != r.URL.Path {
		retentionError(w, recorder.ErrRetentionJob)
		return
	}
	method := http.MethodGet
	if hasAction {
		method = http.MethodPost
	}
	if !storageMethod(w, r, method) {
		return
	}
	if s.rec == nil {
		retentionError(w, nil)
		return
	}
	if !hasAction {
		job, err := s.rec.GetRetention(r.Context(), id)
		if err != nil {
			retentionError(w, err)
			return
		}
		storageJSON(w, http.StatusOK, job)
		return
	}
	var input struct {
		Confirm bool `json:"confirm"`
	}
	if !storageBody(w, r, &input) {
		return
	}
	job, err := s.rec.StartRetention(r.Context(), id, input.Confirm, true)
	if err != nil {
		retentionError(w, err)
		return
	}
	storageJSON(w, http.StatusAccepted, job)
}

func (s *Server) handleRetentionPolicy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		storageJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
		return
	}
	if s.rec == nil {
		retentionError(w, nil)
		return
	}
	if r.Method == http.MethodGet {
		policy, err := s.rec.RetentionPolicy(r.Context())
		if err != nil {
			retentionError(w, err)
			return
		}
		storageJSON(w, http.StatusOK, policy)
		return
	}
	var input struct {
		Enabled     *bool `json:"enabled"`
		RetainHours int   `json:"retain_hours"`
	}
	if !storageBody(w, r, &input) {
		return
	}
	if input.Enabled == nil || input.RetainHours < 1 || input.RetainHours > 87600 {
		storageJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择是否开启自动清理，保留时长应为 1 到 87600 小时的整数"})
		return
	}
	policy, err := s.rec.SetRetentionPolicy(r.Context(), *input.Enabled, input.RetainHours)
	if err != nil {
		retentionError(w, err)
		return
	}
	storageJSON(w, http.StatusOK, policy)
}
