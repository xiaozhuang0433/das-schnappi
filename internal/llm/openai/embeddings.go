package openai

import (
	"encoding/json"
	"maps"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// DecodeEmbedRequest 把 OpenAI 格式的向量请求体解析成中间格式。
//
// 和对话请求一样，网关只看 model（选去处）和 input 在不在。input 的写法、encoding_format、dimensions 这些它不解释：
// 原样留在 Fields 里，转发时带给上游，由上游决定支不支持。
func DecodeEmbedRequest(body []byte) (*llm.EmbedRequest, error) {
	fields, err := decodeObject(body)
	if err != nil {
		return nil, err
	}
	req := &llm.EmbedRequest{Fields: fields}
	if req.Model, err = requiredString(fields["model"], "model"); err != nil {
		return nil, err
	}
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
	return req, nil
}

// EncodeEmbedRequest 把中间格式的向量请求还原成 OpenAI 格式的请求体，发给上游那边的模型 model。
// 只把 model 换成上游那边的名字，其余的字段原样带上。
func EncodeEmbedRequest(req *llm.EmbedRequest, model string) []byte {
	fields := make(map[string]json.RawMessage, len(req.Fields)+1)
	maps.Copy(fields, req.Fields)
	fields["model"] = jsonString(model)
	return encodeObject(fields)
}
