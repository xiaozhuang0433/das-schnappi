// Package server 是网关的 HTTP 服务：控制台的页面、管理接口和登录，
// 以及给调用方用的 OpenAI 兼容接口（/v1/…）。
package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/config"
	"github.com/xiaozhuang0433/das-schnappi/internal/gateway"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// shutdownTimeout 是收到退出信号后，等待在途请求处理完的最长时间。
const shutdownTimeout = 10 * time.Second

// Options 是创建服务所需的依赖。
type Options struct {
	// Config 是网关配置：监听地址用于启动服务，监听地址和日志级别展示在系统信息里。
	Config config.Config
	// Logger 用于访问日志与运行日志，为 nil 时使用 slog.Default()。
	Logger *slog.Logger
	// Web 是控制台的前端构建产物；为 nil 表示没有构建前端，页面请求会得到 503 与构建指引。
	Web fs.FS
	// Version 是网关版本号，原样展示在系统信息里。
	Version string
	// Upstreams 是已配置的上游；为 nil 时上游相关的接口按「没有配置上游」处理。
	Upstreams *upstream.Manager
	// Auth 是控制台的登录账号；为 nil 或没有账号时不启用登录，管理接口不需要登录就能访问。
	Auth *auth.Manager
	// Gateway 负责把对话请求转发给上游；为 nil 时按 Upstreams 自动建立。
	Gateway *gateway.Service
	// Transform 是结构转换用的规则；为 nil 时只用内置规则、不带配置里的覆盖。Gateway 不为 nil 时以它自带的为准。
	Transform *transform.Transformer
	// Keys 是调用方的密钥；为 nil 或没有密钥时不启用校验，对话接口不需要密钥就能调用。
	Keys *auth.Keys
}

// Server 是一个可运行的 HTTP 服务实例。
type Server struct {
	config    config.Config
	logger    *slog.Logger
	handler   http.Handler
	version   string
	startedAt time.Time
	upstreams *upstream.Manager
	auth      *auth.Manager
	gateway   *gateway.Service
	keys      *auth.Keys
}

// New 创建服务实例；路由与中间件在这里装配。
func New(opts Options) *Server {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	upstreams := opts.Upstreams
	if upstreams == nil {
		// 传一个空列表构造不会失败
		upstreams, _ = upstream.NewManager(nil)
	}

	s := &Server{
		config:    opts.Config,
		logger:    logger,
		version:   opts.Version,
		startedAt: time.Now(),
		upstreams: upstreams,
		auth:      opts.Auth,
		gateway:   opts.Gateway,
		keys:      opts.Keys,
	}
	if s.gateway == nil {
		s.gateway = gateway.New(upstreams, opts.Transform)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET "+healthPath, s.handleHealth)
	mux.HandleFunc("GET "+systemInfoPath, s.handleSystemInfo)
	// 登录相关的接口不要求会话：登录本身、查询登录态（没登录时回 401）、退出
	mux.HandleFunc("GET /api/auth/session", s.handleSession)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	// 数据面：OpenAI 兼容的对话接口和模型列表，挂在根路径的 /v1 下
	mux.HandleFunc("POST "+chatCompletionsPath, s.handleChatCompletions)
	mux.HandleFunc("GET "+modelsPath, s.handleModels)
	// /v1/ 下没有登记的接口：回 OpenAI 格式的 404，不落到控制台页面
	mux.HandleFunc("/v1/", handleV1NotFound)
	mux.HandleFunc("GET "+upstreamsPath, s.handleUpstreamList)
	mux.HandleFunc("GET "+upstreamsPath+"/{id}/status", s.handleUpstreamStatus)
	mux.HandleFunc("GET "+upstreamsPath+"/{id}/models", s.handleUpstreamModels)
	// 结构转换：规则库、试一试、最近的转换记录
	mux.HandleFunc("GET "+rulesPath, s.handleRules)
	mux.HandleFunc("POST "+rulesPreviewPath, s.handleRulesPreview)
	mux.HandleFunc("GET "+rulesRecordsPath, s.handleRulesRecords)
	// 管理接口没有命中的路径统一回 JSON 404，不落到控制台页面的兜底。
	// 这一条和下面的 "/" 都不限定方法：ServeMux 不允许「限定方法但路径更宽」与「路径更窄但不限方法」的两条规则并存
	mux.HandleFunc("/api/", handleAPINotFound)
	// 其余地址交给控制台（单页应用）。之后的数据面接口（如 /v1/chat/completions）挂在根路径下，
	// 注册之后比这条更具体，自然优先
	mux.Handle("/", spaHandler(opts.Web))

	// 从外到内：访问日志 → panic 恢复 → 拦跨站写请求 → 校验登录会话（管理接口）→ 校验调用密钥（对话接口）→ 路由
	s.handler = s.withLogging(s.withRecovery(withSameOrigin(s.withLogin(s.withAPIKey(mux)))))
	return s
}

// Handler 返回服务完整的处理链（含中间件），主要供测试使用。
func (s *Server) Handler() http.Handler {
	return s.handler
}

// Run 监听并服务，直到 ctx 被取消或监听出错。
func (s *Server) Run(ctx context.Context) error {
	httpSrv := &http.Server{
		Addr:              s.config.Server.Addr,
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		// 不设 WriteTimeout：之后的流式响应会长时间占用一个连接
	}

	serveErr := make(chan error, 1)
	go func() {
		serveErr <- httpSrv.ListenAndServe()
	}()

	s.logger.Info("HTTP 服务已启动", "addr", httpSrv.Addr, "version", s.version)

	select {
	case err := <-serveErr:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("HTTP 服务异常退出: %w", err)
	case <-ctx.Done():
	}

	// Shutdown 会等在途请求处理完再返回；期间不再接收新请求
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("等待在途请求结束: %w", err)
	}
	s.logger.Info("HTTP 服务已停止")
	return nil
}
