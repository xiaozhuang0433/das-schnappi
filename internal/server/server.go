// Package server 是网关的 HTTP 服务：控制台的页面、管理接口和登录，
// 以及给调用方用的数据面接口：OpenAI 兼容的（对话、向量、音频、模型列表，/v1/…）、Anthropic 写法的对话（/v1/messages），
// 和 Ollama 写法的几个（/api/chat、/api/tags 这些，见 ollama.go）。
package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/config"
	"github.com/xiaozhuang0433/das-schnappi/internal/gateway"
	"github.com/xiaozhuang0433/das-schnappi/internal/settings"
)

// shutdownTimeout 是收到退出信号后，等待在途请求处理完的最长时间。
const shutdownTimeout = 10 * time.Second

// Options 是创建服务所需的依赖。
type Options struct {
	// Config 是启动参数：监听地址用于启动服务，监听地址和日志级别展示在系统信息里。
	Config config.Config
	// Logger 用于访问日志与运行日志，为 nil 时使用 slog.Default()。
	Logger *slog.Logger
	// Web 是控制台的前端构建产物；为 nil 表示没有构建前端，页面请求会得到 503 与构建指引。
	Web fs.FS
	// Version 是网关版本号，原样展示在系统信息里。
	Version string
	// Settings 是运行时的配置：上游、路由、登录账号、调用密钥、转换规则。为 nil 时是一份空的只读配置（没有任何上游、
	// 账号和密钥，改动一律报错），只在测试里用。
	Settings *settings.Service
	// Gateway 负责把对话、向量请求转发给上游；为 nil 时按 Settings 里的上游、路由和规则自动建立。
	Gateway *gateway.Service
}

// Server 是一个可运行的 HTTP 服务实例。
type Server struct {
	config    config.Config
	logger    *slog.Logger
	handler   http.Handler
	version   string
	startedAt time.Time
	settings  *settings.Service
	gateway   *gateway.Service
}

