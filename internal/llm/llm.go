// Package llm 定义网关内部的统一表示（中间格式），以及可以直接返回给调用方的错误。
//
// 入口协议的请求先解码成它，转换规则作用于它，再由各上游的适配器把它编码成上游自己的格式。
// 入口有 N 种协议、上游有 M 种时，只需要 N + M 套编解码，而不是 N × M 套两两转换。
package llm

import (
	"encoding/json"
	"slices"
)

// Role 是消息的角色。各入口协议的角色在这里归一。
type Role string

// 消息角色。developer 来自 OpenAI，目前只有部分上游认识它，其余的要靠转换规则把它变成 system。
// tool 是工具执行的结果：模型发起工具调用（见 Message.ToolCalls）之后，调用方用这个角色把结果送回来。
const (
	RoleSystem    Role = "system"
	RoleDeveloper Role = "developer"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Message 是一条对话消息：承载文本，以及工具调用、工具执行的结果。
type Message struct {
	Role    Role
	Content string
	// ToolCalls 是模型在这一轮里发起的工具调用，可以有好几个。只有 assistant 消息有：
	// 调用方把之前应答里的工具调用连同历史发回来时带着它。
	ToolCalls []ToolCall
	// ToolCallID 是这条工具结果对应的那次调用的标识，Name 是被执行的工具名。只有 tool 消息有。
	ToolCallID string
	Name       string
}

// ToolCall 是模型发起的一次工具调用。
type ToolCall struct {
	// ID 是这次调用的标识，调用方回传工具结果时靠它对应。上游没有给出时为空，由入口协议在应答里自己编号。
	ID string
	// Name 是要调用的工具名。
	Name string
	// Arguments 是调用参数：一个 JSON 对象的文本。
	Arguments string
}

// Tool 是调用方提供、模型可以调用的一个工具。
type Tool struct {
	Name        string
	Description string
	// Parameters 是参数的 JSON Schema；调用方没有给出时为 nil。
	Parameters json.RawMessage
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
	// Tools 是模型可以调用的工具；为空时模型不能调用工具。
	Tools []Tool
	// ParallelToolCalls 为 false 时，一次应答里最多只交给调用方一个工具调用；为 nil 或 true 时不限。
	ParallelToolCalls *bool
}

// Clone 返回一份内容相同的副本。消息列表（连同其中的工具调用）、停止词是新的一份：之后的结构转换会就地修改请求，
// 改副本不会动到原来那份。采样参数的取值不会被修改，工具定义也不会被改，指针和它们照旧共用。
func (r *ChatRequest) Clone() *ChatRequest {
	out := *r
	out.Messages = make([]Message, len(r.Messages))
	for i, m := range r.Messages {
		// 切片的切片：slices.Clone 只复制最外面一层
		m.ToolCalls = slices.Clone(m.ToolCalls)
		out.Messages[i] = m
	}
	out.Stop = slices.Clone(r.Stop)
	out.Tools = slices.Clone(r.Tools)
	return &out
}

// ChatResponse 是一次完整的对话响应。
type ChatResponse struct {
	Content string
	// ToolCalls 是模型这次发起的工具调用；模型没有调用工具时为空。它可以和 Content 同时有：有的模型一边说话一边调用。
	ToolCalls    []ToolCall
	FinishReason FinishReason
	Usage        Usage
}

// StreamEvent 是流式响应里的一个事件：一段新增的文本、这一段里模型发起的工具调用、结束信息。三者可以同时出现。
type StreamEvent struct {
	// Delta 是这一段新增的文本，可以为空。
	Delta string
	// ToolCalls 是这一段里模型发起的工具调用，是完整的调用、不是一点点拼起来的片段。
	// 上游给出调用之后不会再重复给出，所以每个调用只出现在一个事件里。
	ToolCalls []ToolCall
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
