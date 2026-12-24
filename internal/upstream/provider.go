package upstream

import (
	"context"
	"net/http"
	"time"
)

// Provider 是一类上游的适配器：知道怎么和这种 AI 服务通信。
// 新增一种上游类型，就是实现这个接口并在 providers 里登记。
type Provider interface {
	// Check 探测上游是否可用。连不上、状态码异常、响应格式不对，都返回 error。
	Check(ctx context.Context, u Upstream) (Status, error)
	// ListModels 列出上游提供的模型。
	ListModels(ctx context.Context, u Upstream) ([]Model, error)
}

// providerTimeout 是管理类请求（探测、列模型）的最长等待时间。
const providerTimeout = 15 * time.Second

// providers 是「类型 → 适配器」的登记表，只在包初始化时写入。
var providers = map[string]Provider{
	TypeOllama: &ollamaProvider{client: &http.Client{Timeout: providerTimeout}},
}
