package server

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/xiaozhuang0433/das-schnappi/internal/gateway"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/anthropic"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/ollama"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/openai"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
)

// 数据面接口。它和管理接口是两套：挂在根路径的 /v1 下，按 OpenAI 的格式应答，包括错误的格式
// （/v1/messages 是例外，它是 Anthropic 的写法）。这里是对话、Anthropic 格式的对话和模型列表；
// 向量、音频这类原样转发的接口见 relay.go；Ollama 写法的几个（/api/chat 这些，在 /api/ 下）见 ollama.go。
const (
	chatCompletionsPath = "/v1/chat/completions"
	completionsPath     = "/v1/completions"
	responsesPath       = "/v1/responses"
	rerankPath          = "/v1/rerank"
	messagesPath        = "/v1/messages"
	embeddingsPath      = "/v1/embeddings"
	speechPath          = "/v1/audio/speech"
	transcriptionsPath  = "/v1/audio/transcriptions"
	translationsPath    = "/v1/audio/translations"
	modelsPath          = "/v1/models"
	// maxBody 是对话、文本补全、Responses、重排、Anthropic 格式对话、音频和 Ollama 写法的几个接口的请求体上限。
	// 消息、条目里可以带图片这类内容块（base64 编码的），比纯文本大得多；音频是上传的文件。
	maxBody = 32 << 20
	// maxEmbeddingsBody 是向量请求体的上限。一次可以带一批文本。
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
// 请求里网关只看 model、messages、stream：选去处、过转换规则、决定怎么转发应答；其余的参数原样带给上游。
// 上游的应答原样交回调用方，只有应答里的模型名在经路由转发时换回调用方请求的名字。
func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(w, r, maxBody)
	if err != nil {
		s.writeForwardError(w, r, chatFormat, nil, err, false)
		return
	}
	req, err := openai.DecodeChatRequest(body)
	if err != nil {
		s.writeForwardError(w, r, chatFormat, nil, err, false)
		return
	}
	s.respond(w, r, chatFormat, req.Model, req.Stream, func(emit func(*gateway.Call, []byte) error) (*gateway.Call, error) {
		return s.gateway.Chat(r.Context(), req, requestID(r.Context()), emit)
	})
}

// wire 是流式应答在 HTTP 这一层的样子：响应头怎么写、每一段怎么交出去。
type wire int

const (
	// wireSSE 是事件流：Content-Type 是 text/event-stream，每写出一段就立即发给调用方。
	wireSSE wire = iota
	// wireOpaque 是原样的字节（语音合成的音频）：类型照上游的写，每读到一段就立即发给调用方。
	wireOpaque
	// wireNDJSON 是一行一个 JSON 对象（Ollama 自己的写法）：类型照上游的写（它是 application/x-ndjson），每写出一段就立即发给调用方。
	wireNDJSON
)

// replyFormat 是一类应答在入口这一层的写法：应答里的模型名在什么地方、错误怎么写（流开始之前是错误体，开始之后是流里的一条）、
// 流式的应答在 HTTP 这一层是什么样子。同一种写法的接口共用一份，见下面几个。
type replyFormat struct {
	// model 把一段应答里的模型名换成调用方请求的名字。target 是这段应答来自的目标在上游那边的模型名。
	// 为 nil 表示应答里没有模型名可换（转写、语音合成）。
	model func(body []byte, target, requested string) []byte
	// errorBody 把错误编码成这种写法的错误响应体，并给出该用的 HTTP 状态码。
	errorBody func(err error) (int, any)
	// streamError 在流已经开始之后写出一条错误。
	// 为 nil 表示应答里写不进错误（语音合成的音频）：流中途出错时只能断开连接。
	streamError func(w io.Writer, err error) error
	// wire 是流式应答在 HTTP 这一层的样子。
	wire wire
	// upstreamType 为 true 表示非流式的应答类型照上游的写：应答不一定是 JSON 的接口用得上（转写出来的文字有 json、text、srt 这些格式）。
	upstreamType bool
}

