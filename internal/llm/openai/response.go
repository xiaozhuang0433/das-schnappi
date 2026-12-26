package openai

import (
	"bytes"
	"encoding/json"
	"errors"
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
	start := bytes.IndexByte(body, '{')
	if start < 0 {
		return body
	}
	end := bytes.LastIndexByte(body, '}')
	if end < start {
		return body
	}
	want := jsonString(model)
	changed := false
	var out bytes.Buffer
	_, err := writeMembers(&out, body[start:end+1], func(name string, value json.RawMessage) json.RawMessage {
		if name == "model" && !bytes.Equal(value, want) {
			changed = true
			return want
		}
		return value
	})
	if err != nil || !changed {
		return body
	}
	// 对象前后的部分（data: 这个前缀、换行）照旧
	result := make([]byte, 0, len(body)+out.Len()+2-(end+1-start))
	result = append(result, body[:start]...)
	result = append(result, '{')
	result = append(result, out.Bytes()...)
	result = append(result, '}')
	result = append(result, body[end+1:]...)
	return result
}

// WriteStreamError 在流已经开始之后写出一条错误。按 OpenAI 的做法不再写结束标记，由调用方按错误处理。
func WriteStreamError(w io.Writer, err error) error {
	_, body := ErrorBody(err)
	data, err := json.Marshal(body)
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
