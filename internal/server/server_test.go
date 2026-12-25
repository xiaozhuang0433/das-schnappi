package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/config"
	"github.com/xiaozhuang0433/das-schnappi/internal/settings"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
	"golang.org/x/crypto/bcrypt"
)

// testWeb 是一份最小的前端构建产物：入口页、带哈希的脚本、静态文件各一个。
var testWeb = fstest.MapFS{
	"index.html":       {Data: []byte("<html>入口页</html>")},
	"assets/app-x1.js": {Data: []byte("console.log('app')")},
	"favicon.svg":      {Data: []byte("<svg/>")},
}

// newServer 搭一个服务实例：日志写进 logger，前端产物用 testWeb。
func newServer(logger *slog.Logger) *Server {
	opts := testOptions(nil)
	opts.Logger = logger
	return New(opts)
}

// testOptions 是搭服务实例时公用的几项。
func testOptions(sv *settings.Service) Options {
	return Options{
		Config: config.Config{
			Server: config.ServerConfig{Addr: "127.0.0.1:0"},
			Log:    config.LogConfig{Level: "error", Format: config.FormatText},
		},
		Logger:   newDiscardLogger(),
		Web:      testWeb,
		Version:  "test-version",
		Settings: sv,
	}
}

// newSettings 搭一份存在临时数据库里的运行时配置。prepare 在配置生效之前直接往数据库里写东西：
// 测试里用它放入低强度的密码哈希（省得每个账号都慢慢算），或者直接摆好各种配置。
func newSettings(t *testing.T, prepare func(st *store.Store)) *settings.Service {
	t.Helper()
	return newSettingsLogged(t, newDiscardLogger(), prepare)
}

// newSettingsLogged 和 newSettings 一样，只是把配置改动时的日志写进 logger。
func newSettingsLogged(t *testing.T, logger *slog.Logger, prepare func(st *store.Store)) *settings.Service {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "gw.db"))
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if prepare != nil {
		prepare(st)
	}
	sv, err := settings.Open(st, logger)
	if err != nil {
		t.Fatalf("读取配置: %v", err)
	}
	return sv
}

// testHash 给密码算一个最低强度的哈希：登录时校验起来快。
func testHash(t *testing.T, password string) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("生成密码哈希: %v", err)
	}
	return string(hash)
}

// settingsWithUser 搭一份启用了登录的运行时配置，唯一的账号是 username。
func settingsWithUser(t *testing.T, username, password string) *settings.Service {
	t.Helper()
	return newSettings(t, func(st *store.Store) {
		if _, err := st.InsertUser(auth.User{Username: username, PasswordHash: testHash(t, password)}); err != nil {
			t.Fatalf("放入账号: %v", err)
		}
	})
}

// serverWithUpstreams 搭一个服务实例，它的上游是 m 里的那几个。
func serverWithUpstreams(t *testing.T, m *upstream.Manager) *Server {
	t.Helper()
	sv := newSettings(t, nil)
	for _, u := range m.List() {
		if _, err := sv.AddUpstream(settings.UpstreamInput{ID: u.ID, Name: u.Name, Type: u.Type, BaseURL: u.BaseURL}, ""); err != nil {
			t.Fatalf("放入上游: %v", err)
		}
	}
	return New(testOptions(sv))
}

// newDiscardLogger 返回一个把日志全部丢弃的 logger。
func newDiscardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// get 对 handler 发一个 GET 请求并返回响应。
func get(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

// decodeJSON 把响应体解析进 v，响应不是 JSON 时让测试失败。
func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("响应不是合法 JSON: %v；响应: %s", err, rec.Body)
	}
}

func TestHealth(t *testing.T) {
	rec := get(t, newServer(newDiscardLogger()).Handler(), healthPath)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200；响应: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q，期望 application/json", ct)
	}
	var body struct {
		Status string `json:"status"`
	}
	decodeJSON(t, rec, &body)
	if body.Status != "ok" {
		t.Errorf("status = %q，期望 ok", body.Status)
	}
}

