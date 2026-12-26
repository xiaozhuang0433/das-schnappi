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
// 向量同理，见 EmbedProvider。
type ChatProvider interface {
	// Chat 向上游发起一次对话，把结果以事件的形式交给 emit：
	// 上游的完整响应是一个事件（Delta 是全部文本，Done 为 true）；流式响应则每个分片一个事件，最后一个事件 Done 为 true。
	// emit 返回错误（调用方已经断开）时立即停止，并把这个错误原样返回。
	// 请求没有完成时返回 *Error，可以按 ErrUnreachable、ErrUpstream、ErrBadResponse 分类。
	Chat(ctx context.Context, u Upstream, req *llm.ChatRequest, emit func(llm.StreamEvent) error) error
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

// EmbedProvider 是支持向量的上游适配器。向量和对话一样是单独的接口：不是每类上游都有这个能力。
type EmbedProvider interface {
	// Embed 把一组文本交给上游，返回每个文本的向量，顺序和输入一致。
	// 出错时返回 *Error，可以按 ErrUnreachable、ErrUpstream、ErrBadResponse 分类。
	Embed(ctx context.Context, u Upstream, req *llm.EmbedRequest) (llm.EmbedResponse, error)
}

// EmbedProviderFor 返回这类上游的向量适配器；这类上游不支持向量时 ok 为 false。
func EmbedProviderFor(u Upstream) (EmbedProvider, bool) {
	provider, ok := providers[u.Type]
	if !ok {
		return nil, false
	}
	embed, ok := provider.(EmbedProvider)
	return embed, ok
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
