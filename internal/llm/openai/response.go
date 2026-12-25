package openai

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// 响应里 object 字段的取值。
const (
	ObjectCompletion = "chat.completion"
	ObjectChunk      = "chat.completion.chunk"
)

// FinishToolCalls 表示模型这一轮要调用工具：调用方执行完工具、把结果送回来之后，对话接着进行。
const FinishToolCalls llm.FinishReason = "tool_calls"

// Message 是非流式应答里的消息。Refusal 保持为 null：网关不会替模型拒答。
type Message struct {
	Role string `json:"role"`
	// Content 是模型说的话。模型只发起了工具调用、一个字没说时是 null：OpenAI 就是这样返回的。
	Content *string `json:"content"`
	Refusal *string `json:"refusal"`
	// ToolCalls 是模型发起的工具调用；没有调用工具时没有这个字段。
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
}

// ToolCall 是应答里模型发起的一次工具调用。
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction 是被调用的工具和它的参数。Arguments 是一个 JSON 对象的文本，调用方自己解析。
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolCallDelta 是流式应答里的一个工具调用。Index 说明它是这次应答里的第几个工具调用。
// 网关给出的一次工具调用是完整的：标识、名字、参数都在同一个分片里，调用方不用再拼。
type ToolCallDelta struct {
	Index    int              `json:"index"`
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

// delta 是流式应答里的一个分片带来的那一部分消息。流式里只有第一个分片带角色，其余分片的 role 省略。
type delta struct {
	Role string `json:"role,omitempty"`
	// Content 是这一段的文本。这一段只有工具调用、没有文本时是 null。
	Content   *string         `json:"content"`
	Refusal   *string         `json:"refusal"`
	ToolCalls []ToolCallDelta `json:"tool_calls,omitempty"`
}

// Choice 是一个候选结果。
type Choice struct {
	Index        int              `json:"index"`
	Message      Message          `json:"message"`
	Logprobs     any              `json:"logprobs"`
	FinishReason llm.FinishReason `json:"finish_reason"`
}

// ChatCompletion 是一次完整的对话响应。
type ChatCompletion struct {
	ID                string    `json:"id"`
	Object            string    `json:"object"`
	Created           int64     `json:"created"`
	Model             string    `json:"model"`
	SystemFingerprint string    `json:"system_fingerprint"`
	Choices           []Choice  `json:"choices"`
	Usage             llm.Usage `json:"usage"`
}

// 流式响应里的一个分片。
type chunk struct {
	ID                string        `json:"id"`
	Object            string        `json:"object"`
	Created           int64         `json:"created"`
	Model             string        `json:"model"`
	SystemFingerprint string        `json:"system_fingerprint"`
	Choices           []chunkChoice `json:"choices"`
	Usage             *llm.Usage    `json:"usage,omitempty"`
}

type chunkChoice struct {
	Index        int               `json:"index"`
	Delta        delta             `json:"delta"`
	Logprobs     any               `json:"logprobs"`
	FinishReason *llm.FinishReason `json:"finish_reason"`
}

// Encoder 把中间格式的响应编码成 OpenAI 格式：完整的响应，或者流式响应（SSE）。
type Encoder struct {
	ID      string
	Model   string
	Created int64
	// Fingerprint 是 system_fingerprint 字段，标识背后是哪一类上游，比如 fp_ollama。
	Fingerprint string
	// IncludeUsage 表示流式响应要在最后附带 token 用量。
	IncludeUsage bool

	started bool
	// toolCalls 是这次响应里已经编码过的工具调用个数，也是下一个工具调用的序号。
	toolCalls int
}

// newToolCallID 给上游没有编号的工具调用生成标识，写法照 OpenAI 的：call_ 加一串字母数字。
// 做成变量只是为了测试里能换成固定的。
var newToolCallID = func() string {
	return "call_" + strings.ToLower(rand.Text()[:24])
}

func text(s string) *string { return &s }

// Completion 把一次完整的对话响应编码成 OpenAI 格式。
func (e *Encoder) Completion(res *llm.ChatResponse) *ChatCompletion {
	reason := e.finishReason(res.FinishReason, len(res.ToolCalls) > 0)
	message := Message{Role: "assistant", Content: text(res.Content)}
	if len(res.ToolCalls) > 0 {
		message.ToolCalls = e.encodeToolCalls(res.ToolCalls)
		if res.Content == "" {
			message.Content = nil
		}
	}
	return &ChatCompletion{
		ID:                e.ID,
		Object:            ObjectCompletion,
		Created:           e.Created,
		Model:             e.Model,
		SystemFingerprint: e.Fingerprint,
		Choices:           []Choice{{Message: message, FinishReason: reason}},
		Usage:             res.Usage,
	}
}

// Event 把流式的一个事件写成 SSE 数据行。流的第一条数据带着角色；带结束信息的事件之后流就结束了。
// 一次工具调用写成一个分片：序号、标识、工具名和完整的参数都在里面。
func (e *Encoder) Event(w io.Writer, ev llm.StreamEvent) error {
	if !e.started {
		e.started = true
		if err := e.write(w, e.chunk(chunkChoice{Delta: delta{Role: "assistant", Content: text("")}})); err != nil {
			return err
		}
	}
	if ev.Delta != "" {
		if err := e.write(w, e.chunk(chunkChoice{Delta: delta{Content: text(ev.Delta)}})); err != nil {
			return err
		}
	}
	// 一次工具调用写成一个分片，和 OpenAI 一样：有的调用方一次只认一个
	for _, call := range ev.ToolCalls {
		deltas := []ToolCallDelta{e.encodeToolCallDelta(call)}
		if err := e.write(w, e.chunk(chunkChoice{Delta: delta{ToolCalls: deltas}})); err != nil {
			return err
		}
	}
	if !ev.Done {
		return nil
	}

	if err := e.write(w, e.chunk(chunkChoice{
		Delta:        delta{Content: text("")},
		FinishReason: reasonPointer(e.finishReason(ev.FinishReason, e.toolCalls > 0)),
	})); err != nil {
		return err
	}
	if e.IncludeUsage {
		// 用量单独成一个分片，按 OpenAI 的约定它的 choices 是空数组
		usage := ev.Usage
		last := e.chunk()
		last.Choices = []chunkChoice{}
		last.Usage = &usage
		return e.write(w, last)
	}
	return nil
}

// Done 写出流的结束标记。
func (e *Encoder) Done(w io.Writer) error {
	_, err := fmt.Fprint(w, "data: [DONE]\n\n")
	return err
}

// Failed 在流已经开始之后写出一条错误。按 OpenAI 的做法不再写结束标记，由调用方按错误处理。
func (e *Encoder) Failed(w io.Writer, err error) error {
	_, body := ErrorBody(err)
	return e.write(w, body)
}

func (e *Encoder) write(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", data)
	return err
}

// finishReason 决定写进应答的结束原因：模型正常说完、但这一轮发起了工具调用时，是 tool_calls 而不是 stop。
func (e *Encoder) finishReason(reason llm.FinishReason, hasToolCalls bool) llm.FinishReason {
	if reason == "" {
		reason = llm.FinishStop
	}
	if reason == llm.FinishStop && hasToolCalls {
		return FinishToolCalls
	}
	return reason
}

// encodeToolCalls 把模型这一轮发起的工具调用编码成 OpenAI 的样子，并记下个数。
func (e *Encoder) encodeToolCalls(calls []llm.ToolCall) []ToolCall {
	out := make([]ToolCall, 0, len(calls))
	for _, call := range calls {
		out = append(out, e.encodeToolCall(call))
	}
	return out
}

// encodeToolCallDelta 编码流式里的一个工具调用：Index 是它在这次响应里的序号。
func (e *Encoder) encodeToolCallDelta(call llm.ToolCall) ToolCallDelta {
	tc := e.encodeToolCall(call)
	// encodeToolCall 把记着的个数加了 1，所以这次调用的序号是个数减 1
	return ToolCallDelta{Index: e.toolCalls - 1, ID: tc.ID, Type: tc.Type, Function: tc.Function}
}

// encodeToolCall 编码一次工具调用。上游没有给标识的由网关编一个；参数的 JSON 文本原样带出。
func (e *Encoder) encodeToolCall(call llm.ToolCall) ToolCall {
	id := call.ID
	if id == "" {
		id = newToolCallID()
	}
	arguments := strings.TrimSpace(call.Arguments)
	if arguments == "" {
		arguments = "{}"
	}
	e.toolCalls++
	return ToolCall{ID: id, Type: "function", Function: ToolCallFunction{Name: call.Name, Arguments: arguments}}
}

// chunk 构造一个流式分片，带上每个分片都有的字段。
func (e *Encoder) chunk(choices ...chunkChoice) chunk {
	return chunk{
		ID:                e.ID,
		Object:            ObjectChunk,
		Created:           e.Created,
		Model:             e.Model,
		SystemFingerprint: e.Fingerprint,
		Choices:           choices,
	}
}

// Model 是 GET /v1/models 列表里的一项。
type Model struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	// OwnedBy 写的是提供这个模型的上游。
	OwnedBy string `json:"owned_by"`
}