func TestSystemInfo(t *testing.T) {
	s := newServer(newDiscardLogger())
	rec := get(t, s.Handler(), systemInfoPath)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200；响应: %s", rec.Code, rec.Body)
	}
	var info systemInfo
	decodeJSON(t, rec, &info)
	if info.Name != name {
		t.Errorf("name = %q，期望 %q", info.Name, name)
	}
	if info.Version != "test-version" {
		t.Errorf("version = %q，期望 test-version", info.Version)
	}
	if info.Addr != "127.0.0.1:0" || info.LogLevel != "error" {
		t.Errorf("应原样返回配置，实际 addr = %q，logLevel = %q", info.Addr, info.LogLevel)
	}
	if !strings.HasPrefix(info.GoVersion, "go") {
		t.Errorf("goVersion = %q", info.GoVersion)
	}
	if info.StartedAt.IsZero() || info.UptimeSeconds < 0 {
		t.Errorf("启动信息不正确: startedAt = %v，uptimeSeconds = %d", info.StartedAt, info.UptimeSeconds)
	}
}

func TestAPINotFound(t *testing.T) {
	rec := get(t, newServer(newDiscardLogger()).Handler(), "/api/nope")

	if rec.Code != http.StatusNotFound {
		t.Fatalf("状态码 = %d，期望 404；响应: %s", rec.Code, rec.Body)
	}
	var body errorBody
	decodeJSON(t, rec, &body)
	if !strings.Contains(body.Message, "/api/nope") {
		t.Errorf("错误信息应带上路径，实际: %q", body.Message)
	}
}

func TestSPA(t *testing.T) {
	h := newServer(newDiscardLogger()).Handler()
	tests := []struct {
		target  string
		body    string
		cache   string
		comment string
	}{
		{"/", "<html>入口页</html>", "no-cache", "根路径给入口页"},
		{"/index.html", "<html>入口页</html>", "no-cache", "直接访问入口页"},
		{"/upstreams", "<html>入口页</html>", "no-cache", "前端路由的地址回落到入口页"},
		{"/upstreams/3/logs", "<html>入口页</html>", "no-cache", "多级的前端路由同样回落"},
		{"/assets/app-x1.js", "console.log('app')", "immutable", "带哈希的资源长期缓存"},
		{"/favicon.svg", "<svg/>", "no-cache", "文件名不带哈希的静态文件不缓存"},
	}
	for _, tt := range tests {
		t.Run(tt.target, func(t *testing.T) {
			rec := get(t, h, tt.target)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s：状态码 = %d，期望 200", tt.comment, rec.Code)
			}
			if rec.Body.String() != tt.body {
				t.Errorf("%s：响应体 = %q，期望 %q", tt.comment, rec.Body, tt.body)
			}
			if cache := rec.Header().Get("Cache-Control"); !strings.Contains(cache, tt.cache) {
				t.Errorf("%s：Cache-Control = %q，应包含 %q", tt.comment, cache, tt.cache)
			}
		})
	}
}

// 对控制台页面发非 GET 请求：要回 JSON 而不是入口页。
func TestSPA_RejectsNonGET(t *testing.T) {
	h := newServer(newDiscardLogger()).Handler()
	// /v1 下的接口有自己的处理（回 OpenAI 格式的 404），这里只看控制台页面的那条规则
	for _, target := range []string{"/upstreams", "/login"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, target, nil))

		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s：状态码 = %d，期望 405；响应: %s", target, rec.Code, rec.Body)
		}
		var body errorBody
		decodeJSON(t, rec, &body)
		if allow := rec.Header().Get("Allow"); allow != "GET, HEAD" {
			t.Errorf("POST %s：Allow = %q，期望 \"GET, HEAD\"", target, allow)
		}
	}
}

func TestSPA_WithoutWebBuild(t *testing.T) {
	tests := []struct {
		name string
		web  fs.FS
	}{
		{"没有传入前端产物", nil},
		{"产物是空的", fstest.MapFS{}},
		{"产物里没有入口页", fstest.MapFS{"assets/app-x1.js": {Data: []byte("console.log('app')")}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := New(Options{Config: config.Default(), Logger: newDiscardLogger(), Web: tt.web})
			rec := get(t, s.Handler(), "/")

			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("状态码 = %d，期望 503；响应: %s", rec.Code, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), "npm --prefix web run build") {
				t.Errorf("响应里应给出构建指引，实际: %s", rec.Body)
			}
		})
	}
}

