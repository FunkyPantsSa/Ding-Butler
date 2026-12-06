package httpapi

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"

	"github.com/ding-butler/mi-butler/bff/internal/store"
	"github.com/go-chi/chi/v5"
)

func (h *Handler) handleRestoreCalibrationVersion(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	version, err := strconv.Atoi(chi.URLParam(r, "version"))
	var body struct {
		CurrentVersion int `json:"current_version"`
	}
	if err != nil || version < 1 || decodeStrictJSON(w, r, &body) != nil || body.CurrentVersion < 1 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请指定要使用的版本和当前版本。"})
		return
	}
	if !h.hasCalibrationCamera(w, r, id) {
		return
	}
	source, err := h.st.GetCalibrationVersion(r.Context(), id, version)
	if err != nil {
		writeCalibrationHistoryError(w, err)
		return
	}
	if err := h.validateReferencedZones(r, id, source.Polygons); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	cal, err := h.st.RestoreCalibrationForApply(r.Context(), id, version, body.CurrentVersion)
	if err != nil {
		writeCalibrationHistoryError(w, err)
		return
	}
	h.applySavedCalibration(w, r, cal)
}

func (h *Handler) handleDeleteCalibrationVersion(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	version, err := strconv.Atoi(chi.URLParam(r, "version"))
	if err != nil || version < 1 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请指定要删除的版本。"})
		return
	}
	if !h.hasCalibrationCamera(w, r, id) {
		return
	}
	if err := h.st.DeleteCalibrationVersion(r.Context(), id, version); err != nil {
		writeCalibrationHistoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (h *Handler) handleCleanupCalibrationVersions(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body struct {
		BeforeVersion int `json:"before_version"`
	}
	if decodeStrictJSON(w, r, &body) != nil || body.BeforeVersion < 1 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请指定清理前要保留的最早版本。"})
		return
	}
	if !h.hasCalibrationCamera(w, r, id) {
		return
	}
	deleted, err := h.st.CleanupCalibrationVersions(r.Context(), id, body.BeforeVersion)
	if err != nil {
		writeCalibrationHistoryError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"deleted_count": deleted})
}

func (h *Handler) hasCalibrationCamera(w http.ResponseWriter, r *http.Request, id string) bool {
	_, err := h.st.GetStream(r.Context(), id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "摄像头不存在。"})
	case err != nil:
		writeCalibrationHistoryError(w, err)
	default:
		return true
	}
	return false
}

func writeCalibrationHistoryError(w http.ResponseWriter, err error) {
	status, message := http.StatusInternalServerError, "标定版本操作失败，请重试。"
	switch {
	case errors.Is(err, sql.ErrNoRows):
		status, message = http.StatusNotFound, "标定版本不存在，请刷新历史。"
	case errors.Is(err, store.ErrCurrentCalibration):
		status, message = http.StatusConflict, "当前标定版本受保护。"
	case errors.Is(err, store.ErrCalibrationChanged):
		status, message = http.StatusConflict, "当前标定已更新，请刷新历史后重试。"
	}
	writeJSON(w, status, map[string]string{"error": message})
}
