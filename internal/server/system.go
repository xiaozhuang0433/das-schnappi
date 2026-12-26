package server

import (
	"net/http"
	"runtime"
	"time"
)

const (
	// healthPath 是存活探测地址：能应答就说明进程还活着。
	healthPath = "/api/health"
	// systemInfoPath 返回网关自身的信息，供控制台概览页展示。
	systemInfoPath = "/api/v1/system/info"
	// name 是网关名称。
	name = "das-schnappi"
)

// systemInfo 是 GET /api/v1/system/info 的响应。
type systemInfo struct {
	Name          string    `json:"name"`
	Version       string    `json:"version"`
	GoVersion     string    `json:"goVersion"`
	StartedAt     time.Time `json:"startedAt"`
	UptimeSeconds int64     `json:"uptimeSeconds"`
	// Addr 是实际的监听地址，配置为 ":11435" 时原样返回。
	Addr     string `json:"addr"`
	LogLevel string `json:"logLevel"`
	// APIKeys 是配置了的调用密钥个数；0 表示调用模型的接口（/v1/… 和 Ollama 写法的 /api/chat 这些）没有鉴权。
	APIKeys int `json:"apiKeys"`
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, struct {
		Status string `json:"status"`
	}{Status: "ok"})
}

func (s *Server) handleSystemInfo(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, systemInfo{
		Name:          name,
		Version:       s.version,
		GoVersion:     runtime.Version(),
		StartedAt:     s.startedAt,
		UptimeSeconds: int64(time.Since(s.startedAt).Seconds()),
		Addr:          s.config.Server.Addr,
		LogLevel:      s.config.Log.Level,
		APIKeys:       s.keys().Count(),
	})
}
