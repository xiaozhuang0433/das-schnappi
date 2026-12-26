package server

import (
	"errors"
	"io"
	"net/http"

	"github.com/xiaozhuang0433/das-schnappi/internal/gateway"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/openai"
)

// handleEmbeddings 是 POST /v1/embeddings：接收 OpenAI 格式的向量请求，转发给上游。
// 和对话接口走同一套：按模型名选去处（可以是路由名），要带调用密钥。
func (s *Server) handleEmbeddings(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEmbeddingsBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.writeEmbeddingsError(w, r, nil, llm.NewError(http.StatusRequestEntityTooLarge, llm.TypeInvalidRequest, "request_too_large", "请求体太大"))
		} else {
			s.writeEmbeddingsError(w, r, nil, llm.NewError(400, llm.TypeInvalidRequest, "invalid_json", "读取请求体失败"))
		}
		return
	}
	req, format, err := openai.DecodeEmbedRequest(body)
	if err != nil {
		s.writeEmbeddingsError(w, r, nil, err)
		return
	}

	res, err := s.gateway.Embed(r.Context(), req, requestID(r.Context()))
	if err != nil {
		var target *gateway.Target
		if res != nil {
			target = &res.Target
		}
		s.writeEmbeddingsError(w, r, target, err)
		return
	}

	// 响应里写回调用方请求的模型名，不是上游那边的：请求的可能是路由名
	forwardTarget(w, res.Target.Upstream.ID, res.Target.Model)
	writeJSON(w, http.StatusOK, openai.NewEmbeddingList(req.Model, &res.EmbedResponse, format))
}

// writeEmbeddingsError 把转发向量请求时出的错返回给调用方。
// target 是出错的（或者第一个出错的）那个目标；在选去处这一步就出错时为 nil。
func (s *Server) writeEmbeddingsError(w http.ResponseWriter, r *http.Request, target *gateway.Target, err error) {
	if r.Context().Err() != nil {
		s.callerGone(w, err)
		return
	}
	upstreamID, model := "", ""
	if target != nil {
		// 失败的请求也带上去向：看得出请求交给了谁
		upstreamID, model = target.Upstream.ID, target.Model
		forwardTarget(w, upstreamID, model)
	}
	status := s.logForwardError(upstreamID, model, err)
	_, body := openai.ErrorBody(err)
	writeJSON(w, status, body)
}