// ModelList 是 GET /v1/models 的响应。
type ModelList struct {
	Object string  `json:"object"`
	Data   []Model `json:"data"`
}

// NewModelList 构造模型列表的响应；没有模型时 data 是空数组。
func NewModelList(models []Model) *ModelList {
	if models == nil {
		models = []Model{}
	}
	for i := range models {
		models[i].Object = "model"
	}
	return &ModelList{Object: "list", Data: models}
}

// Error 是 OpenAI 格式的错误响应体。
type Error struct {
	Message string  `json:"message"`
	Type    string  `json:"type"`
	Param   *string `json:"param"`
	Code    *string `json:"code"`
}

type errorEnvelope struct {
	Error Error `json:"error"`
}

// ErrorBody 把错误编码成 OpenAI 格式的响应体，并给出该用的 HTTP 状态码。
// 不是 *llm.Error 的错误按网关内部错误处理，不把内部细节透给调用方。
func ErrorBody(err error) (int, any) {
	var e *llm.Error
	if !errors.As(err, &e) {
		e = llm.NewError(500, llm.TypeServer, "internal_error", "网关内部错误")
	}
	body := Error{Message: e.Message, Type: e.Type, Code: optional(e.Code), Param: optional(e.Param)}
	return e.Status, errorEnvelope{Error: body}
}

// optional 把空字符串转成 null：OpenAI 的错误体里没有的字段是 null，不是空字符串。
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func reasonPointer(r llm.FinishReason) *llm.FinishReason { return &r }
