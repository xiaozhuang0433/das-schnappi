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

// 对话接口（数据面）。它和管理接口是两套：挂在根路径的 /v1 下，按 OpenAI 的格式应答，包括错误的格式。
const (
	chatCompletionsPath = "/v1/chat/completions"
	modelsPath          = "/v1/models"
	// maxChatBody 是对话请求体的上限。目前只支持文本，用不了多大。
	maxChatBody = 8 << 20
	// statusClientClosedRequest 表示调用方在请求完成之前断开了（沿用 nginx 的写法，只出现在访问日志里）。
	statusClientClosedRequest = 499
	// transformHeader 列出这次请求命中的转换规则，让调用方知道请求被改过什么。
	transformHeader = "X-Schnappi-Transform"
	// upstreamHeader 说明这次请求交给了哪个上游。
	upstreamHeader = "X-Schnappi-Upstream"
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

	call, err := s.gateway.Prepare(r.Context(), req, requestID(r.Context()))
	if err != nil {
		s.writeChatError(w, r, nil, err, false)
		return
	}

	// 响应里写回调用方请求的模型名，不是上游那边的名字
	enc := &openai.Encoder{
		ID:           "chatcmpl-" + strings.ToLower(requestID(r.Context())),
		Model:        req.Model,
		Created:      time.Now().Unix(),
		Fingerprint:  "fp_" + call.Target.Upstream.Type,
		IncludeUsage: req.IncludeUsage,
	}
	// 这两条响应头在任何响应体之前设置
	w.Header().Set(upstreamHeader, call.Target.Upstream.ID)
	if ids := ruleIDs(call.Changes); ids != "" {
		w.Header().Set(transformHeader, ids)
		s.logger.Debug("已转换请求", "requestId", requestID(r.Context()), "upstream", call.Target.Upstream.ID, "model", call.Target.Model, "changes", details(call.Changes))
	}

	if !req.Stream {
		s.chatOnce(w, r, call, req, enc)
		return
	}
	s.chatStream(w, r, call, req, enc)
}

// chatOnce 处理非流式请求：收齐上游的回答，写成一次完整的响应。
func (s *Server) chatOnce(w http.ResponseWriter, r *http.Request, call *gateway.Call, req *llm.ChatRequest, enc *openai.Encoder) {
	var res llm.ChatResponse
	err := call.Chat(r.Context(), req, func(ev llm.StreamEvent) error {
		res.Content += ev.Delta
		res.FinishReason, res.Usage = ev.FinishReason, ev.Usage
		return nil
	})
	if err != nil {
		s.writeChatError(w, r, call, err, false)
		return
	}
	writeJSON(w, http.StatusOK, enc.Completion(&res))
}

// chatStream 处理流式请求：上游每产生一段文本，就立即写给调用方。
// 响应头推迟到写出第一段时才发：如果上游在开工前就出了错（比如找不到模型），还能用正常的状态码返回错误。
func (s *Server) chatStream(w http.ResponseWriter, r *http.Request, call *gateway.Call, req *llm.ChatRequest, enc *openai.Encoder) {
	rc := http.NewResponseController(w)
	started := false
	start := func() {
		if started {
			return
		}
		started = true
		header := w.Header()
		header.Set("Content-Type", "text/event-stream; charset=utf-8")
		header.Set("Cache-Control", "no-cache")
		// 让 nginx 这类反向代理不要缓冲这个响应
		header.Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
	}

	err := call.Chat(r.Context(), req, func(ev llm.StreamEvent) error {
		start()
		if err := enc.Event(w, ev); err != nil {
			return err
		}
		return rc.Flush()
	})
	if err != nil {
		s.writeChatError(w, r, call, err, started)
		return
	}
	start()
	_ = enc.Done(w)
	_ = rc.Flush()
}

// handleModels 是 GET /v1/models：列出全部上游提供的模型，OpenAI 格式。
func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	entries := s.gateway.Models(r.Context())
	models := make([]openai.Model, 0, len(entries))
	for _, e := range entries {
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
// streaming 为 true 表示流式响应已经开始、状态码发出去了：这时只能在流里写一条错误。
func (s *Server) writeChatError(w http.ResponseWriter, r *http.Request, call *gateway.Call, err error, streaming bool) {
	if r.Context().Err() != nil {
		// 调用方已经断开，写什么都没人看；状态码记成 499，访问日志里能看出来
		w.WriteHeader(statusClientClosedRequest)
		s.logger.Debug("调用方在请求完成前断开了", "err", errText(err))
		return
	}

	status, body := openai.ErrorBody(err)
	attrs := []any{"status", status, "err", errText(err)}
	if call != nil {
		attrs = append(attrs, "upstream", call.Target.Upstream.ID, "model", call.Target.Model)
	}
	if status >= 500 {
		s.logger.Error("转发失败", attrs...)
	} else {
		s.logger.Debug("请求被拒绝", attrs...)
	}

	if streaming {
		_ = (&openai.Encoder{}).Failed(w, err)
		return
	}
	writeJSON(w, status, body)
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
