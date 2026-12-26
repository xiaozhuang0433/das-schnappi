package server

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"
)

// requestInfo 是一次请求里逐渐收集到的信息：请求 ID 一开始就有，调用密钥的名称在校验之后才有。
type requestInfo struct {
	id     string
	caller string
}

type requestInfoKey struct{}

// infoOf 取这次请求的信息；处理链不是从 withLogging 的后面进来时可能为 nil。
func infoOf(ctx context.Context) *requestInfo {
	info, _ := ctx.Value(requestInfoKey{}).(*requestInfo)
	return info
}

// requestID 取这次请求的 ID（访问日志里用的那个，也写在 X-Request-Id 响应头里）。
func requestID(ctx context.Context) string {
	if info := infoOf(ctx); info != nil {
		return info.id
	}
	return ""
}

// setCaller 记下这次请求用的是哪个调用密钥，访问日志里会带上。
func setCaller(ctx context.Context, name string) {
	if info := infoOf(ctx); info != nil {
		info.caller = name
	}
}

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
		info := &requestInfo{id: rand.Text()}
		// 后面的处理函数从 ctx 里取请求 ID，用它生成对话响应的 id
		r = r.WithContext(context.WithValue(r.Context(), requestInfoKey{}, info))
		w.Header().Set("X-Request-Id", info.id)

		rec := &statusRecorder{ResponseWriter: w}
		start := time.Now()
		// 访问日志放在 defer 里：处理函数中途中止一个已经开始的响应时（语音合成写到一半上游断了，见 writeForwardError），
		// 按 net/http 的约定 panic(http.ErrAbortHandler)，栈一路退出去；不放在 defer 里，这一次请求就不会留下访问日志
		defer func() { s.logAccess(r, rec, info, start) }()
		next.ServeHTTP(rec, r)
	})
}

// logAccess 记一条访问日志：请求方法、地址、状态码、耗时，带着用的是哪个调用密钥。
// 请求本身出错（5xx）记 error，存活探测只在 debug 级别记录，其余记 info。
func (s *Server) logAccess(r *http.Request, rec *statusRecorder, info *requestInfo, start time.Time) {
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
		// 耗时用毫秒：slog 的 JSON 输出会把 time.Duration 写成纳秒整数，不好读
		attrs := []slog.Attr{
			slog.String("requestId", info.id),
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", status),
			slog.Float64("durationMs", millis(time.Since(start))),
			slog.String("remote", r.RemoteAddr),
		}
		if info.caller != "" {
			attrs = append(attrs, slog.String("caller", info.caller))
		}
		s.logger.LogAttrs(r.Context(), level, "HTTP 请求", attrs...)
	}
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

// millis 把耗时换算成毫秒，保留到微秒。
func millis(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}
