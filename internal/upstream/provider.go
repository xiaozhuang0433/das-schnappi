package upstream

import (
	"context"
	"net/http"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// Provider 是一类上游的适配器：知道怎么和这种 AI 服务通信。
// 新增一种上游类型，就是实现这个接口并在 providers 里登记。
type Provider interface {
	// Check 探测上游是否可用。连不上、状态码异常、响应格式不对，都返回 error。
	Check(ctx context.Context, u Upstream) (Status, error)
	// ListModels 列出上游提供的模型。
	ListModels(ctx context.Context, u Upstream) ([]Model, error)
}

// ChatProvider 是支持对话的上游适配器。对话是单独的接口：不是每类上游都有对话能力（比如只提供向量接口的）。
// 向量这类原样转发的接口同理，见 RelayProvider。
type ChatProvider interface {
	// Chat 向上游发起一次对话。非流式时把完整的应答体交给 emit 一次；流式时每读到一段就交给 emit，读到哪里交到哪里。
	// 应答是上游的原样应答（入口协议的格式），入口那一层原样交回调用方，网关不解释它。
	// emit 返回错误（调用方已经断开）时立即停止，并把这个错误原样返回。
	// 请求没有完成时返回 *Error，可以按 ErrUnreachable、ErrUpstream、ErrBadResponse 分类。
	Chat(ctx context.Context, u Upstream, req *llm.ChatRequest, emit func(chunk []byte) error) error
}

// ChatProviderFor 返回这类上游的对话适配器；这类上游不支持对话时 ok 为 false。
func ChatProviderFor(u Upstream) (ChatProvider, bool) {
	provider, ok := providers[u.Type]
	if !ok {
		return nil, false
	}
	chat, ok := provider.(ChatProvider)
	return chat, ok
}

// RelayProvider 是支持原样转发的上游适配器：向量、文本补全这类接口，网关不解释请求的正文，应答也原样交回。
// 和对话一样是单独的接口：不是每类上游都有这个能力；同一个适配器也不一定有每一个接口（见 Supports）。
type RelayProvider interface {
	// Supports 报告这类上游有没有 endpoint 这个接口（比如 Ollama 有向量、没有重排）。
	// 没有的接口网关不调用 Relay，直接按「上游不支持」回答（501）。
	Supports(endpoint llm.Endpoint) bool
	// Relay 把请求发给上游。非流式时把完整的应答体交给 emit 一次；流式时每读到一行交给 emit，读到哪里交到哪里。
	// 应答是上游的原样应答（入口协议的格式），入口那一层原样交回调用方，网关不解释它。
	// emit 返回错误（调用方已经断开）时立即停止，并把这个错误原样返回。
	// 请求没有完成时返回 *Error，可以按 ErrUnreachable、ErrUpstream、ErrBadResponse 分类。
	Relay(ctx context.Context, u Upstream, req *llm.RelayRequest, emit func(chunk []byte) error) error
}

// RelayProviderFor 返回这类上游的原样转发适配器；这类上游不支持时 ok 为 false。
func RelayProviderFor(u Upstream) (RelayProvider, bool) {
	provider, ok := providers[u.Type]
	if !ok {
		return nil, false
	}
	relay, ok := provider.(RelayProvider)
	return relay, ok
}

// providerTimeout 是管理类请求（探测、列模型）的最长等待时间。
const providerTimeout = 15 * time.Second

// providers 是「类型 → 适配器」的登记表，只在包初始化时写入。
var providers = map[string]Provider{
	TypeOllama: &ollamaProvider{
		client:     &http.Client{Timeout: providerTimeout},
		chatClient: &http.Client{},
	},
}