var (
	// chatFormat 是 OpenAI 的对话、文本补全、向量、重排的写法：模型名在顶层，错误体是 {"error": {…}}，
	// 流里的错误是一条数据（data: {"error": …}）。
	chatFormat = replyFormat{model: rewriteModel, errorBody: openai.ErrorBody, streamError: openai.WriteStreamError}
	// responsesFormat 是 Responses 的写法：流式时模型名在 response 对象里，流里的错误是一个事件（event: error）。
	responsesFormat = replyFormat{model: rewriteResponseModel, errorBody: openai.ErrorBody, streamError: openai.WriteResponsesStreamError}
	// messagesFormat 是 Anthropic 的 Messages 的写法：流式时模型名在 message_start 事件的 message 对象里，
	// 错误体是 {"type": "error", "error": {…}}，流里的错误是一个 error 事件。
	messagesFormat = replyFormat{model: rewriteMessageModel, errorBody: anthropic.ErrorBody, streamError: anthropic.WriteStreamError}
	// speechFormat 是语音合成的写法：应答是音频，原样交回，类型照上游的写（如 audio/wav），里面没有模型名可换。
	// 流里写不进错误：上游中途出错时直接断开连接，免得调用方把半截音频当成完整的
	speechFormat = replyFormat{errorBody: openai.ErrorBody, wire: wireOpaque}
	// transcriptionFormat 是转写、翻译的写法：应答里没有模型名；非流式时类型照上游的写；
	// 流式是事件流，流里的错误是一条数据（data: {"error": …}）
	transcriptionFormat = replyFormat{errorBody: openai.ErrorBody, streamError: openai.WriteStreamError, upstreamType: true}
	// ollamaFormat 是 Ollama 自己的写法（/api/chat 这些）：非流式是一个 JSON 对象、流式是一行一个 JSON 对象，模型名都在顶层；
	// 错误体是 {"error": "说明"}，流里的错误是一行 {"error": …}。流式的应答类型照上游的写，所以用得上 wireNDJSON。
	ollamaFormat = replyFormat{model: rewriteModel, errorBody: ollama.ErrorBody, streamError: ollama.WriteStreamError, wire: wireNDJSON}
)

// formatForPath 是一个数据面的地址该用的写法，用在还不知道是哪个接口的地方（没通过密钥校验、没有登记的接口）。
func formatForPath(path string) replyFormat {
	switch {
	case isOllamaPath(path):
		return ollamaFormat
	case strings.HasPrefix(path, messagesPath):
		return messagesFormat
	}
	return chatFormat
}

// isOllamaPath 报告一个地址是不是开放了的 Ollama 写法的接口（见 ollamaPaths）。
func isOllamaPath(path string) bool {
	return slices.Contains(ollamaPaths, path)
}

// readBody 读出请求体，上限是 limit 个字节。读不出来、或者超了上限时，返回的是可以直接交给调用方的错误。
func readBody(w http.ResponseWriter, r *http.Request, limit int64) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err == nil {
		return body, nil
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return nil, llm.NewError(http.StatusRequestEntityTooLarge, llm.TypeInvalidRequest, "request_too_large", "请求体太大")
	}
	return nil, llm.NewError(400, llm.TypeInvalidRequest, "invalid_json", "读取请求体失败")
}

