package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// 响应里 object 字段的取值。
const (
	ObjectCompletion = "chat.completion"
	ObjectChunk      = "chat.completion.chunk"
)

// Message 是响应里的消息。Refusal 保持为 null：网关不会替模型拒答。
// 流式响应里只有第一个分片带角色，其余分片的 role 省略。
type Message struct {
	Role    string  `json:"role,omitempty"`
	Content string  `json:"content"`
	Refusal *string `json:"refusal"`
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
	Delta        Message           `json:"delta"`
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
}

// Completion 把一次完整的对话响应编码成 OpenAI 格式。
func (e *Encoder) Completion(res *llm.ChatResponse) *ChatCompletion {
	reason := res.FinishReason
	if reason == "" {
		reason = llm.FinishStop
	}
	return &ChatCompletion{
		ID:                e.ID,
		Object:            ObjectCompletion,
		Created:           e.Created,
		Model:             e.Model,
		SystemFingerprint: e.Fingerprint,
		Choices:           []Choice{{Message: Message{Role: "assistant", Content: res.Content}, FinishReason: reason}},
		Usage:             res.Usage,
	}
}

// Event 把流式的一个事件写成 SSE 数据行。流的第一条数据带着角色；带结束信息的事件之后流就结束了。
func (e *Encoder) Event(w io.Writer, ev llm.StreamEvent) error {
	if !e.started {
		e.started = true
		if err := e.write(w, e.chunk(chunkChoice{Delta: Message{Role: "assistant"}})); err != nil {
			return err
		}
	}
	if ev.Delta != "" {
		if err := e.write(w, e.chunk(chunkChoice{Delta: Message{Content: ev.Delta}})); err != nil {
			return err
		}
	}
	if !ev.Done {
		return nil
	}

	reason := ev.FinishReason
	if reason == "" {
		reason = llm.FinishStop
	}
	if err := e.write(w, e.chunk(chunkChoice{FinishReason: &reason})); err != nil {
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
