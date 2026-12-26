package openai

import (
	"encoding/json"
	"strconv"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// DecodeRelayRequest 把 OpenAI 格式的向量、文本补全、Responses、重排、语音合成请求体解析成中间格式。
//
// 和对话请求一样，网关只看 model（选去处）、stream（怎么转发应答；不是流式的接口不看它），
// 以及这个接口必有的一样在不在：向量和 Responses 是 input，文本补全是 prompt，重排是 query 和 documents，语音合成是 input。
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
	case llm.EndpointSpeech:
		// 语音合成：input 是要念的那段文字。voice、response_format、speed 这些原样带给上游
		if _, err = requiredString(fields["input"], "input"); err != nil {
			return nil, err
		}
	}
	return req, nil
}

// DecodeTranscription 把 OpenAI 格式的转写、翻译请求解析成中间格式。这类请求是 multipart/form-data 的上传：
// file 是音频文件，其余的参数是表单字段。contentType 是请求的 Content-Type（里面带着分隔线）。
//
// 网关只看 model（选去处）、stream（怎么转发应答），以及 file 在不在。
// language、prompt、response_format、temperature 这些不解释：转发时原样带给上游，由上游决定支不支持。
func DecodeTranscription(body []byte, contentType string, endpoint llm.Endpoint) (*llm.RelayRequest, error) {
	upload, err := llm.ParseUpload(body, contentType)
	if err != nil {
		return nil, err
	}
	req := &llm.RelayRequest{Endpoint: endpoint, Upload: upload}
	// 表单里的值都是文字，不存在类型不对的问题
	if req.Model, _ = upload.Value("model"); req.Model == "" {
		return nil, llm.BadParameter("model", "必须提供 model")
	}
	if text, ok := upload.Value("stream"); ok {
		// 按 HTML 表单的写法认：true、false，1、0、t、f 这些也算（上游多半也这么解析，网关不比它严）
		if req.Stream, err = strconv.ParseBool(text); err != nil {
			return nil, llm.BadParameter("stream", "参数 stream 的类型不对")
		}
	}
	if !upload.Has("file") {
		return nil, llm.BadParameter("file", "必须提供 file")
	}
	return req, nil
}
