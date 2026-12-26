// Package anthropic 是入口协议：Anthropic 的 Messages 写法（POST /v1/messages）。
//
// 和 OpenAI 那几种一样是原样转发：网关只解码自己要用的 model、stream 和必有的 messages，其余的字段原样留给上游；
// 应答也原样交回。这里只有「解析请求」和「把网关自己的错误写成 Anthropic 的格式」两件事。
package anthropic

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// DecodeRequest 把 Anthropic 格式的请求体解析成中间格式。
//
// 只解码网关自己要用的：model（选去处）、stream（决定怎么转发应答），以及这个接口必有的 messages 在不在。
// max_tokens、system、tools、thinking 这些网关不解释：原样留在 Fields 里，转发时带给上游，支不支持由上游决定
// （比如 max_tokens 是 Anthropic 要求必填的，缺了由上游报错，网关照转）。
func DecodeRequest(body []byte) (*llm.RelayRequest, error) {
	fields, err := llm.DecodeObject(body)
	if err != nil {
		return nil, err
	}
	req := &llm.RelayRequest{Endpoint: llm.EndpointMessages, Fields: fields}
	if req.Model, err = llm.RequiredString(fields["model"], "model"); err != nil {
		return nil, err
	}
	if req.Stream, err = llm.OptionalBool(fields["stream"], "stream", false); err != nil {
		return nil, err
	}
	if raw := fields["messages"]; len(raw) == 0 || string(raw) == "null" {
		return nil, llm.BadParameter("messages", "必须提供 messages")
	}
	return req, nil
}

// errorObject 是 Anthropic 的错误体里 error 里面的那一项。
type errorObject struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type errorEnvelope struct {
	Type  string      `json:"type"`
	Error errorObject `json:"error"`
}

// ErrorBody 把错误编码成 Anthropic 格式的错误响应体，并给出该用的 HTTP 状态码。
// Anthropic 只用几种错误类型，按状态码对号：400 是 invalid_request_error、401 是 authentication_error、404 是 not_found_error，其余见 errorType。
// 不是 *llm.Error 的错误按网关内部错误处理，不把内部细节透给调用方。
func ErrorBody(err error) (int, any) {
	e := llm.Visible(err)
	return e.Status, errorEnvelope{Type: "error", Error: errorObject{Type: errorType(e.Status), Message: e.Message}}
}

// errorType 是一个 HTTP 状态码在 Anthropic 的写法里对应的错误类型。
func errorType(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	}
	// 网关和上游的问题（500、501、502、503 这些）
	return "api_error"
}

// streamError 是 Anthropic 的流里一条错误的写法：一个 error 事件。
type streamError struct {
	Type  string      `json:"type"`
	Error errorObject `json:"error"`
}

// WriteStreamError 在流已经开始之后写出一条错误：一个 error 事件（event: error）。
// 按 Anthropic 的做法不再写收尾的事件（message_stop），由调用方按错误处理。
func WriteStreamError(w io.Writer, err error) error {
	e := llm.Visible(err)
	data, err := json.Marshal(streamError{Type: "error", Error: errorObject{Type: errorType(e.Status), Message: e.Message}})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: error\ndata: %s\n\n", data)
	return err
}
