package llm

import "encoding/json"

// EmbedRequest 是一次向量请求的中间格式。和对话请求一样，网关只看模型名（用来选去处），
// input、encoding_format、dimensions 这些原样留在 Fields 里带给上游，由上游决定支不支持。
type EmbedRequest struct {
	// Model 是模型名。
	Model string
	// Fields 是请求里全部的顶层字段，原样保留。
	Fields map[string]json.RawMessage
}
