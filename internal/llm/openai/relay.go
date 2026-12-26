package openai

import (
	"encoding/json"
	"maps"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// DecodeRelayRequest 把 OpenAI 格式的向量、文本补全、Responses、重排请求体解析成中间格式。
//
// 和对话请求一样，网关只看 model（选去处）、stream（怎么转发应答；不是流式的接口不看它），
// 以及这个接口必有的一样在不在：向量和 Responses 是 input，文本补全是 prompt，重排是 query 和 documents。
// 这些怎么写、其余的参数网关都不解释：原样留在 Fields 里，转发时带给上游，由上游决定支不支持。
func DecodeRelayRequest(body []byte, endpoint llm.Endpoint) (*llm.RelayRequest, error) {
	fields, err := decodeObject(body)
	if err != nil {
		return nil, err
	}
	req := &llm.RelayRequest{Endpoint: endpoint, Fields: fields}
	if req.Model, err = requiredString(fields["model"], "model"); err != nil {
		return nil, err
	}
	if endpoint.Streams() {
		if req.Stream, err = decodeStream(fields["stream"]); err != nil {
			return nil, err
		}
	}
	switch endpoint {
	case llm.EndpointEmbeddings:
		switch raw := fields["input"]; {
		case len(raw) == 0 || string(raw) == "null":
			return nil, llm.BadParameter("input", "必须提供 input")
		case raw[0] == '[':
			// 请求体整体已经解析过一次，这里的数组一定是合法的
			var items []json.RawMessage
			_ = json.Unmarshal(raw, &items)
			if len(items) == 0 {
				return nil, llm.BadParameter("input", "input 不能是空数组")
			}
		}
	case llm.EndpointCompletions:
		if raw := fields["prompt"]; len(raw) == 0 || string(raw) == "null" {
			return nil, llm.BadParameter("prompt", "必须提供 prompt")
		}
	case llm.EndpointResponses:
		if raw := fields["input"]; len(raw) == 0 || string(raw) == "null" {
			return nil, llm.BadParameter("input", "必须提供 input")
		}
	case llm.EndpointRerank:
		// 写法沿用 Cohere、vLLM 的：query 是一段文字，documents 至少一条。top_n、return_documents 这些原样带给上游。
		if _, err = requiredString(fields["query"], "query"); err != nil {
			return nil, err
		}
		var documents []json.RawMessage
		if err := json.Unmarshal(fields["documents"], &documents); err != nil || len(documents) == 0 {
			return nil, llm.BadParameter("documents", "必须提供 documents，至少一条")
		}
	}
	return req, nil
}

// EncodeRelayRequest 把中间格式的请求还原成 OpenAI 格式的请求体，发给上游那边的模型 model。
// 只把 model 换成上游那边的名字，其余的字段原样带上；流式与否以中间格式为准，和对话请求一样。
func EncodeRelayRequest(req *llm.RelayRequest, model string) []byte {
	fields := make(map[string]json.RawMessage, len(req.Fields)+2)
	maps.Copy(fields, req.Fields)
	fields["model"] = jsonString(model)
	if req.Stream {
		fields["stream"] = json.RawMessage("true")
	}
	return encodeObject(fields)
}