// New 创建服务实例；路由与中间件在这里装配。
func New(opts Options) *Server {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	sv := opts.Settings
	if sv == nil {
		// 没有给出配置时用一份空的只读配置，构造它不会出错
		sv, _ = settings.Open(nil, logger)
	}

	s := &Server{
		config:    opts.Config,
		logger:    logger,
		version:   opts.Version,
		startedAt: time.Now(),
		settings:  sv,
		gateway:   opts.Gateway,
	}
	if s.gateway == nil {
		s.gateway = gateway.New(sv.Upstreams(), sv.Routes(), sv.Transform())
		s.gateway.LogTo(logger)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET "+healthPath, s.handleHealth)
	mux.HandleFunc("GET "+systemInfoPath, s.handleSystemInfo)
	// 登录相关的接口不要求会话：登录本身、查询登录态（没登录时回 401）、退出
	mux.HandleFunc("GET /api/auth/session", s.handleSession)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	// 第一次启动时创建第一个账号；登录之后改自己的密码
	mux.HandleFunc("POST /api/auth/setup", s.handleSetup)
	mux.HandleFunc("PUT /api/auth/password", s.handleChangePassword)
	// 数据面：OpenAI 兼容的对话、文本补全、Responses、向量、音频接口和模型列表，挂在根路径的 /v1 下；
	// /v1/messages 是 Anthropic 写法的对话接口
	mux.HandleFunc("POST "+chatCompletionsPath, s.handleChatCompletions)
	mux.HandleFunc("POST "+completionsPath, s.handleCompletions)
	mux.HandleFunc("POST "+responsesPath, s.handleResponses)
	// 重排（写法沿用 Cohere、vLLM 的）。上游没有这个接口时回 501
	mux.HandleFunc("POST "+rerankPath, s.handleRerank)
	// Anthropic 写法的对话接口：错误也按 Anthropic 的格式应答
	mux.HandleFunc("POST "+messagesPath, s.handleMessages)
	// 音频（OpenAI 的写法）：语音合成交回音频，转写和翻译是上传文件
	mux.HandleFunc("POST "+speechPath, s.handleSpeech)
	mux.HandleFunc("POST "+transcriptionsPath, s.handleTranscription)
	mux.HandleFunc("POST "+translationsPath, s.handleTranslation)
	mux.HandleFunc("POST "+embeddingsPath, s.handleEmbeddings)
	mux.HandleFunc("GET "+modelsPath, s.handleModels)
	// Ollama 写法的接口（在 /api/ 下，是数据面的）：给只会说 Ollama 格式的客户端用。
	// 它们比下面 /api/ 的兜底具体，优先匹配；Ollama 自己给 /api/tags、/api/version 登记了 HEAD，这里一样
	mux.HandleFunc("POST "+ollamaChatPath, s.handleOllamaChat)
	mux.HandleFunc("POST "+ollamaGeneratePath, s.handleOllamaGenerate)
	mux.HandleFunc("POST "+ollamaEmbedPath, s.handleOllamaEmbed)
	mux.HandleFunc("POST "+ollamaShowPath, s.handleOllamaShow)
	mux.HandleFunc("GET "+ollamaTagsPath, s.handleOllamaTags)
	mux.HandleFunc("HEAD "+ollamaTagsPath, s.handleOllamaTags)
	mux.HandleFunc("GET "+ollamaVersionPath, s.handleOllamaVersion)
	mux.HandleFunc("HEAD "+ollamaVersionPath, s.handleOllamaVersion)
	mux.HandleFunc("GET "+ollamaPsPath, s.handleOllamaPs)
	// 一个模型的详情。模型名里可以带斜杠，所以写成通配到结尾；它比下面 /v1/ 的兜底具体，优先匹配
	mux.HandleFunc("GET "+modelsPath+"/{model...}", s.handleModel)
	// /v1/ 下没有登记的接口：回 OpenAI 格式的 404，不落到控制台页面
	mux.HandleFunc("/v1/", handleV1NotFound)
	mux.HandleFunc("GET "+upstreamsPath, s.handleUpstreamList)
	mux.HandleFunc("GET "+upstreamsPath+"/{id}/status", s.handleUpstreamStatus)
	mux.HandleFunc("GET "+upstreamsPath+"/{id}/models", s.handleUpstreamModels)
	// 在控制台里管理配置。改完立即生效，不需要重启
	mux.HandleFunc("POST "+upstreamsPath, s.handleUpstreamAdd)
	mux.HandleFunc("PUT "+upstreamsPath+"/{id}", s.handleUpstreamUpdate)
	mux.HandleFunc("DELETE "+upstreamsPath+"/{id}", s.handleUpstreamDelete)
	mux.HandleFunc("GET "+usersPath, s.handleUserList)
	mux.HandleFunc("POST "+usersPath, s.handleUserAdd)
	mux.HandleFunc("PUT "+usersPath+"/{username}", s.handleUserPassword)
	mux.HandleFunc("DELETE "+usersPath+"/{username}", s.handleUserDelete)
	mux.HandleFunc("GET "+apiKeysPath, s.handleAPIKeyList)
	mux.HandleFunc("POST "+apiKeysPath, s.handleAPIKeyCreate)
	mux.HandleFunc("DELETE "+apiKeysPath+"/{id}", s.handleAPIKeyDelete)
	// 路由：调用方使用的模型名 → 上游模型，连同权重和备用目标
	mux.HandleFunc("GET "+routesPath, s.handleRouteList)
	mux.HandleFunc("POST "+routesPath, s.handleRouteAdd)
	mux.HandleFunc("GET "+routesPath+"/lookup", s.handleRouteLookup)
	// 路由名里可以带斜杠（像 Qwen/Qwen3-8B），所以一条路由的地址写成通配到结尾
	mux.HandleFunc("PUT "+routesPath+"/{name...}", s.handleRouteUpdate)
	mux.HandleFunc("DELETE "+routesPath+"/{name...}", s.handleRouteDelete)
	mux.HandleFunc("PUT "+rulesPath+"/{ruleId}", s.handleRuleOverride)
	mux.HandleFunc("PUT "+rulesPath+"/families/{familyId}", s.handleFamilyModels)
	// 结构转换：规则库、试一试、最近的转换记录
	mux.HandleFunc("GET "+rulesPath, s.handleRules)
	mux.HandleFunc("POST "+rulesPreviewPath, s.handleRulesPreview)
	mux.HandleFunc("GET "+rulesRecordsPath, s.handleRulesRecords)
	// /api/ 下没有登记的接口（管理接口没命中的、Ollama 写法里没有开放的，比如 /api/pull）统一回 JSON 404，不落到控制台页面的兜底。
	// 这一条和下面的 "/" 都不限定方法：ServeMux 不允许「限定方法但路径更宽」与「路径更窄但不限方法」的两条规则并存
	mux.HandleFunc("/api/", handleAPINotFound)
	// 其余地址交给控制台（单页应用）。之后的数据面接口（如 /v1/chat/completions）挂在根路径下，
	// 注册之后比这条更具体，自然优先
	mux.Handle("/", spaHandler(opts.Web))

	// 从外到内：访问日志 → panic 恢复 → 拦跨站写请求（只管管理接口）→ 校验登录会话（管理接口）→ 校验调用密钥（数据面接口）→ 路由。
	// 改配置的接口都在 /api/v1 下，所以也在这条链里：要求登录、拒绝跨站的写请求。
	// 数据面接口（/v1/ 下和 Ollama 写法的那几个）靠调用密钥，不靠 Cookie，拦跨站的那一层不管它们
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
