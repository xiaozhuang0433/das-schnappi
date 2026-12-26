package server

import (
	"net/http"

	"github.com/xiaozhuang0433/das-schnappi/internal/gateway"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/openai"
)

// handleEmbeddings 是 POST /v1/embeddings：接收 OpenAI 格式的向量请求，转发给上游。
// 和对话接口走同一套：按模型名选去处（可以是路由名），要带调用密钥。
func (s *Server) handleEmbeddings(w http.ResponseWriter, r *http.Request) {
	s.relayRequest(w, r, llm.EndpointEmbeddings, maxEmbeddingsBody)
}

// handleCompletions 是 POST /v1/completions：接收 OpenAI 格式的文本补全请求，转发给上游。
// 这是 OpenAI 早期的接口：给一段提示，模型接着往下写，不套对话模板。prompt、采样的参数、stream 这些原样交给上游。
func (s *Server) handleCompletions(w http.ResponseWriter, r *http.Request) {
	s.relayRequest(w, r, llm.EndpointCompletions, maxBody)
}

// handleResponses 是 POST /v1/responses：接收 OpenAI 格式的 Responses 请求，转发给上游。
// 网关只看 model、stream 和 input 在不在：instructions、input 里的条目、tools、reasoning 这些原样交给上游，
// 应答（非流式的 response 对象，或者流式的一个个事件）原样交回。input 不做结构转换：它的写法不是 messages，
// 转换规则还不认识它（见文档）。
func (s *Server) handleResponses(w http.ResponseWriter, r *http.Request) {
	s.relayRequest(w, r, llm.EndpointResponses, maxBody)
}

// handleRerank 是 POST /v1/rerank：接收重排请求（写法沿用 Cohere、vLLM 的：query、documents），转发给上游。
// 网关只看 model、query 和 documents 在不在，top_n、return_documents 这些原样带给上游。
// 上游没有这个接口时回 501（上游 X 的类型 Y 不支持重排接口）：Ollama 目前就没有。
func (s *Server) handleRerank(w http.ResponseWriter, r *http.Request) {
	s.relayRequest(w, r, llm.EndpointRerank, maxBody)
}

// handleSpeech 是 POST /v1/audio/speech：接收语音合成请求（给一段文字，交回音频），转发给上游。
// 网关只看 model 和 input 在不在：voice、response_format、speed、stream_format 这些原样交给上游，支不支持由上游决定
// （Ollama 的 response_format 只认 wav 和 pcm）。
func (s *Server) handleSpeech(w http.ResponseWriter, r *http.Request) {
	s.relayRequest(w, r, llm.EndpointSpeech, maxBody)
}

// handleTranscription 是 POST /v1/audio/transcriptions：把一段语音转成文字，转发给上游。
func (s *Server) handleTranscription(w http.ResponseWriter, r *http.Request) {
	s.relayUpload(w, r, llm.EndpointTranscription)
}

// handleTranslation 是 POST /v1/audio/translations：把一段语音译成英文的文字，转发给上游。
func (s *Server) handleTranslation(w http.ResponseWriter, r *http.Request) {
	s.relayUpload(w, r, llm.EndpointTranslation)
}

// relayRequest 是请求体是 JSON、原样转发的接口（向量、文本补全、Responses、重排、语音合成）共用的处理过程：
// 读出请求体、解析、交给网关、把应答写给调用方。limit 是请求体的上限。
// 和对话接口一样，网关只看 model、stream（不是流式的接口不看）和这个接口必有的一样在不在，其余的参数原样带给上游。
func (s *Server) relayRequest(w http.ResponseWriter, r *http.Request, endpoint llm.Endpoint, limit int64) {
	format := formatFor(endpoint)
	body, err := readBody(w, r, limit)
	if err != nil {
		s.writeForwardError(w, r, format, nil, err, false)
		return
	}
	req, err := openai.DecodeRelayRequest(body, endpoint)
	if err != nil {
		s.writeForwardError(w, r, format, nil, err, false)
		return
	}
	s.relay(w, r, format, req)
}

// relayUpload 是上传文件、原样转发的接口（转写、翻译）共用的处理过程：请求是 multipart/form-data，file 是音频文件，
// 其余的参数是表单字段。网关只看 model、stream 和 file 在不在，language、prompt、response_format、temperature 这些
// 连同文件原样带给上游。请求体的上限和别的接口一样是 32 MB（OpenAI 的这个接口限文件 25 MB）。
func (s *Server) relayUpload(w http.ResponseWriter, r *http.Request, endpoint llm.Endpoint) {
	body, err := readBody(w, r, maxBody)
	if err != nil {
		s.writeForwardError(w, r, transcriptionFormat, nil, err, false)
		return
	}
	req, err := openai.DecodeTranscription(body, r.Header.Get("Content-Type"), endpoint)
	if err != nil {
		s.writeForwardError(w, r, transcriptionFormat, nil, err, false)
		return
	}
	s.relay(w, r, transcriptionFormat, req)
}

// relay 把解析好的原样转发的请求交给网关，把应答写给调用方。
// 流式与否看请求（Ollama 写法的对话、生成没写 stream 时就是流式，解析请求时已经算进去了），
// 只有一处例外：语音合成的应答是音频，一律读到多少交多少（见 replyFormat 的 wire）。
func (s *Server) relay(w http.ResponseWriter, r *http.Request, format replyFormat, req *llm.RelayRequest) {
	s.respond(w, r, format, req.Model, req.Stream || format.wire == wireOpaque, func(emit func(*gateway.Call, []byte) error) (*gateway.Call, error) {
		return s.gateway.Relay(r.Context(), req, requestID(r.Context()), emit)
	})
}

// formatFor 是一个原样转发的接口的应答的写法。
func formatFor(endpoint llm.Endpoint) replyFormat {
	switch endpoint {
	case llm.EndpointResponses:
		return responsesFormat
	case llm.EndpointMessages:
		return messagesFormat
	case llm.EndpointSpeech:
		return speechFormat
	case llm.EndpointTranscription, llm.EndpointTranslation:
		return transcriptionFormat
	case llm.EndpointOllamaChat, llm.EndpointOllamaGenerate, llm.EndpointOllamaEmbed, llm.EndpointOllamaShow:
		return ollamaFormat
	}
	return chatFormat
}
