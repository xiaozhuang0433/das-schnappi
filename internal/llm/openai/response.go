package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// RewriteModel 把 OpenAI 格式的应答里的 model 换成调用方请求的模型名。
// 经路由转发时两者不一样：调用方请求的是路由名，上游应答里写的是上游那边的模型名。
//
// body 可以是一个完整的应答体，也可以是流里的一行（data: {…}）。只动 model 这一个字段，其余的原样保留；
// 本来就是这个名字、没有这个字段、不是 JSON 对象时原样返回。
func RewriteModel(body []byte, model string) []byte {
	start, end, ok := outerObject(body)
	if !ok {
		return body
	}
	patched, changed := setMember(body[start:end], "model", jsonString(model))
	if !changed {
		return body
	}
	// 对象前后的部分（data: 这个前缀、换行）照旧
	result := make([]byte, 0, len(body)+len(patched)-(end-start))
	result = append(result, body[:start]...)
	result = append(result, patched...)
	return append(result, body[end:]...)
}

// RewriteResponseModel 把 Responses 格式的应答里的 model 换成调用方请求的模型名，用处和 RewriteModel 一样。
// Responses 的应答里模型名有两个地方：非流式的应答体在顶层，流式的事件在 response 对象里面。两处都会换，别的不动。
func RewriteResponseModel(body []byte, model string) []byte {
	return RewriteNestedModel(body, "response", model)
}

// RewriteNestedModel 把一种应答里的 model 换成调用方请求的模型名，用处和 RewriteModel 一样。
// 这种写法里模型名有两个地方：非流式的应答体在顶层，流式的事件在 nested 这个对象里面（Responses 是 response，
// Anthropic 的 Messages 是 message_start 事件里的 message）。两处都会换，别的不动：没有这个字段的事件原样返回。
func RewriteNestedModel(body []byte, nested, model string) []byte {
	start, end, ok := outerObject(body)
	if !ok {
		return body
	}
	object, want, changed := body[start:end], jsonString(model), false
	patched := object
	if p, ok := setMember(object, "model", want); ok {
		patched, changed = p, true
	}
	if innerObject, ok := member(patched, nested); ok && len(innerObject) > 0 && innerObject[0] == '{' {
		if inner, ok := setMember(innerObject, "model", want); ok {
			patched, _ = setMember(patched, nested, inner)
			changed = true
		}
	}
	if !changed {
		return body
	}
	result := make([]byte, 0, len(body)+len(patched)-(end-start))
	result = append(result, body[:start]...)
	result = append(result, patched...)
	return append(result, body[end:]...)
}

// outerObject 找出 body 里最外层的 JSON 对象，返回它在 body 里的起止位置（含头不含尾）。
// body 可以是一个完整的应答体，也可以是流里的一行（data: {…}）。找不到时 ok 为 false。
func outerObject(body []byte) (start, end int, ok bool) {
	start = bytes.IndexByte(body, '{')
	if start < 0 {
		return 0, 0, false
	}
	end = bytes.LastIndexByte(body, '}')
	if end < start {
		return 0, 0, false
	}
	return start, end + 1, true
}

// setMember 把一个 JSON 对象顶层的 name 成员换成 value，其余的成员（连同先后）原样保留，返回新的对象。
// 没有这个成员、它本来就是这个值，或者 object 不是完整的 JSON 对象时 ok 为 false。
func setMember(object []byte, name string, value json.RawMessage) ([]byte, bool) {
	changed := false
	var out bytes.Buffer
	_, err := writeMembers(&out, object, func(n string, v json.RawMessage) json.RawMessage {
		if n != name || bytes.Equal(v, value) {
			return v
		}
		changed = true
		return value
	})
	if err != nil || !changed {
		return nil, false
	}
	return append(append([]byte{'{'}, out.Bytes()...), '}'), true
}

// member 取出一个 JSON 对象顶层的 name 成员的值；没有这个成员，或者 object 不是完整的 JSON 对象时 ok 为 false。
func member(object []byte, name string) (json.RawMessage, bool) {
	var found json.RawMessage
	var out bytes.Buffer
	_, err := writeMembers(&out, object, func(n string, v json.RawMessage) json.RawMessage {
		if n == name {
			found = v
		}
		return v
	})
	return found, err == nil && len(found) > 0
}

// WriteStreamError 在流已经开始之后写出一条错误。按 OpenAI 的做法不再写结束标记，由调用方按错误处理。
// 对话、文本补全的流用的是这一种。
func WriteStreamError(w io.Writer, err error) error {
	_, body := ErrorBody(err)
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", data)
	return err
}

// responsesError 是 Responses 的流里一条错误的写法：一个 error 事件。
type responsesError struct {
	Type    string  `json:"type"`
	Code    *string `json:"code"`
	Message string  `json:"message"`
	Param   *string `json:"param"`
}

// WriteResponsesStreamError 在 Responses 的流已经开始之后写出一条错误：一个 error 事件（event: error）。
// 和 WriteStreamError 一样不再写收尾的事件，由调用方按错误处理。
func WriteResponsesStreamError(w io.Writer, err error) error {
	e := callerError(err)
	data, err := json.Marshal(responsesError{Type: "error", Code: optional(e.Code), Message: e.Message, Param: optional(e.Param)})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: error\ndata: %s\n\n", data)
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

// Error 是 OpenAI 格式的错误响应体里的那一项（{"error": …} 里面）。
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
	e := callerError(err)
	body := Error{Message: e.Message, Type: e.Type, Code: optional(e.Code), Param: optional(e.Param)}
	return e.Status, errorEnvelope{Error: body}
}

// callerError 取出可以直接交给调用方的错误。不是 *llm.Error 的错误按网关内部错误处理，不把内部细节透给调用方。
func callerError(err error) *llm.Error {
	return llm.Visible(err)
}

// optional 把空字符串转成 null：OpenAI 的错误体里没有的字段是 null，不是空字符串。
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
