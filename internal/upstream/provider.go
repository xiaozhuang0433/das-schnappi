package upstream

import (
	"context"
	"encoding/json"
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

// LoadedLister 是能报出「此刻加载着的模型」的上游适配器（Ollama 的 GET /api/ps）。不是每类上游都有这个信息。
type LoadedLister interface {
	// LoadedModels 返回上游此刻加载着的模型，每一项是上游原样的条目（网关不解释它，原样交给调用方）。
	// 一个都没加载时是空的切片。
	LoadedModels(ctx context.Context, u Upstream) ([]json.RawMessage, error)
}

// Sink 是适配器交出应答的口：原样转发的请求（RelayProvider）用它。
type Sink struct {
	// Chunk 交出一段应答。非流式时是完整的应答体，交一次；流式时每读到一段交一次，读到哪里交到哪里。
	// 返回错误（调用方已经断开）时适配器要立即停止，并把这个错误原样返回。
	Chunk func(chunk []byte) error
	// Type 说明应答是什么类型（Content-Type 的值），在交出第一段应答之前调用。
	// 用得上的是应答原样交回、类型只能照上游的写的接口：应答不是 JSON 对象的（转写出来的文字、语音合成的音频），
	// 和 Ollama 自己写法的事件流（一般是 application/x-ndjson，只把模型加载起来的请求回的是一个 JSON 对象）。
	// 其余的接口不用调用，类型由入口那一层按入口协议决定。
	Type func(contentType string)
}

// typed 说明应答的类型。调用方没有要这个说明（Type 为 nil）时什么都不做。
func (s Sink) typed(contentType string) {
	if s.Type != nil {
		s.Type(contentType)
	}
}

// RelayProvider 是支持原样转发的上游适配器：向量、文本补全这类接口，网关不解释请求的正文，应答也原样交回。
// 和对话一样是单独的接口：不是每类上游都有这个能力；同一个适配器也不一定有每一个接口（见 Supports）。
type RelayProvider interface {
	// Supports 报告这类上游有没有 endpoint 这个接口（比如 Ollama 有向量、没有重排）。
	// 没有的接口网关不调用 Relay，直接按「上游不支持」回答（501）。
	Supports(endpoint llm.Endpoint) bool
	// Relay 把请求发给上游，应答交给 sink：非流式时把完整的应答体交一次；流式时每读到一行交一次，读到哪里交到哪里。
	// 应答是上游的原样应答（入口协议的格式），入口那一层原样交回调用方，网关不解释它。
	// sink.Chunk 返回错误（调用方已经断开）时立即停止，并把这个错误原样返回。
	// 请求没有完成时返回 *Error，可以按 ErrUnreachable、ErrUpstream、ErrBadResponse 分类。
	Relay(ctx context.Context, u Upstream, req *llm.RelayRequest, sink Sink) error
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