// respond 把一次请求交给网关，把网关交来的应答写给调用方。数据面的接口共用这一段。
//
// 非流式时上游的应答体原样写给调用方。
// 流式时上游每写出一段，就立即原样写给调用方。响应头推迟到写出第一段时才发：如果上游在开工之前就出了错（比如找不到模型），
// 还能用正常的状态码返回错误。经路由转发时前面失败的目标会被换掉，所以去向也要等到这时才定得下来。
// 收尾（对话、文本补全是结束标记 data: [DONE]，Responses 是一个事件，Ollama 的写法是 done 为 true 的那一行）是上游写的，原样带回来；
// 流中途出了错时不再有收尾，改成写一条错误（应答是音频的语音合成除外：流里写不进错误，直接断开连接）。
//
// format 说明这类应答怎么改写模型名、出错时怎么在流里写错误、流式的应答是什么样子。
// model 是调用方请求的模型名：经路由转发时，应答里的模型名要换回它。
// send 把请求发给网关；网关交来的每一段应答经 emit 交给这里，附带说明它来自哪个目标。
func (s *Server) respond(w http.ResponseWriter, r *http.Request, format replyFormat, model string, stream bool,
	send func(emit func(*gateway.Call, []byte) error) (*gateway.Call, error)) {
	rc := http.NewResponseController(w)
	started := false
	start := func(call *gateway.Call) {
		if started {
			return
		}
		started = true
		s.forwardHeaders(w, call, requestID(r.Context()))
		header := w.Header()
		if format.wire == wireOpaque {
			header.Set("Content-Type", upstreamType(call, "application/octet-stream"))
		} else {
			header.Set("Content-Type", streamContentType(call, format.wire))
			header.Set("Cache-Control", "no-cache")
			// 让 nginx 这类反向代理不要缓冲这个响应
			header.Set("X-Accel-Buffering", "no")
		}
		w.WriteHeader(http.StatusOK)
	}
	var reply []byte
	call, err := send(func(c *gateway.Call, chunk []byte) error {
		if !stream {
			reply = chunk
			return nil
		}
		start(c)
		if format.model != nil {
			chunk = format.model(chunk, c.Target.Model, model)
		}
		if _, err := w.Write(chunk); err != nil {
			return err
		}
		return rc.Flush()
	})
	if err != nil {
		s.writeForwardError(w, r, format, call, err, started)
		return
	}
	if !stream {
		s.forwardHeaders(w, call, requestID(r.Context()))
		if format.upstreamType {
			// 应答不一定是 JSON（转写的 text、srt 这些格式）：原样交回，类型照上游的写
			w.Header().Set("Content-Type", upstreamType(call, "application/octet-stream"))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(reply)
			return
		}
		writeJSONBody(w, http.StatusOK, format.model(reply, call.Target.Model, model))
	}
}

// upstreamType 取一个应答的类型：照上游的写（适配器记在 Call.ReplyType 上）。上游没有说明时是 fallback。
func upstreamType(call *gateway.Call, fallback string) string {
	if call != nil && call.ReplyType != "" {
		return call.ReplyType
	}
	return fallback
}

// streamContentType 是流式应答的 Content-Type。事件流是 text/event-stream；
// Ollama 自己的写法（一行一个 JSON 对象）照上游的写——它一般是 application/x-ndjson，只把模型加载起来的请求回的是一个 JSON 对象。
func streamContentType(call *gateway.Call, w wire) string {
	if w == wireNDJSON {
		return upstreamType(call, "application/x-ndjson")
	}
	return "text/event-stream; charset=utf-8"
}

// rewriteModel 把应答里的模型名换回调用方请求的名字。
// 应答里写的是上游那边的模型名，经路由转发时和调用方请求的不一样；一样时（不经路由）原样返回，不去解析应答。
// target 是这次应答的上游那边的模型名。数据面的接口共用。
func rewriteModel(reply []byte, target, requested string) []byte {
	if target == requested {
		return reply
	}
	return openai.RewriteModel(reply, requested)
}

// rewriteResponseModel 和 rewriteModel 一样，只是模型名按 Responses 的写法找：在 response 对象里面。
func rewriteResponseModel(reply []byte, target, requested string) []byte {
	if target == requested {
		return reply
	}
	return openai.RewriteResponseModel(reply, requested)
}

// rewriteMessageModel 和 rewriteModel 一样，只是模型名按 Anthropic 的写法找：流式时在 message_start 事件的 message 对象里面。
func rewriteMessageModel(reply []byte, target, requested string) []byte {
	if target == requested {
		return reply
	}
	return openai.RewriteNestedModel(reply, "message", requested)
}

// handleMessages 是 POST /v1/messages：接收 Anthropic 格式的对话请求，转发给上游（Ollama 自己也支持这种写法），
// Claude Code 这类工具把 base URL 指到网关就能用。
// 网关只看 model、stream 和 messages 在不在，max_tokens、system、tools、thinking 这些原样交给上游，
// 应答（非流式的 message 对象，或者流式的一个个事件）原样交回，错误按 Anthropic 的格式。
// messages 不做结构转换：它的写法不是 OpenAI 的 messages，转换规则还不认识它。
func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	body, err := readBody(w, r, maxBody)
	if err != nil {
		s.writeForwardError(w, r, messagesFormat, nil, err, false)
		return
	}
	req, err := anthropic.DecodeRequest(body)
	if err != nil {
		s.writeForwardError(w, r, messagesFormat, nil, err, false)
		return
	}
	s.relay(w, r, messagesFormat, req)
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
		models = append(models, modelObject(e))
	}
	writeJSON(w, http.StatusOK, openai.NewModelList(models))
}

