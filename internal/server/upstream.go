package server

import (
	"errors"
	"net/http"

	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// upstreamsPath 是上游管理接口的前缀：其下有 /{id}/status 和 /{id}/models。
const upstreamsPath = "/api/v1/upstreams"

// 上游探测结论。
const (
	statusUp   = "up"
	statusDown = "down"
)

// upstreamStatus 是 GET /api/v1/upstreams/{id}/status 的响应：一次实时探测的结果。
// 探测本身完成就返回 200；连不上上游也是一种有效的探测结论（status 为 down）。
type upstreamStatus struct {
	// Status 是 up（可用）或 down（连不上、状态码异常或响应格式不对）。
	Status string `json:"status"`
	// LatencyMs 是探测请求的往返耗时，单位毫秒；不可用时为 0。
	LatencyMs float64 `json:"latencyMs"`
	// Version 是上游服务的版本号，取不到时为空。
	Version string `json:"version,omitempty"`
	// Detail 是不可用的原因。
	Detail string `json:"detail,omitempty"`
}

// handleUpstreamList 是 GET /api/v1/upstreams：全部上游（不含实时状态，状态要单独探测），按添加的先后排列。
func (s *Server) handleUpstreamList(w http.ResponseWriter, r *http.Request) {
	list, err := s.settings.UpstreamList()
	if err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	out := make([]upstreamInfo, 0, len(list))
	for _, u := range list {
		out = append(out, toUpstreamInfo(u))
	}
	writeJSON(w, http.StatusOK, out)
}

// handleUpstreamStatus 实时探测一个上游。
func (s *Server) handleUpstreamStatus(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	status, err := s.upstreams().Check(r.Context(), id)
	switch {
	case errors.Is(err, upstream.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorBody{Message: "上游不存在: " + id})
	case err != nil:
		s.logger.Debug("上游不可用", "upstream", id, "err", err.Error())
		writeJSON(w, http.StatusOK, upstreamStatus{Status: statusDown, Detail: err.Error()})
	default:
		writeJSON(w, http.StatusOK, upstreamStatus{
			Status:    statusUp,
			LatencyMs: millis(status.Latency),
			Version:   status.Version,
		})
	}
}

// handleUpstreamModels 向上游实时拉取模型列表。
func (s *Server) handleUpstreamModels(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	models, err := s.upstreams().ListModels(r.Context(), id)
	switch {
	case errors.Is(err, upstream.ErrNotFound):
		writeJSON(w, http.StatusNotFound, errorBody{Message: "上游不存在: " + id})
	case err != nil:
		// 问题出在上游那一侧，按网关的惯例回 502
		writeJSON(w, http.StatusBadGateway, errorBody{Message: "获取模型列表失败: " + err.Error()})
	default:
		writeJSON(w, http.StatusOK, models)
	}
}
