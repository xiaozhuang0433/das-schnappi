package llm

import (
	"encoding/json"
	"maps"
)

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
	// EndpointMessages 是 Anthropic 写法的对话接口（POST /v1/messages）：Claude Code 这类工具用的格式。
	EndpointMessages Endpoint = "messages"
	// EndpointRerank 是重排接口（POST /v1/rerank）。它的写法沿用 Cohere、vLLM 那一派；上游不一定有这个接口，
	// 没有时按「上游不支持」回答（501）。
	EndpointRerank Endpoint = "rerank"
	// EndpointSpeech 是语音合成接口（POST /v1/audio/speech）：给一段文字，交回音频。应答不是 JSON。
	EndpointSpeech Endpoint = "speech"
	// EndpointTranscription 是语音转文字接口（POST /v1/audio/transcriptions）：上传一个音频文件，交回文字。
	EndpointTranscription Endpoint = "transcription"
	// EndpointTranslation 是语音翻译接口（POST /v1/audio/translations）：上传一个音频文件，交回译成英文的文字。
	EndpointTranslation Endpoint = "translation"

	// 下面四个是 Ollama 写法的接口，给只会说 Ollama 格式的客户端用。上游是 Ollama 时两边是同一种写法。
	// EndpointOllamaChat 是对话（POST /api/chat）。它的 messages 不做结构转换：原样带给上游，规则要不要管它还等定。
	EndpointOllamaChat Endpoint = "ollama/chat"
	// EndpointOllamaGenerate 是生成（POST /api/generate）：给一段提示，模型接着往下写。
	EndpointOllamaGenerate Endpoint = "ollama/generate"
	// EndpointOllamaEmbed 是向量（POST /api/embed）。它不是流式的。
	EndpointOllamaEmbed Endpoint = "ollama/embed"
	// EndpointOllamaShow 是查一个模型的详情（POST /api/show）。它不是流式的。
	EndpointOllamaShow Endpoint = "ollama/show"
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
	case EndpointMessages:
		return "Anthropic 格式的对话接口"
	case EndpointRerank:
		return "重排接口"
	case EndpointSpeech:
		return "语音合成接口"
	case EndpointTranscription:
		return "语音转文字接口"
	case EndpointTranslation:
		return "语音翻译接口"
	case EndpointOllamaChat:
		return "Ollama 写法的对话接口"
	case EndpointOllamaGenerate:
		return "Ollama 写法的生成接口"
	case EndpointOllamaEmbed:
		return "Ollama 写法的向量接口"
	case EndpointOllamaShow:
		return "Ollama 写法的模型详情接口"
	}
	return string(e)
}

// Streams 报告这个接口的应答能不能是流式的。不能的接口不看请求里的 stream，原样带给上游。
// 语音合成的应答是音频，一律读到多少交多少，不看 stream；它这里算不能流式的。
func (e Endpoint) Streams() bool {
	switch e {
	case EndpointEmbeddings, EndpointRerank, EndpointSpeech, EndpointOllamaEmbed, EndpointOllamaShow:
		return false
	}
	return true
}

// RelayRequest 是一次原样转发请求的中间格式。和对话请求一样，网关只看模型名（用来选去处）和 stream；
// input、prompt 这些和其余的参数原样留在 Fields 里带给上游，由上游决定支不支持。
type RelayRequest struct {
	// Endpoint 是哪个接口。
	Endpoint Endpoint
	// Model 是模型名。
	Model string
	// Stream 为 true 时上游按流式应答。不是流式的接口（见 Streams）不看这一项。
	// 取的是「这次请求算不算流式」：请求里没写 stream 时，按入口协议的默认值算（OpenAI 是不流式，Ollama 的对话和生成是流式）。
	Stream bool
	// Fields 是请求里全部的顶层字段，原样保留。
	Fields map[string]json.RawMessage
	// Upload 是用 multipart/form-data 上传的请求体（转写这类要带文件的接口）。是这种请求时 Fields 为空。
	Upload *Upload
}

// Forward 把请求还原成发给上游的请求体，那边的模型名是 model：只把 model 换成上游那边的名字，其余的原样带上
// （流式与否以中间格式为准，和对话请求一样）。返回请求体和它的 Content-Type。
func (r *RelayRequest) Forward(model string) (body []byte, contentType string) {
	if r.Upload != nil {
		body, contentType = r.Upload.Forward("model", model)
		return body, contentType
	}
	fields := make(map[string]json.RawMessage, len(r.Fields)+2)
	maps.Copy(fields, r.Fields)
	fields["model"] = JSONString(model)
	if r.Stream {
		fields["stream"] = json.RawMessage("true")
	}
	return EncodeObject(fields), "application/json"
}
