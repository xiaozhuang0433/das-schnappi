// Package llm 定义网关内部的统一表示（中间格式），以及可以直接返回给调用方的错误。
//
// 入口协议的请求先解码成它，转换规则作用于它，再由各上游的适配器把它编码成上游自己的格式。
// 入口有 N 种协议、上游有 M 种时，只需要 N + M 套编解码，而不是 N × M 套两两转换。
//
// 中间格式只装网关自己要看的东西：模型名（用来选去处）和消息（用来过转换规则）。
// 请求里其余的部分网关不解释，原样带着走，由上游决定支不支持；应答也是原样交回调用方。
package llm

import (
	"encoding/json"
	"errors"
	"slices"
)

// Role 是消息的角色。各入口协议的角色在这里归一。
type Role string

// 消息角色。developer 来自 OpenAI，多数上游不认识它，要靠转换规则把它变成 system。
// tool 是工具执行的结果：模型发起工具调用（见 Message.ToolCalls）之后，调用方用这个角色把结果送回来。
const (
	RoleSystem    Role = "system"
	RoleDeveloper Role = "developer"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// Message 是一条对话消息在网关眼里的样子：转换规则只看这几个字段。
type Message struct {
	Role Role
	// Content 是消息里的文字。内容块数组里的文字按先后拼成一段；没有文字（比如只有图片）时为空。
	Content string
	// ToolCalls 是模型在这一轮里发起的工具调用。只有 assistant 消息有：
	// 调用方把之前应答里的工具调用连同历史发回来时带着它。
	ToolCalls []ToolCall
	// ToolCallID 是这条工具结果对应的那次调用的标识，Name 是被执行的工具名。只有 tool 消息有。
	ToolCallID string
	Name       string
	// Opaque 表示消息里有网关不解释的内容：图片这类内容块，或者旧的函数调用。
	// 这类消息转换规则只挪位置，不改写它。
	Opaque bool
	// Raw 是这条消息在调用方请求里的原样写法。转发时原样交给上游，规则改过的地方才动（见 openai.EncodeChatRequest）。
	Raw json.RawMessage
}

// ToolCall 是模型发起的一次工具调用。
type ToolCall struct {
	// ID 是这次调用的标识，调用方回传工具结果时靠它对应。
	ID string
	// Name 是要调用的工具名。
	Name string
	// Arguments 是调用参数：在 OpenAI 的写法里是一个 JSON 对象的文本。
	Arguments string
}

// ChatRequest 是一次对话请求的中间格式。
type ChatRequest struct {
	// Model 是模型名。
	Model    string
	Messages []Message
	// Stream 为 true 时上游按流式应答。
	Stream bool
	// Fields 是请求里其余的顶层字段，原样保留：转发时原样带给上游，由上游决定支不支持。
	// model、messages 网关要用，单独解出来了，不在其中。
	Fields map[string]json.RawMessage
}

// Clone 返回一份内容相同的副本。消息列表（连同其中的工具调用）是新的一份：之后的结构转换会就地修改请求，
// 改副本不会动到原来那份。Raw 和 Fields 不会被改写，照旧共用。
func (r *ChatRequest) Clone() *ChatRequest {
	out := *r
	out.Messages = make([]Message, len(r.Messages))
	for i, m := range r.Messages {
		// 切片的切片：slices.Clone 只复制最外面一层
		m.ToolCalls = slices.Clone(m.ToolCalls)
		out.Messages[i] = m
	}
	return &out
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

// Visible 取出可以直接交给调用方的错误。不是 *Error 的错误按网关内部错误处理，不把内部细节透给调用方。
// 各入口协议把它编码成自己的错误格式，见 openai、anthropic、ollama 这几个包。
func Visible(err error) *Error {
	var e *Error
	if !errors.As(err, &e) {
		return NewError(500, TypeServer, "internal_error", "网关内部错误")
	}
	return e
}
