package llm

import "encoding/json"

// Endpoint 是一个原样转发的接口：请求里网关只看 model（选去处）和 stream（怎么转发应答），
// 其余的原样带给上游，上游的应答也原样交回。对话不在此列：它的消息要过转换规则，见 ChatRequest。
type Endpoint string

const (
	// EndpointEmbeddings 是向量接口（POST /v1/embeddings）。它不是流式的。
	EndpointEmbeddings Endpoint = "embeddings"
	// EndpointCompletions 是文本补全接口（POST /v1/completions）。
	EndpointCompletions Endpoint = "completions"
	// EndpointResponses 是 Responses 接口（POST /v1/responses）。
	EndpointResponses Endpoint = "responses"
)

// Name 是这个接口在说明文字里的叫法，如「向量」。
func (e Endpoint) Name() string {
	switch e {
	case EndpointEmbeddings:
		return "向量"
	case EndpointCompletions:
		return "文本补全"
	case EndpointResponses:
		return "Responses"
	}
	return string(e)
}

// RelayRequest 是一次原样转发请求的中间格式。和对话请求一样，网关只看模型名（用来选去处）和 stream；
// input、prompt 这些和其余的参数原样留在 Fields 里带给上游，由上游决定支不支持。
type RelayRequest struct {
	// Endpoint 是哪个接口。
	Endpoint Endpoint
	// Model 是模型名。
	Model string
	// Stream 为 true 时上游按流式应答。向量不是流式的，这个字段对它没有意义。
	Stream bool
	// Fields 是请求里全部的顶层字段，原样保留。
	Fields map[string]json.RawMessage
}
