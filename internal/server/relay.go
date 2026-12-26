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

// relayRequest 是原样转发的接口（向量、文本补全）共用的处理过程：读出请求体、解析、交给网关、把应答写给调用方。
// limit 是请求体的上限。和对话接口一样，网关只看 model、stream（向量除外）和这个接口必有的一样在不在，其余的参数原样带给上游。
func (s *Server) relayRequest(w http.ResponseWriter, r *http.Request, endpoint llm.Endpoint, limit int64) {
	body, err := readBody(w, r, limit)
	if err != nil {
		s.writeForwardError(w, r, nil, err, false)
		return
	}
	req, err := openai.DecodeRelayRequest(body, endpoint)
	if err != nil {
		s.writeForwardError(w, r, nil, err, false)
		return
	}
	s.respond(w, r, req.Model, req.Stream, func(emit func(*gateway.Call, []byte) error) (*gateway.Call, error) {
		return s.gateway.Relay(r.Context(), req, requestID(r.Context()), emit)
	})
}
