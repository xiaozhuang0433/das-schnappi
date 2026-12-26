// Package ollama 是入口协议：Ollama 自己的写法（/api/chat、/api/generate、/api/embed、/api/show）。
//
// 给只会说 Ollama 格式的客户端用：把网关当成一台 Ollama 来连。它和别的入口一样是薄转发：
// 网关只解码自己要用的 model（选去处）和 stream（决定怎么转发应答），其余的字段原样留给上游，应答也原样交回。
// 这里只有「解析请求」和「把网关自己的错误写成 Ollama 的格式」两件事。
package ollama

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// DecodeRequest 把 Ollama 写法的对话、生成、向量、模型详情请求体解析成中间格式。
//
// 只解码网关自己要用的 model（选去处）和 stream（决定怎么转发应答）。
// 对话的 messages、生成的 prompt、向量的 input 这些一律不看在不在，网关不比上游严：
// Ollama 自己就收不带消息、不带提示的请求（只把模型加载起来，或者配合 keep_alive 卸掉），options、think、
// keep_alive、format 这些网关不解释，原样留在 Fields 里，转发时带给上游。
//
// stream 没写时算是流式：Ollama 的对话和生成默认就是流式的，和 OpenAI 的那几个接口相反。
func DecodeRequest(body []byte, endpoint llm.Endpoint) (*llm.RelayRequest, error) {
	fields, err := llm.DecodeObject(body)
	if err != nil {
		return nil, err
	}
	req := &llm.RelayRequest{Endpoint: endpoint, Fields: fields}
	if endpoint == llm.EndpointOllamaShow {
		req.Model, err = showModel(fields)
	} else {
		req.Model, err = llm.RequiredString(fields["model"], "model")
	}
	if err != nil {
		return nil, err
	}
	if endpoint.Streams() {
		if req.Stream, err = llm.OptionalBool(fields["stream"], "stream", true); err != nil {
			return nil, err
		}
	}
	return req, nil
}

// showModel 取要查哪个模型的详情：Ollama 先看 model，没有（没写、null、空的）再看旧写法的 name；两个都没有才算缺。
func showModel(fields map[string]json.RawMessage) (string, error) {
	var model string
	if raw := fields["model"]; len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &model); err != nil {
			return "", llm.BadParameter("model", "参数 model 的类型不对")
		}
		if model != "" {
			return model, nil
		}
	}
	if name, err := llm.RequiredString(fields["name"], "name"); err == nil {
		return name, nil
	}
	return "", llm.BadParameter("model", "必须提供 model")
}

// errorBody 是 Ollama 的错误体：一个 error 字段，值是说明。
type errorBody struct {
	Error string `json:"error"`
}

// ErrorBody 把错误编码成 Ollama 格式的错误响应体，并给出该用的 HTTP 状态码。
// 不是 *llm.Error 的错误按网关内部错误处理，不把内部细节透给调用方。
func ErrorBody(err error) (int, any) {
	e := llm.Visible(err)
	return e.Status, errorBody{Error: e.Message}
}

// WriteStreamError 在流已经开始之后写出一条错误：一行 {"error": "…"}。Ollama 自己在流里报错就是这么写的。
// 按它的做法不再写收尾的那一行（done 为 true），由调用方按错误处理。
func WriteStreamError(w io.Writer, err error) error {
	e := llm.Visible(err)
	data, err := json.Marshal(errorBody{Error: e.Message})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", data)
	return err
}
