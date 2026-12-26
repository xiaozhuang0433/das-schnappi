package server

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/gateway"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/openai"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
)

// 数据面接口。它和管理接口是两套：挂在根路径的 /v1 下，按 OpenAI 的格式应答，包括错误的格式。
// 这里是对话和模型列表；向量接口见 embeddings.go。
const (
	chatCompletionsPath = "/v1/chat/completions"
	embeddingsPath      = "/v1/embeddings"
	modelsPath          = "/v1/models"
	// maxChatBody 是对话请求体的上限。目前只支持文本，用不了多大。
	maxChatBody = 8 << 20
	// maxEmbeddingsBody 是向量请求体的上限。一次可以带一批文本，比对话请求宽松一些。
	maxEmbeddingsBody = 16 << 20
	// statusClientClosedRequest 表示调用方在请求完成之前断开了（沿用 nginx 的写法，只出现在访问日志里）。
	statusClientClosedRequest = 499
	// transformHeader 列出这次请求命中的转换规则，让调用方知道请求被改过什么。
	transformHeader = "X-Schnappi-Transform"
	// upstreamHeader 说明这次请求交给了哪个上游。
	upstreamHeader = "X-Schnappi-Upstream"
	// modelHeader 说明这次请求在上游那边用的模型名。经路由转发时，它和调用方请求的模型名不一样。
	modelHeader = "X-Schnappi-Model"
	// gatewayOwner 是路由在模型列表里的归属：路由是网关自己对外提供的模型名，不属于哪个上游。
	gatewayOwner = "schnappi"
)

// handleChatCompletions 是 POST /v1/chat/completions：接收 OpenAI 格式的对话请求，转发给上游。
func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxChatBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.writeChatError(w, r, nil, llm.NewError(http.StatusRequestEntityTooLarge, llm.TypeInvalidRequest, "request_too_large", "请求体太大"), false)
		} else {
			s.writeChatError(w, r, nil, llm.NewError(400, llm.TypeInvalidRequest, "invalid_json", "读取请求体失败"), false)
		}
		return
	}
	req, err := openai.DecodeChatRequest(body)
	if err != nil {
		s.writeChatError(w, r, nil, err, false)
		return
	}

	// 响应里写回调用方请求的模型名，不是上游那边的：请求的可能是路由名，真正发给上游的是路由目标那边的模型。
	// 转发不会修改 req，所以直接用它
	enc := &openai.Encoder{
		ID:           "chatcmpl-" + strings.ToLower(requestID(r.Context())),
		Model:        req.Model,
		Created:      time.Now().Unix(),
		IncludeUsage: req.IncludeUsage,
	}

	if !req.Stream {
		s.chatOnce(w, r, req, enc)
		return
	}
	s.chatStream(w, r, req, enc)
}

// chatOnce 处理非流式请求：收齐上游的回答，写成一次完整的响应。
func (s *Server) chatOnce(w http.ResponseWriter, r *http.Request, req *llm.ChatRequest, enc *openai.Encoder) {
	var res llm.ChatResponse
	call, err := s.gateway.Chat(r.Context(), req, requestID(r.Context()), func(_ *gateway.Call, ev llm.StreamEvent) error {
		res.Content += ev.Delta
		res.ToolCalls = append(res.ToolCalls, ev.ToolCalls...)
		res.FinishReason, res.Usage = ev.FinishReason, ev.Usage
		return nil
	})
	if err != nil {
		s.writeChatError(w, r, call, err, false)
		return
	}
	enc.Fingerprint = fingerprint(call)
	s.forwardHeaders(w, call, requestID(r.Context()))
	writeJSON(w, http.StatusOK, enc.Completion(&res))
}

// chatStream 处理流式请求：上游每产生一段文本，就立即写给调用方。
// 响应头推迟到写出第一段时才发：如果上游在开工前就出了错（比如找不到模型），还能用正常的状态码返回错误。
// 经路由转发时前面失败的目标会被换掉，所以去向也要等到这时才定得下来。
func (s *Server) chatStream(w http.ResponseWriter, r *http.Request, req *llm.ChatRequest, enc *openai.Encoder) {
	rc := http.NewResponseController(w)
	started := false
	start := func(call *gateway.Call) {
		if started {
			return
		}
		started = true
		enc.Fingerprint = fingerprint(call)
		s.forwardHeaders(w, call, requestID(r.Context()))
		header := w.Header()
		header.Set("Content-Type", "text/event-stream; charset=utf-8")
		header.Set("Cache-Control", "no-cache")
		// 让 nginx 这类反向代理不要缓冲这个响应
		header.Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
	}

	call, err := s.gateway.Chat(r.Context(), req, requestID(r.Context()), func(c *gateway.Call, ev llm.StreamEvent) error {
		start(c)
		if err := enc.Event(w, ev); err != nil {
			return err
		}
		return rc.Flush()
	})
	if err != nil {
		s.writeChatError(w, r, call, err, started)
		return
	}
	start(call)
	_ = enc.Done(w)
	_ = rc.Flush()
}

