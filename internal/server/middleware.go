package server

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"
)

// statusRecorder 记录响应状态码，供访问日志使用。
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	// 只记第一次：之后的调用是重复写状态码
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

// Unwrap 让 http.ResponseController 能找到底层 writer（流式响应需要 Flush 时会用到）。
func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

// withLogging 给每个请求分配一个请求 ID（回写在 X-Request-Id 响应头里），
// 并在请求结束时记一条访问日志。
func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := rand.Text()
		w.Header().Set("X-Request-Id", requestID)

		rec := &statusRecorder{ResponseWriter: w}
		// 把请求 ID 放进 ctx：处理函数生成对话响应的 id 时要用
		r = r.WithContext(context.WithValue(r.Context(), requestIDKey{}, requestID))

		start := time.Now()
		next.ServeHTTP(rec, r)

		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		level := slog.LevelInfo
		switch {
		case status >= http.StatusInternalServerError:
			level = slog.LevelError
		case r.URL.Path == healthPath:
			// 存活探测很频繁，只在 debug 级别记录
			level = slog.LevelDebug
		}
		if s.logger.Enabled(r.Context(), level) {
			s.logger.LogAttrs(r.Context(), level, "HTTP 请求",
				slog.String("requestId", requestID),
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Int("status", status),
				slog.Float64("durationMs", millis(time.Since(start))),
				slog.String("remote", r.RemoteAddr),
			)
		}
	})
}

// millis 把耗时换算成毫秒，保留到微秒。输出成毫秒是因为 slog 的 JSON 输出会把
// time.Duration 写成纳秒整数，不好读。
func millis(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}

// withRecovery 把处理请求时的 panic 转成 500 响应并记下堆栈，避免整个进程退出。
func (s *Server) withRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				// 这是处理函数主动中止流式响应的约定信号，原样抛回给 net/http
				panic(v)
			}
			s.logger.Error("处理请求时 panic",
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.Any("panic", v),
				slog.String("stack", string(debug.Stack())),
			)
			writeJSON(w, http.StatusInternalServerError, errorBody{Message: "服务内部错误"})
		}()
		next.ServeHTTP(w, r)
	})
}

type requestIDKey struct{}

// requestID 取这次请求的 ID（访问日志里用的那个，也写在 X-Request-Id 响应头里）。
func requestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}