func TestRecovery(t *testing.T) {
	var logs bytes.Buffer
	s := &Server{logger: slog.New(slog.NewTextHandler(&logs, nil))}
	h := s.withLogging(s.withRecovery(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("处理出错了")
	})))

	rec := get(t, h, "/api/boom")

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("状态码 = %d，期望 500；响应: %s", rec.Code, rec.Body)
	}
	var body errorBody
	decodeJSON(t, rec, &body)
	if body.Message == "" {
		t.Errorf("应回 JSON 错误体，实际: %s", rec.Body)
	}

	line := logs.String()
	for _, want := range []string{"处理出错了", "internal/server.", "status=500"} {
		if !strings.Contains(line, want) {
			t.Errorf("日志应包含 %q，实际: %s", want, line)
		}
	}
}

func TestAccessLog(t *testing.T) {
	t.Run("记录请求并带请求 ID", func(t *testing.T) {
		var logs bytes.Buffer
		h := newServer(slog.New(slog.NewTextHandler(&logs, nil))).Handler()

		get(t, h, "/api/nope")

		line := logs.String()
		for _, want := range []string{"path=/api/nope", "status=404", "requestId=", "durationMs="} {
			if !strings.Contains(line, want) {
				t.Errorf("访问日志应包含 %q，实际: %s", want, line)
			}
		}
	})

	t.Run("info 级别不记录存活探测", func(t *testing.T) {
		var logs bytes.Buffer
		h := newServer(slog.New(slog.NewTextHandler(&logs, nil))).Handler()

		get(t, h, healthPath)

		if logs.Len() != 0 {
			t.Errorf("存活探测不应写访问日志，实际: %s", logs.String())
		}
	})

	t.Run("debug 级别记录存活探测", func(t *testing.T) {
		var logs bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		h := newServer(logger).Handler()

		get(t, h, healthPath)

		if !strings.Contains(logs.String(), "path="+healthPath) {
			t.Errorf("debug 级别下存活探测应有访问日志，实际: %s", logs.String())
		}
	})

	t.Run("5xx 记为 error", func(t *testing.T) {
		var logs bytes.Buffer
		s := &Server{logger: slog.New(slog.NewTextHandler(&logs, nil))}
		h := s.withLogging(s.withRecovery(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("boom")
		})))

		get(t, h, "/api/boom")

		if !strings.Contains(logs.String(), "level=ERROR") {
			t.Errorf("500 应记为 error 级别，实际: %s", logs.String())
		}
	})
}

func TestRequestID(t *testing.T) {
	h := newServer(newDiscardLogger()).Handler()

	first := get(t, h, healthPath).Header().Get("X-Request-Id")
	second := get(t, h, healthPath).Header().Get("X-Request-Id")

	if first == "" || second == "" {
		t.Fatal("响应头里应带 X-Request-Id")
	}
	if first == second {
		t.Errorf("每个请求的 ID 应各不相同，实际都是 %q", first)
	}
}

func TestRun_StopsWhenContextIsCancelled(t *testing.T) {
	s := newServer(newDiscardLogger())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() { errCh <- s.Run(ctx) }()

	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("ctx 取消后应正常退出，实际报错: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 取消后 5 秒内没有退出")
	}
}

func TestRun_ReportsListenError(t *testing.T) {
	// 先占住一个端口，再让服务去监听同一个端口
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占端口: %v", err)
	}
	defer occupied.Close()

	s := newServer(newDiscardLogger())
	s.config.Server.Addr = occupied.Addr().String()

	errCh := make(chan error, 1)
	go func() { errCh <- s.Run(context.Background()) }()

	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "HTTP 服务异常退出") {
			t.Fatalf("监听失败应返回错误，实际: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("监听失败后 5 秒内没有返回")
	}
}
