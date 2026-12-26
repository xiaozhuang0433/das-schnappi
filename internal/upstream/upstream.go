// Package upstream 是网关对接的 AI 服务（上游）：它们的定义、校验，
// 以及和各类上游通信的适配器。新增一种上游类型不需要改动这里以外的代码。
package upstream

import (
	"errors"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// 上游类型。新增一种上游时在这里加常量，并在 providers 里登记它的适配器。
const (
	// TypeOllama 是 Ollama：探测、列模型、查加载着的模型走它自己的接口（/api/version、/api/tags、/api/ps），
	// 对话、文本补全、Responses 和向量走它的 OpenAI 兼容接口（/v1/…）；Ollama 写法的入口（/api/chat 这些）走它同名的接口。
	TypeOllama = "ollama"
)

// idPattern 限定上游 id 的写法：它会出现在接口地址、路由配置和日志里，只放心的字符才收。
var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Upstream 是接入网关的一个 AI 服务（上游）。
type Upstream struct {
	// ID 是上游在网关内的唯一标识；路由、日志都用它引用这个上游，开始使用后不要再改。
	ID string `json:"id"`
	// Name 是显示名称，可以留空（留空时直接显示 ID）。
	Name string `json:"name"`
	// Type 决定用哪个适配器和上游通信，如 ollama。
	Type string `json:"type"`
	// BaseURL 是上游的根地址，如 http://127.0.0.1:11434。
	BaseURL string `json:"baseUrl"`
}

// DisplayName 是给人看的名字。
func (u Upstream) DisplayName() string {
	if u.Name != "" {
		return u.Name
	}
	return u.ID
}

// Model 是上游提供的一个模型，已经整理成网关内的统一表示：
// 各上游自己的字段在这里归一，之后的路由与转换规则只认这一种。
type Model struct {
	// ID 是调用这个上游时要传的模型名，如 qwen2.5:7b。
	ID string `json:"id"`
	// Family 是模型所属的家族，如 llama、qwen2；上游没有给出时为空。
	Family string `json:"family,omitempty"`
	// ParameterSize 是参数规模的原样描述，如 7.6B。
	ParameterSize string `json:"parameterSize,omitempty"`
	// Quantization 是量化等级的原样描述，如 Q4_K_M。
	Quantization string `json:"quantization,omitempty"`
	// SizeBytes 是模型文件占用的字节数。
	SizeBytes int64 `json:"sizeBytes,omitempty"`
	// ModifiedAt 是模型的修改时间，上游没有给出时为零值。
	ModifiedAt time.Time `json:"modifiedAt,omitzero"`
	// Raw 是这个模型在上游的模型列表里的原样条目（Ollama 的 /api/tags 里的一项），是一个 JSON 对象的文本，
	// Ollama 写法的模型列表原样交回时用它。上游没有给时为空。它不进管理接口的应答：管理接口只认上面整理过的字段。
	Raw string `json:"-"`
}

// Status 是探测一个上游的结果。
type Status struct {
	// Latency 是这次探测的往返耗时。
	Latency time.Duration
	// Version 是上游服务的版本号，取不到时为空。
	Version string
}

// ErrNotFound 表示没有这个 id 对应的上游。
var ErrNotFound = errors.New("上游不存在")

// ValidateOne 检查一个上游的取值：id 的写法、类型是否受支持、地址是否完整。有问题时返回给使用者看的说明。
func ValidateOne(u Upstream) error {
	return validate(u)
}

// validate 检查一个上游的配置取值。
func validate(u Upstream) error {
	if !idPattern.MatchString(u.ID) {
		return errors.New("id 只能由字母、数字、. _ - 组成，以字母或数字开头，且不超过 64 个字符")
	}
	if _, ok := providers[u.Type]; !ok {
		return errors.New("type 必须是 " + supportedTypes())
	}
	return validateBaseURL(u.BaseURL)
}

func validateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("baseUrl 必须是完整的 http 或 https 地址，如 http://127.0.0.1:11434")
	}
	if u.User != nil {
		return errors.New("baseUrl 里不能带账号密码")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errors.New("baseUrl 不能带查询参数或锚点")
	}
	return nil
}

// supportedTypes 列出全部受支持的类型，用在配置校验和出错提示里。
func supportedTypes() string {
	return strings.Join(slices.Sorted(maps.Keys(providers)), " / ")
}
