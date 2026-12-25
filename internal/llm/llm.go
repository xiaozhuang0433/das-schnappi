// Package llm 定义网关内部的统一表示（中间格式），以及可以直接返回给调用方的错误。
//
// 入口协议的请求先解码成它，转换规则作用于它，再由各上游的适配器把它编码成上游自己的格式。
// 入口有 N 种协议、上游有 M 种时，只需要 N + M 套编解码，而不是 N × M 套两两转换。
package llm

import "slices"

// Role 是消息的角色。各入口协议的角色在这里归一。
type Role string

// 消息角色。developer 来自 OpenAI，目前只有部分上游认识它，其余的要靠转换规则把它变成 system。
const (
	RoleSystem    Role = "system"
	RoleDeveloper Role = "developer"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// Message 是一条对话消息。目前只承载文本，多模态内容和工具调用之后加。
type Message struct {
	Role    Role
	Content string
}

// FinishReason 是生成结束的原因。
type FinishReason string

const (
	// FinishStop 表示模型正常说完了。
	FinishStop FinishReason = "stop"
	// FinishLength 表示达到了生成长度的上限，话没说完。
	FinishLength FinishReason = "length"
)

// Usage 是一次请求消耗的 token 数。字段的 JSON 名沿用 OpenAI 的叫法。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// ChatRequest 是一次对话请求的中间格式。
// 采样参数都是指针：为 nil 表示调用方没有设置，沿用上游自己的默认值，不和「设置为 0」混淆。
type ChatRequest struct {
	// Model 是模型名。
	Model    string
	Messages []Message

	Temperature      *float64
	TopP             *float64
	MaxTokens        *int
	Stop             []string
	Seed             *int
	FrequencyPenalty *float64
	PresencePenalty  *float64
	// JSONMode 要求上游输出合法的 JSON。
	JSONMode bool
	// Stream 为 true 时按流式返回。
	Stream bool
	// IncludeUsage 表示流式请求要在最后附带 token 用量。
	IncludeUsage bool
}

// Clone 返回一份内容相同的副本。消息列表和停止词是新的一份：之后的结构转换会就地修改请求，
// 改副本不会动到原来那份。采样参数的取值不会被修改，指针照旧共用。
func (r *ChatRequest) Clone() *ChatRequest {
	out := *r
	out.Messages = slices.Clone(r.Messages)
	out.Stop = slices.Clone(r.Stop)
	return &out
}

// ChatResponse 是一次完整的对话响应。
type ChatResponse struct {
	Content      string
	FinishReason FinishReason
	Usage        Usage
}

// StreamEvent 是流式响应里的一个事件：一段新增的文本，或者结束信息。两者可以同时出现。
type StreamEvent struct {
	// Delta 是这一段新增的文本，可以为空。
	Delta string
	// Done 为 true 表示上游结束了，之后不会再有事件；此时 FinishReason 和 Usage 有效。
	Done         bool
	FinishReason FinishReason
	Usage        Usage
}

// 错误分类，对应 Error 的 Type。
const (
	// TypeInvalidRequest 表示请求本身有问题，调用方改了再发。
	TypeInvalidRequest = "invalid_request_error"
	// TypeUpstream 表示上游连不上或者出了错。
	TypeUpstream = "upstream_error"
	// TypeServer 表示网关自己的错。
	TypeServer = "server_error"
)

// Error 是可以直接返回给调用方的错误，带着该用的 HTTP 状态码和说明。
type Error struct {
	Status  int
	Type    string
	Code    string
	Param   string
	Message string
}

func (e *Error) Error() string {
	return e.Message
}

// NewError 构造一个返回给调用方的错误；code 可以为空。
func NewError(status int, typ, code, message string) *Error {
	return &Error{Status: status, Type: typ, Code: code, Message: message}
}

// BadParameter 表示请求里的某个参数有问题。
func BadParameter(param, message string) *Error {
	return &Error{Status: 400, Type: TypeInvalidRequest, Param: param, Message: message}
}

// Unsupported 表示请求里用到了网关目前还不支持的东西（某个参数或内容类型）。
func Unsupported(thing, message string) *Error {
	return &Error{
		Status:  400,
		Type:    TypeInvalidRequest,
		Code:    "unsupported",
		Param:   thing,
		Message: message,
	}
}