// fingerprint 是写进响应里的标识，说明应答来自哪一类上游。
func fingerprint(call *gateway.Call) string {
	return "fp_" + call.Target.Upstream.Type
}

// forwardHeaders 写下说明请求去向的响应头：交给了哪个上游、在上游那边用的哪个模型、命中了哪些转换规则。
// 响应头必须在响应体之前写，所以调用的一方要等知道是谁应答了再调用它。
func (s *Server) forwardHeaders(w http.ResponseWriter, call *gateway.Call, requestID string) {
	if call == nil {
		return
	}
	forwardTarget(w, call.Target.Upstream.ID, call.Target.Model)
	header := w.Header()
	if ids := ruleIDs(call.Changes); ids != "" {
		header.Set(transformHeader, ids)
		s.logger.Debug("已转换请求", "requestId", requestID, "upstream", call.Target.Upstream.ID, "model", call.Target.Model, "changes", details(call.Changes))
	}
}

// forwardTarget 写下说明请求去向的两个响应头：交给了哪个上游、在上游那边用的哪个模型名。
func forwardTarget(w http.ResponseWriter, upstreamID, model string) {
	header := w.Header()
	header.Set(upstreamHeader, upstreamID)
	header.Set(modelHeader, model)
}

// handleModels 是 GET /v1/models：列出网关对外提供的全部模型，OpenAI 格式。
// 路由排在前面，归属写成网关自己；其余是各上游提供的模型，归属是上游。
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	entries := s.gateway.Models(r.Context())
	models := make([]openai.Model, 0, len(entries))
	for _, e := range entries {
		if e.Route != "" {
			models = append(models, openai.Model{ID: e.Model.ID, OwnedBy: gatewayOwner})
			continue
		}
		created := int64(0)
		if !e.Model.ModifiedAt.IsZero() {
			created = e.Model.ModifiedAt.Unix()
		}
		models = append(models, openai.Model{ID: e.Model.ID, Created: created, OwnedBy: e.Upstream.ID})
	}
	writeJSON(w, http.StatusOK, openai.NewModelList(models))
}

// handleV1NotFound 统一回应 /v1/ 下没有登记的接口，用 OpenAI 的错误格式。
func handleV1NotFound(w http.ResponseWriter, r *http.Request) {
	status, body := openai.ErrorBody(llm.NewError(http.StatusNotFound, llm.TypeInvalidRequest, "not_found", "接口不存在: "+r.Method+" "+r.URL.Path))
	writeJSON(w, status, body)
}

// writeChatError 把转发过程中的错误返回给调用方。
// call 是出错的（或者第一个出错的）那一次调用；在选去处这一步就出错时为 nil。
// streaming 为 true 表示流式响应已经开始、状态码发出去了：这时只能在流里写一条错误。
func (s *Server) writeChatError(w http.ResponseWriter, r *http.Request, call *gateway.Call, err error, streaming bool) {
	if r.Context().Err() != nil {
		s.callerGone(w, err)
		return
	}
	if !streaming {
		// 失败的请求也带上去向：看得出请求交给了谁
		s.forwardHeaders(w, call, requestID(r.Context()))
	}

	upstreamID, model := "", ""
	if call != nil {
		upstreamID, model = call.Target.Upstream.ID, call.Target.Model
	}
	status := s.logForwardError(upstreamID, model, err)

	if streaming {
		_ = (&openai.Encoder{}).Failed(w, err)
		return
	}
	_, body := openai.ErrorBody(err)
	writeJSON(w, status, body)
}

// callerGone 处理调用方在请求完成之前断开的情况：写什么都没人看，只把状态码记成 499，访问日志里能看出来。
func (s *Server) callerGone(w http.ResponseWriter, err error) {
	w.WriteHeader(statusClientClosedRequest)
	s.logger.Debug("调用方在请求完成前断开了", "err", errText(err))
}

// logForwardError 记下一次转发没有成功，返回该给调用方的状态码。
// 请求本身的问题（4xx）记 debug；网关和上游的问题（5xx）记 error。
// upstreamID 与 model 说明请求发给了谁；在选去处这一步就出错时都为空。
func (s *Server) logForwardError(upstreamID, model string, err error) int {
	status, _ := openai.ErrorBody(err)
	attrs := []any{"status", status, "err", errText(err)}
	if upstreamID != "" {
		attrs = append(attrs, "upstream", upstreamID, "model", model)
	}
	if status >= 500 {
		s.logger.Error("转发失败", attrs...)
	} else {
		s.logger.Debug("请求被拒绝", attrs...)
	}
	return status
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ruleIDs 把改动记录里的规则标识去重后拼成一行，作为响应头的值。
func ruleIDs(changes []transform.Change) string {
	var ids []string
	for _, c := range changes {
		if !slices.Contains(ids, c.Rule) {
			ids = append(ids, c.Rule)
		}
	}
	return strings.Join(ids, ", ")
}

// details 把改动记录拼成一句话，写进日志。
func details(changes []transform.Change) string {
	parts := make([]string, 0, len(changes))
	for _, c := range changes {
		parts = append(parts, c.Rule+": "+c.Detail)
	}
	return strings.Join(parts, "；")
}
