package server

import (
	"encoding/json"
	"net/http"
)

// errorBody 是出错时的响应体；message 是可以直接展示给使用者的说明。
type errorBody struct {
	Message string `json:"error"`
}

// okBody 是只需要表示「成功」的写接口的响应。
type okBody struct {
	OK bool `json:"ok"`
}

// writeJSON 以 JSON 写出响应。
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	// 写失败时响应头已经发出、状态码改不了，只能由访问日志体现
	_ = json.NewEncoder(w).Encode(v)
}

// writeJSONBody 以 JSON 写出响应，应答体是现成的（上游的原样应答），不再编码。
func writeJSONBody(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	// 写失败时响应头已经发出、状态码改不了，只能由访问日志体现
	_, _ = w.Write(body)
}

// handleAPINotFound 统一回应 /api/ 下没有登记的接口。
func handleAPINotFound(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusNotFound, errorBody{Message: "接口不存在: " + r.Method + " " + r.URL.Path})
}