// handleModel 是 GET /v1/models/{model}：一个模型的详情，和它在 GET /v1/models 的列表里是同一个对象。
// 模型名里可以带冒号和斜杠（像 qwen2.5:7b、Qwen/Qwen3-8B），所以路径写成通配到结尾。
// 答案取自网关自己的名单，不去问上游：名单里没有这个名字时回 404（model_not_found）。
func (s *Server) handleModel(w http.ResponseWriter, r *http.Request) {
	entry, err := s.gateway.Model(r.Context(), r.PathValue("model"))
	if err != nil {
		status, body := openai.ErrorBody(err)
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, http.StatusOK, modelObject(entry))
}

// modelObject 是一个模型在 OpenAI 格式里的样子：路由的归属是网关自己，上游的模型的归属是那个上游、时间是模型的修改时间。
func modelObject(e gateway.ModelEntry) openai.Model {
	if e.Route != "" {
		return openai.Model{ID: e.Model.ID, Object: "model", OwnedBy: gatewayOwner}
	}
	created := int64(0)
	if !e.Model.ModifiedAt.IsZero() {
		created = e.Model.ModifiedAt.Unix()
	}
	return openai.Model{ID: e.Model.ID, Object: "model", Created: created, OwnedBy: e.Upstream.ID}
}

// handleV1NotFound 统一回应 /v1/ 下没有登记的接口，用 OpenAI 的错误格式。
// /v1/messages… 下的例外（比如 Anthropic 的客户端来查 /v1/messages/count_tokens）：那种客户端只认它自己的格式。
func handleV1NotFound(w http.ResponseWriter, r *http.Request) {
	err := llm.NewError(http.StatusNotFound, llm.TypeInvalidRequest, "not_found", "接口不存在: "+r.Method+" "+r.URL.Path)
	status, body := formatForPath(r.URL.Path).errorBody(err)
	writeJSON(w, status, body)
}

// writeForwardError 把转发过程中的错误返回给调用方。数据面的接口共用。
// call 是出错的（或者第一个出错的）那一次调用；在选去处这一步就出错时为 nil。
// streaming 为 true 表示流式响应已经开始、状态码发出去了：这时只能在流里写一条错误，按 format 的写法写；
// 应答是音频这类写不进错误的，直接断开连接。
func (s *Server) writeForwardError(w http.ResponseWriter, r *http.Request, format replyFormat, call *gateway.Call, err error, streaming bool) {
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
	status, body := format.errorBody(err)
	s.logForwardError(upstreamID, model, err, status)

	if streaming {
		if format.streamError == nil {
			// 应答是音频，流里写不进错误：直接断开连接，让调用方知道这段应答不完整。
			// panic(http.ErrAbortHandler) 是 net/http 的约定：处理函数这样中止一个响应，外层的 panic 恢复会把它原样抛回去
			panic(http.ErrAbortHandler)
		}
		_ = format.streamError(w, err)
		return
	}
	writeJSON(w, status, body)
}

// callerGone 处理调用方在请求完成之前断开的情况：写什么都没人看，只把状态码记成 499，访问日志里能看出来。
func (s *Server) callerGone(w http.ResponseWriter, err error) {
	w.WriteHeader(statusClientClosedRequest)
	s.logger.Debug("调用方在请求完成前断开了", "err", errText(err))
}

// logForwardError 记下一次转发没有成功。status 是该给调用方的状态码。
// 请求本身的问题（4xx）记 debug；网关和上游的问题（5xx）记 error。
// upstreamID 与 model 说明请求发给了谁；在选去处这一步就出错时都为空。
func (s *Server) logForwardError(upstreamID, model string, err error, status int) {
	attrs := []any{"status", status, "err", errText(err)}
	if upstreamID != "" {
		attrs = append(attrs, "upstream", upstreamID, "model", model)
	}
	if status >= 500 {
		s.logger.Error("转发失败", attrs...)
	} else {
		s.logger.Debug("请求被拒绝", attrs...)
	}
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
