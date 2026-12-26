package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// ---- 测试用的假上游 ----

// relaySeen 是假服务收到的一个原样转发请求（文本补全、Responses）。
type relaySeen struct {
	Model  string
	Stream bool
	Body   string
}

// chatSeen 是假服务收到的一个对话请求：记下足以判断的去向和结构，连同请求体的原文。
type chatSeen struct {
	Model  string
	Roles  string
	Stream bool
	Body   string
}

// embedSeen 是假服务收到的一个向量请求。
type embedSeen struct {
	Model  string
	Inputs int
	Body   string
}

// fakeChat 是一个讲 OpenAI 格式的假上游（Ollama 的 OpenAI 兼容接口的样子）：
// /v1/chat/completions 交给 act 应答（没设 act 时正常回答），/v1/embeddings 交给 embed 应答
// （没设 embed 时每条输入回一条两维的向量），/v1/completions 交给 complete 应答、/v1/responses 交给 respond 应答
// （没设时正常回答），并记下收到的每个请求；/api/tags 报出 models 里的模型名。
type fakeChat struct {
	srv      *httptest.Server
	models   []string
	act      func(w http.ResponseWriter, r *http.Request, req chatSeen)
	embed    func(w http.ResponseWriter)
	complete func(w http.ResponseWriter, stream bool)
	respond  func(w http.ResponseWriter, stream bool)
	// message 应答 Anthropic 写法的对话请求（/v1/messages）
	message func(w http.ResponseWriter, stream bool)

	mu           sync.Mutex
	got          []chatSeen
	embedGot     []embedSeen
	completeGot  []relaySeen
	responsesGot []relaySeen
	messagesGot  []relaySeen
}

// serveMessage 应答 Anthropic 写法的对话请求（/v1/messages），并记下收到的请求。
func (f *fakeChat) serveMessage(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		replyError(w, http.StatusBadRequest, "请求体不是 JSON: "+err.Error())
		return
	}
	f.mu.Lock()
	f.messagesGot = append(f.messagesGot, relaySeen{Model: req.Model, Stream: req.Stream, Body: string(body)})
	act := f.message
	f.mu.Unlock()
	if act != nil {
		act(w, req.Stream)
		return
	}
	messageReply(w, req.Stream)
}

// messages 返回收到的 Anthropic 写法的对话请求。
func (f *fakeChat) messages() []relaySeen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]relaySeen(nil), f.messagesGot...)
}

// messageObject 是 Anthropic 写法的非流式应答：模型写出的文字是 text。
func messageObject(text string) string {
	return `{"id":"msg-1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":` + quote(text) +
		`}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2}}`
}

// messageLines 是 Anthropic 写法的流式应答：每个事件是 event: 一行、data: 一行、空一行，以 message_stop 收尾。
// 模型名只在 message_start 事件的 message 对象里。
func messageLines(text string) []string {
	return []string{
		"event: message_start\n",
		`data: {"type":"message_start","message":{"id":"msg-1","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}` + "\n",
		"\n",
		"event: content_block_start\n",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n",
		"\n",
		"event: content_block_delta\n",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + quote(text) + `}}` + "\n",
		"\n",
		"event: content_block_stop\n",
		`data: {"type":"content_block_stop","index":0}` + "\n",
		"\n",
		"event: message_delta\n",
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}` + "\n",
		"\n",
		"event: message_stop\n",
		`data: {"type":"message_stop"}` + "\n",
		"\n",
	}
}

// messageReply 按 Anthropic 的写法回答：非流式是一个 message 对象，流式是 messageLines 那几行。
func messageReply(w http.ResponseWriter, stream bool) {
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, messageObject("好的"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, line := range messageLines("好的") {
		fmt.Fprint(w, line)
	}
}

// messageErrorEvent 是 Anthropic 的流里一条错误的事件。
const messageErrorEvent = "event: error\ndata: " + `{"type":"error","error":{"type":"api_error","message":"模型加载失败"}}` + "\n\n"

// completions 返回收到的文本补全请求。
func (f *fakeChat) completions() []relaySeen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]relaySeen(nil), f.completeGot...)
}

// serveRelay 应答文本补全、Responses 请求（path 是其中一个），并记下收到的请求。
func (f *fakeChat) serveRelay(w http.ResponseWriter, r *http.Request, path string) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		replyError(w, http.StatusBadRequest, "请求体不是 JSON: "+err.Error())
		return
	}
	seen := relaySeen{Model: req.Model, Stream: req.Stream, Body: string(body)}
	act := f.complete
	f.mu.Lock()
	if path == "/v1/completions" {
		f.completeGot = append(f.completeGot, seen)
	} else {
		f.responsesGot = append(f.responsesGot, seen)
		act = f.respond
	}
	f.mu.Unlock()
	if act != nil {
		act(w, req.Stream)
		return
	}
	if path == "/v1/completions" {
		textReply(w, req.Stream)
		return
	}
	responseReply(w, req.Stream)
}

// responses 返回收到的 Responses 请求。
func (f *fakeChat) responses() []relaySeen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]relaySeen(nil), f.responsesGot...)
}

// responseReply 按 Responses 的写法回答一段文字：非流式是一个 response 对象，流式是 responseLines 那几行。
func responseReply(w http.ResponseWriter, stream bool) {
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, responseObject("好的"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, line := range responseLines("好的") {
		fmt.Fprint(w, line)
	}
}

// responseObject 是 Responses 格式的非流式应答：模型写出的文字是 text。
func responseObject(text string) string {
	return `{"id":"resp-1","object":"response","status":"completed","model":"m","output":[{"id":"msg-1","type":"message","role":"assistant",` +
		`"content":[{"type":"output_text","text":` + quote(text) + `}]}],"error":null,"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`
}

// responseLines 是 Responses 格式的流式应答（OpenAI 的写法）：每个事件是 event: 一行、data: 一行、空一行，
// 没有 [DONE]，以 response.completed 收尾。文字是 text。
func responseLines(text string) []string {
	half := len(text) / 2
	for half < len(text) && !utf8.RuneStart(text[half]) {
		half++
	}
	return []string{
		"event: response.created\n",
		`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp-1","status":"in_progress","model":"m","output":[],"error":null}}` + "\n",
		"\n",
		"event: response.output_text.delta\n",
		`data: {"type":"response.output_text.delta","sequence_number":1,"delta":` + quote(text[:half]) + `}` + "\n",
		"\n",
		"event: response.output_text.delta\n",
		`data: {"type":"response.output_text.delta","sequence_number":2,"delta":` + quote(text[half:]) + `}` + "\n",
		"\n",
		"event: response.completed\n",
		`data: {"type":"response.completed","sequence_number":3,"response":{"id":"resp-1","status":"completed","model":"m","error":null}}` + "\n",
		"\n",
	}
}

func newFakeChat(t *testing.T, act func(w http.ResponseWriter, r *http.Request, req chatSeen), models ...string) *fakeChat {
	t.Helper()
	f := &fakeChat{act: act, models: models}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeChat) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/tags" {
		var b strings.Builder
		b.WriteString(`{"models":[`)
		for i, m := range f.models {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"model":%q,"details":{"family":"test"}}`, m)
		}
		b.WriteString(`]}`)
		_, _ = w.Write([]byte(b.String()))
		return
	}
	if r.URL.Path == "/v1/embeddings" {
		f.serveEmbed(w, r)
		return
	}
	if r.URL.Path == "/v1/completions" || r.URL.Path == "/v1/responses" {
		f.serveRelay(w, r, r.URL.Path)
		return
	}
	if r.URL.Path == "/v1/messages" {
		f.serveMessage(w, r)
		return
	}
	if r.URL.Path != "/v1/chat/completions" {
		http.NotFound(w, r)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Model    string `json:"model"`
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
		Stream bool `json:"stream"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		replyError(w, http.StatusBadRequest, "请求体不是 JSON: "+err.Error())
		return
	}
	roles := make([]string, 0, len(req.Messages))
	for _, m := range req.Messages {
		roles = append(roles, m.Role)
	}
	seen := chatSeen{Model: req.Model, Roles: strings.Join(roles, ", "), Stream: req.Stream, Body: string(body)}
	f.mu.Lock()
	f.got = append(f.got, seen)
	f.mu.Unlock()
	if f.act != nil {
		f.act(w, r, seen)
		return
	}
	chatReply(w, seen.Stream, "好的")
}

// requests 返回收到的对话请求。
func (f *fakeChat) requests() []chatSeen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]chatSeen(nil), f.got...)
}

// embeds 返回收到的向量请求。
func (f *fakeChat) embeds() []embedSeen {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]embedSeen(nil), f.embedGot...)
}

func (f *fakeChat) upstream(id string) upstream.Upstream {
	return upstream.Upstream{ID: id, Type: upstream.TypeOllama, BaseURL: f.srv.URL}
}

// serveEmbed 应答向量请求，并记下收到的请求。
func (f *fakeChat) serveEmbed(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req struct {
		Model string          `json:"model"`
		Input json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		replyError(w, http.StatusBadRequest, "请求体不是 JSON: "+err.Error())
		return
	}
	// input 可以是一段文字，也可以是一个数组（数组的每一项是一段文字，或者一段文字的 token）
	inputs := 0
	if trimmed := bytes.TrimSpace(req.Input); len(trimmed) > 0 && trimmed[0] == '"' {
		inputs = 1
	} else if bytes.HasPrefix(trimmed, []byte("[")) {
		var list []json.RawMessage
		_ = json.Unmarshal(trimmed, &list)
		inputs = len(list)
	}
	f.mu.Lock()
	f.embedGot = append(f.embedGot, embedSeen{Model: req.Model, Inputs: inputs, Body: string(body)})
	f.mu.Unlock()
	if f.embed != nil {
		f.embed(w)
		return
	}
	embedReply(w, inputs, 2)
}

// embedReply 按 OpenAI 的写法给 n 条输入各回一条 dim 维的向量（每个数都是 0.1），每条输入算 3 个 token。
func embedReply(w http.ResponseWriter, n, dim int) {
	w.Header().Set("Content-Type", "application/json")
	vectors := make([]string, n)
	for i := range vectors {
		vectors[i] = `{"object":"embedding","index":` + strconv.Itoa(i) + `,"embedding":[` + strings.TrimSuffix(strings.Repeat("0.1,", dim), ",") + `]}`
	}
	fmt.Fprintf(w, `{"object":"list","data":[%s],"model":"m","usage":{"prompt_tokens":%d,"total_tokens":%d}}`,
		strings.Join(vectors, ","), n*3, n*3)
}

// embedFailWith 让上游的向量接口以某个状态码报错，应答体按 OpenAI 的格式。
func embedFailWith(status int, message string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) { replyError(w, status, message) }
}

// textReply 按 OpenAI 的格式回答一段文字：非流式是一个完整的应答，流式是 textLines 那几行。
func textReply(w http.ResponseWriter, stream bool) {
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, textCompletion("好的"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, line := range textLines("好的") {
		fmt.Fprint(w, line)
	}
}

// textCompletion 是 OpenAI 格式的非流式文本补全应答：接着写出的文字是 text。
func textCompletion(text string) string {
	return `{"id":"cmpl-1","object":"text_completion","model":"m","choices":[{"text":` + quote(text) +
		`,"index":0,"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`
}

// textLines 是 text 的流式写法（OpenAI 的格式）：两段文字、一个收尾的分片、结束标记，每一项是流里的一行。
func textLines(text string) []string {
	half := len(text) / 2
	for half < len(text) && !utf8.RuneStart(text[half]) {
		half++
	}
	chunk := func(piece, finish string) string {
		return `data: {"id":"cmpl-1","object":"text_completion","model":"m","choices":[{"text":` + piece +
			`,"index":0,"logprobs":null,"finish_reason":` + finish + `}]}` + "\n"
	}
	return []string{
		chunk(quote(text[:half]), "null"),
		chunk(quote(text[half:]), "null"),
		chunk(`""`, `"stop"`),
		"data: [DONE]\n",
	}
}

// chatReply 按 OpenAI 的格式回答一段话：非流式是一个完整的应答，流式是 sseLines 那几行。
func chatReply(w http.ResponseWriter, stream bool, text string) {
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, completion(text))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, line := range sseLines(text) {
		fmt.Fprint(w, line)
	}
}

// completion 是 OpenAI 格式的非流式应答：回答 text。带一个网关不认识的字段。
func completion(text string) string {
	return `{"id":"chatcmpl-1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":` +
		quote(text) + `},"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5},"some_future_field":{"x": 1}}`
}

// sseLines 是 text 的流式写法（OpenAI 的格式）：两段内容、一个收尾的分片、结束标记，每一项是流里的一行。
func sseLines(text string) []string {
	half := len(text) / 2
	for half < len(text) && !utf8.RuneStart(text[half]) {
		half++
	}
	chunk := func(delta, finish string) string {
		return `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":` + delta +
			`,"logprobs":null,"finish_reason":` + finish + `}]}` + "\n"
	}
	return []string{
		chunk(`{"role":"assistant","content":`+quote(text[:half])+`}`, "null"),
		chunk(`{"content":`+quote(text[half:])+`}`, "null"),
		chunk(`{}`, `"stop"`),
		"data: [DONE]\n",
	}
}

// failWith 让上游以某个状态码报错，应答体按 OpenAI 的格式。
func failWith(status int, message string) func(http.ResponseWriter, *http.Request, chatSeen) {
	return func(w http.ResponseWriter, _ *http.Request, _ chatSeen) { replyError(w, status, message) }
}

// replyError 按 OpenAI 的格式写一个出错的状态码。
func replyError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error":{"message":%s,"type":"api_error","param":null,"code":null}}`, quote(message))
}

// quote 把一个字符串写成 JSON 的写法。
func quote(text string) string {
	out, _ := json.Marshal(text)
	return string(out)
}

// target 是写一个目标的简写。
func target(upstream, model string, weight int) routing.Target {
	return routing.Target{Upstream: upstream, Model: model, Weight: weight}
}

// newRouted 建一个带路由的转发服务。draw 用来控制抽签（nil 时有权重的目标按原来的先后）。
func newRouted(t *testing.T, draw func(n int) int, ups []upstream.Upstream, routes ...routing.Route) *Service {
	t.Helper()
	m, err := upstream.NewManager(ups)
	if err != nil {
		t.Fatalf("上游配置: %v", err)
	}
	table, err := routing.New(routes)
	if err != nil {
		t.Fatalf("路由: %v", err)
	}
	s := New(m, table, nil)
	s.draw = draw
	return s
}

// chatOutput 收下一次转发交给调用方的全部输出。应答是原样转交的（chunks 是每一段的原文）；
// 另外把其中的回答文字拼起来（text），方便比较。
type chatOutput struct {
	calls  []*Call
	chunks []string
	text   string
}

func (o *chatOutput) emit(call *Call, chunk []byte) error {
	o.calls = append(o.calls, call)
	o.chunks = append(o.chunks, string(chunk))
	o.text += replyText(string(chunk))
	return nil
}

// replyText 取出一段 OpenAI 格式应答里的回答文字：完整的应答取 message.content，流里的一行取 delta.content。
func replyText(chunk string) string {
	payload := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(chunk), "data:"))
	var reply struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal([]byte(payload), &reply) == nil && len(reply.Choices) > 0 {
		return reply.Choices[0].Message.Content + reply.Choices[0].Delta.Content
	}
	return ""
}

func hitsOf(s *Service, rule string) int64 {
	for _, r := range s.Rules() {
		if r.ID == rule {
			return r.Hits
		}
	}
	return -1
}

// ---- 命中路由 ----

// 模型名命中路由时交给路由的目标：上游按目标里写的那个选，模型名换成上游那边的。
// 调用方的请求不被修改，转换记录里记下请求的名字和命中的路由。
func TestChat_RouteAliasesModel(t *testing.T) {
	a := newFakeChat(t, nil)
	b := newFakeChat(t, nil)
	s := newRouted(t, nil, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("b", "gemma3:4b", 1)}})
	req := &llm.ChatRequest{Model: "chat", Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "你好"},
		{Role: llm.RoleSystem, Content: "指令"},
	}}
	var out chatOutput

	call, err := s.Chat(context.Background(), req, "REQ-R", out.emit)

	if err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	// 两个上游都没有叫 chat 的模型：请求能成功，说明走的是路由，交给了 b
	if call.Target.Upstream.ID != "b" || call.Target.Model != "gemma3:4b" {
		t.Errorf("应交给路由的目标（b 上的 gemma3:4b），实际 %+v", call.Target)
	}
	if got := b.requests(); len(got) != 1 || got[0].Model != "gemma3:4b" {
		t.Errorf("上游 b 应收到一个模型名为 gemma3:4b 的请求，实际 %+v", got)
	}
	if got := a.requests(); len(got) != 0 {
		t.Errorf("不应请求上游 a，实际收到 %d 个", len(got))
	}
	// 按目标那边的模型转换：gemma 要求 system 在最前面
	if got := b.requests()[0]; got.Roles != "system, user" {
		t.Errorf("应按上游那边的模型做结构转换，实际发出去的角色序列是 %q", got.Roles)
	}
	// 调用方的请求原样不动
	if req.Model != "chat" || req.Messages[0].Role != llm.RoleUser || len(out.calls) != 1 || out.calls[0] != call || out.text != "好的" {
		t.Errorf("调用方的请求不应被修改，输出应说明来自哪一次调用: model=%q 角色[0]=%s 调用 %d 次 输出 %q", req.Model, req.Messages[0].Role, len(out.calls), out.text)
	}

	records := s.Records()
	if len(records) != 1 {
		t.Fatalf("应记下 1 条转换记录，实际 %d", len(records))
	}
	if rec := records[0]; rec.RequestID != "REQ-R" || rec.Requested != "chat" || rec.Model != "gemma3:4b" || rec.Route != "chat" ||
		rec.Upstream != "b" || rec.Family != "gemma" || rec.Error != "" {
		t.Errorf("转换记录不符合预期: %+v", rec)
	}
}

// 应答原样转交：网关不认识的字段照旧，流里的每一行读到哪一行交哪一行。
func TestChat_RelaysReplyVerbatim(t *testing.T) {
	const reply = `{"id":"chatcmpl-1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"好的"},"some_future_field":{"x": 1}}],"usage":{"prompt_tokens":3}}`
	lines := []string{
		`data: {"id":"chatcmpl-1","model":"m","choices":[{"index":0,"delta":{"reasoning_content":"想一想","content":"好"}}]}` + "\n",
		"\n",
		`data: {"id":"chatcmpl-1","model":"m","choices":[{"index":0,"delta":{"content":"的"},"finish_reason":"stop"}]}` + "\n",
		"data: [DONE]\n",
		"\n",
	}
	a := newFakeChat(t, func(w http.ResponseWriter, _ *http.Request, req chatSeen) {
		if req.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, strings.Join(lines, ""))
			return
		}
		fmt.Fprint(w, reply)
	})
	s, _ := newService(t, a.upstream("a"))
	messages := []llm.Message{{Role: llm.RoleUser, Content: "你好"}}

	var out chatOutput
	_, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "m", Messages: messages}, "", out.emit)
	if err != nil || len(out.chunks) != 1 || out.chunks[0] != reply || out.text != "好的" {
		t.Errorf("非流式的应答应原样交出一次，实际 err=%v %+v", err, out.chunks)
	}

	out = chatOutput{}
	_, err = s.Chat(context.Background(), &llm.ChatRequest{Model: "m", Stream: true, Messages: messages}, "", out.emit)
	if err != nil || len(out.chunks) != len(lines) || out.text != "好的" {
		t.Fatalf("流式的应答应逐行原样交出，实际 err=%v %+v", err, out.chunks)
	}
	for i := range lines {
		if out.chunks[i] != lines[i] {
			t.Errorf("第 %d 行 = %q，期望 %q", i+1, out.chunks[i], lines[i])
		}
	}
}

// 请求里网关不认识的东西原样带给上游：参数照抄，规则动过的消息只改被改的字段。
func TestChat_ForwardsWhatItDoesNotInterpret(t *testing.T) {
	a := newFakeChat(t, nil)
	s, _ := newService(t, a.upstream("a"))
	req := &llm.ChatRequest{
		Model:  "gemma3:4b",
		Stream: true,
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: "你好 <b>", Raw: json.RawMessage(`{"role": "user", "content": "你好 <b>", "weight": [1, 2]}`)},
			// gemma 的规则把靠后的 system 挪到最前面；这条消息的原样写法里带着网关不认识的字段
			{Role: llm.RoleSystem, Content: "指令", Raw: json.RawMessage(`{"role": "system", "content": "指令", "name": "sys"}`)},
		},
		Fields: map[string]json.RawMessage{"stream": []byte(`true`), "temperature": []byte(`0.3`), "some_future_param": []byte(`[1, 2]`)},
	}

	if _, err := s.Chat(context.Background(), req, "", (&chatOutput{}).emit); err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	// 规则只挪了 system 的位置：两条消息都是原样
	want := `{"messages":[{"role": "system", "content": "指令", "name": "sys"},{"role": "user", "content": "你好 <b>", "weight": [1, 2]}],"model":"gemma3:4b","some_future_param":[1, 2],"stream":true,"temperature":0.3}`
	if got := a.requests(); len(got) != 1 || got[0].Body != want {
		t.Errorf("发给上游的请求体不符合预期:\n实际 %s\n期望 %s", got[0].Body, want)
	}
}

// 上游里有一个和路由同名的模型时，请求这个名字走的是路由。
func TestChat_RouteWinsOverSameNamedModel(t *testing.T) {
	a := newFakeChat(t, nil, "x")
	b := newFakeChat(t, nil, "x")
	s := newRouted(t, nil, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "x", Targets: []routing.Target{target("b", "", 1)}})
	ctx := context.Background()
	messages := []llm.Message{{Role: llm.RoleUser, Content: "你好"}}

	call, err := s.Chat(ctx, &llm.ChatRequest{Model: "x", Messages: messages}, "", (&chatOutput{}).emit)

	if err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	// 目标没写上游模型名：按路由名去要这个模型
	if call.Target.Upstream.ID != "b" || call.Target.Model != "x" {
		t.Errorf("应交给路由的目标 b，模型名沿用路由名，实际 %+v", call.Target)
	}
	if len(a.requests()) != 0 || len(b.requests()) != 1 {
		t.Errorf("只应请求上游 b，实际 a=%d 个 b=%d 个", len(a.requests()), len(b.requests()))
	}

	prepared, err := s.Prepare(ctx, &llm.ChatRequest{Model: "x", Messages: messages}, "")
	if err != nil {
		t.Fatalf("Prepare() 报错: %v", err)
	}
	if prepared.Target.Upstream.ID != "b" {
		t.Errorf("Prepare() 也应按路由选目标，实际 %+v", prepared.Target)
	}
}

// 没有命中路由的模型名，按原来的办法直接找上游；直接找出来的那一个失败了也不换别的上游。
func TestChat_UnroutedNameResolvesDirectly(t *testing.T) {
	a := newFakeChat(t, failWith(http.StatusNotFound, "模型不在"), "a-model", "shared")
	b := newFakeChat(t, nil, "b-model", "shared")
	s := newRouted(t, nil, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "alias", Targets: []routing.Target{target("b", "b-model", 1)}})
	ctx := context.Background()

	_, err := s.Chat(ctx, &llm.ChatRequest{Model: "shared", Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}}, "", (&chatOutput{}).emit)

	// 重名的模型归配置里靠前的上游 a；a 找不到模型时不会改去请求 b（b 也有 shared）。要让它们互为备份，得建一条路由
	wantError(t, err, http.StatusNotFound, "model_not_found")
	if len(a.requests()) != 1 || len(b.requests()) != 0 {
		t.Errorf("应只请求上游 a，实际 a=%d 个 b=%d 个", len(a.requests()), len(b.requests()))
	}
	if rec := s.Records()[0]; rec.Route != "" || rec.Requested != "shared" {
		t.Errorf("直接找上游的请求不应记路由名，实际 %+v", rec)
	}
}

// 有权重的目标按权重抽签排先后：抽到哪个先试哪个。备用的（权重为 0）排在最后。
func TestChat_WeightedOrder(t *testing.T) {
	tests := []struct {
		name  string
		draw  func(n int) int
		first string
	}{
		{"不抽签时按原来的先后", nil, "a"},
		{"每次抽到最小的数", func(n int) int { return 0 }, "a"},
		{"每次抽到中间的数", func(n int) int { return 1 }, "b"},
		{"每次抽到最大的数", func(n int) int { return n - 1 }, "c"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakes := map[string]*fakeChat{
				"a": newFakeChat(t, nil), "b": newFakeChat(t, nil), "c": newFakeChat(t, nil), "spare": newFakeChat(t, nil),
			}
			ups := []upstream.Upstream{fakes["spare"].upstream("spare"), fakes["a"].upstream("a"), fakes["b"].upstream("b"), fakes["c"].upstream("c")}
			// 备用目标写在最前面，也不该轮到它先上
			s := newRouted(t, tt.draw, ups, routing.Route{Name: "chat", Targets: []routing.Target{
				target("spare", "", 0), target("a", "", 1), target("b", "", 1), target("c", "", 2),
			}})

			call, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}}, "", (&chatOutput{}).emit)

			if err != nil {
				t.Fatalf("Chat() 报错: %v", err)
			}
			if call.Target.Upstream.ID != tt.first {
				t.Errorf("应先试 %s，实际 %+v", tt.first, call.Target)
			}
			// 成功了就不再试别的目标
			for id, f := range fakes {
				want := 0
				if id == tt.first {
					want = 1
				}
				if len(f.requests()) != want {
					t.Errorf("上游 %s 应收到 %d 个请求，实际 %d 个", id, want, len(f.requests()))
				}
			}
		})
	}
}

// 正式环境里的抽签用的是随机数：抽得多了，先试哪个目标的比例应当贴近权重。
func TestChat_DefaultDrawFollowsWeights(t *testing.T) {
	fakes := map[string]*fakeChat{"a": newFakeChat(t, nil), "b": newFakeChat(t, nil), "c": newFakeChat(t, nil)}
	// 和正式环境一样用随机数抽签
	s := newRouted(t, rand.IntN, []upstream.Upstream{fakes["a"].upstream("a"), fakes["b"].upstream("b"), fakes["c"].upstream("c")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "", 2), target("b", "", 1), target("c", "", 0)}})
	ctx := context.Background()

	const total = 6000
	first := map[string]int{}
	for i := 0; i < total; i++ {
		p, err := s.plan(ctx, "chat", s.draw)
		if err != nil {
			t.Fatalf("plan() 报错: %v", err)
		}
		first[p.targets[0].Upstream.ID]++
	}

	// 权重是 2 : 1，6000 次里 a 排在第一位的次数应在 4000 上下（标准差约 37）；备用的 c 永远排在有权重的之后
	if first["a"] < 3850 || first["a"] > 4150 || first["c"] != 0 || first["a"]+first["b"] != total {
		t.Errorf("先试各个目标的次数不符合权重 2 : 1: %v（共 %d 次）", first, total)
	}
}

// 很多请求同时来：每个请求各抽各的签，各自记各的转换记录，互不干扰。
func TestChat_Concurrent(t *testing.T) {
	fakes := map[string]*fakeChat{"a": newFakeChat(t, failWith(http.StatusInternalServerError, "boom")), "b": newFakeChat(t, nil), "c": newFakeChat(t, nil)}
	s := newRouted(t, rand.IntN, []upstream.Upstream{fakes["a"].upstream("a"), fakes["b"].upstream("b"), fakes["c"].upstream("c")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "", 1), target("b", "", 1), target("c", "", 1), target("c", "backup-model", 0)}})
	// 记录留得够多，检查的时候这一笔的记录还没被挤掉
	s.records = transform.NewRecords(100000)
	ctx := context.Background()

	const workers, each = 16, 25
	var wg sync.WaitGroup
	var mu sync.Mutex
	recordCounts := map[string]int{}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				trace := fmt.Sprintf("REQ-%d-%d", w, i)
				var seen *Call
				var err error
				var call *Call
				call, err = s.Chat(ctx, &llm.ChatRequest{Model: "chat", Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}}, trace, func(c *Call, _ []byte) error {
					seen = c
					return nil
				})
				if err != nil || call.Target.Upstream.ID == "a" {
					t.Errorf("请求 %s 没有换到别的目标: call=%+v err=%v", trace, call.Target, err)
					continue
				}
				// emit 拿到的就是返回的那一次调用
				if seen != call {
					t.Errorf("请求 %s：emit 拿到的调用和返回的不是同一个", trace)
				}
				// a 一定会失败。它排在第一位时这次请求有两条记录（a 失败、另一个成功），否则只有成功的那一条
				var mine []transform.Record
				for _, rec := range s.Records() {
					if rec.RequestID == trace {
						mine = append(mine, rec)
					}
				}
				if len(mine) < 1 || len(mine) > 2 {
					t.Errorf("请求 %s 应有 1 或 2 条记录，实际 %d 条", trace, len(mine))
				}
				for _, rec := range mine {
					if failed := rec.Upstream == "a"; failed != (rec.Error != "") {
						t.Errorf("请求 %s 的记录不对：上游 %s 的失败原因 %q", trace, rec.Upstream, rec.Error)
					}
				}
				mu.Lock()
				recordCounts[trace] = len(mine)
				mu.Unlock()
			}
		}(w)
	}
	wg.Wait()

	// 一笔一条都没丢：记录的总数等于各笔的和
	total := 0
	for _, n := range recordCounts {
		total += n
	}
	if got := len(s.Records()); got != total || len(recordCounts) != workers*each {
		t.Errorf("应有 %d 条记录（%d 个请求），实际 %d 条（%d 个请求）", total, workers*each, got, len(recordCounts))
	}
}

// ---- 故障转移 ----

// 排在前面的目标在开工之前失败时，换下一个目标：连不上、返回了错误、应答的格式不对都算。
func TestChat_Failover(t *testing.T) {
	// 状态码是 200，应答却是一条错误：流式的在流的第一行里，非流式的在应答体里
	errorInReply := func(w http.ResponseWriter, _ *http.Request, req chatSeen) {
		w.Header().Set("Content-Type", "text/event-stream")
		if req.Stream {
			fmt.Fprint(w, `data: {"error":{"message":"模型加载失败","type":"api_error"}}`+"\n")
			return
		}
		fmt.Fprint(w, `{"error":{"message":"模型加载失败","type":"api_error"}}`)
	}
	garbage := func(w http.ResponseWriter, _ *http.Request, _ chatSeen) {
		_, _ = w.Write([]byte("<html>502 Bad Gateway</html>"))
	}
	tests := []struct {
		name string
		act  func(w http.ResponseWriter, r *http.Request, req chatSeen)
		// aUnreached 表示上游 a 根本没收到请求（连不上）。
		aUnreached bool
	}{
		{"上游找不到模型", failWith(http.StatusNotFound, "model 'chat' not found"), false},
		{"上游返回 400", failWith(http.StatusBadRequest, "invalid prompt"), false},
		{"上游内部错误", failWith(http.StatusInternalServerError, "boom"), false},
		{"上游不让访问", failWith(http.StatusForbidden, "forbidden"), false},
		{"应答的格式不对", garbage, false},
		{"应答里是一条错误", errorInReply, false},
		{"连不上", nil, true},
	}
	for _, tt := range tests {
		for _, stream := range []bool{false, true} {
			name := tt.name
			if stream {
				name += "（流式请求）"
			}
			t.Run(name, func(t *testing.T) {
				a := newFakeChat(t, tt.act)
				if tt.aUnreached {
					a.srv.Close()
				}
				b := newFakeChat(t, nil)
				s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
					routing.Route{Name: "chat", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
				var out chatOutput

				call, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Stream: stream, Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}}, "REQ-F", out.emit)

				if err != nil {
					t.Fatalf("换到下一个目标后应成功，实际报错: %v", err)
				}
				if call.Target.Upstream.ID != "b" {
					t.Errorf("应由上游 b 应答，实际 %+v", call.Target)
				}
				if len(b.requests()) != 1 || b.requests()[0].Stream != stream {
					t.Errorf("上游 b 应收到 1 个流式标记为 %v 的请求，实际 %+v", stream, b.requests())
				}
				// 调用方只看到 b 的输出：流式是 sseLines 那几行，非流式是一个完整的应答
				for i, c := range out.calls {
					if c.Target.Upstream.ID != "b" {
						t.Errorf("第 %d 次输出应来自上游 b，实际 %+v", i+1, c.Target)
					}
				}
				want := 1
				if stream {
					want = len(sseLines("好的"))
				}
				if len(out.calls) != want || out.text != "好的" {
					t.Errorf("应有 %d 次输出、内容 %q，实际 %d 次、%q", want, "好的", len(out.calls), out.text)
				}

				// 两个目标各有一条转换记录，失败的那条带着原因
				records := s.Records()
				if len(records) != 2 {
					t.Fatalf("应记下 2 条转换记录，实际 %d", len(records))
				}
				if ok, failed := records[0], records[1]; ok.Upstream != "b" || ok.Error != "" || failed.Upstream != "a" ||
					failed.RequestID != "REQ-F" || failed.Route != "chat" || failed.Error == "" {
					t.Errorf("记录应是一条成功的（b）和一条带失败原因的（a），实际 %+v / %+v", ok, failed)
				}
			})
		}
	}
}

// 有权重的目标都失败了，才轮到备用的。
func TestChat_BackupUsedWhenActiveFail(t *testing.T) {
	a := newFakeChat(t, failWith(http.StatusServiceUnavailable, "busy"))
	spare := newFakeChat(t, nil)
	s := newRouted(t, nil, []upstream.Upstream{a.upstream("a"), spare.upstream("spare")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "", 3), target("spare", "fallback-model", 0)}})

	call, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}}, "", (&chatOutput{}).emit)

	if err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	if call.Target.Upstream.ID != "spare" || call.Target.Model != "fallback-model" {
		t.Errorf("应由备用目标应答，实际 %+v", call.Target)
	}
	if got := spare.requests(); len(got) != 1 || got[0].Model != "fallback-model" {
		t.Errorf("备用上游应收到 1 个请求，实际 %+v", got)
	}
}

// 已经给调用方写出过内容之后，目标再失败就不换了：流到一半的响应没法从头再来。
func TestChat_NoFailoverAfterOutput(t *testing.T) {
	a := newFakeChat(t, func(w http.ResponseWriter, _ *http.Request, _ chatSeen) {
		// 写出两段话，然后没有结束标记就断了
		w.Header().Set("Content-Type", "text/event-stream")
		lines := sseLines("说了一半")
		fmt.Fprint(w, lines[0]+lines[1])
	})
	b := newFakeChat(t, nil)
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
	var out chatOutput

	call, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Stream: true, Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}}, "REQ-H", out.emit)

	wantError(t, err, http.StatusBadGateway, "upstream_bad_response")
	if call == nil || call.Target.Upstream.ID != "a" {
		t.Errorf("应返回失败的那一次调用（上游 a），实际 %+v", call)
	}
	if len(b.requests()) != 0 {
		t.Errorf("已经写出过内容之后不应再试别的目标，实际请求了上游 b %d 次", len(b.requests()))
	}
	if out.text != "说了一半" {
		t.Errorf("已经写出去的内容应原样交给调用方，实际 %q", out.text)
	}
	if records := s.Records(); len(records) != 1 || records[0].Error == "" {
		t.Errorf("应留下一条带失败原因的记录，实际 %+v", records)
	}
}

// 全部目标都失败：返回第一个目标的错误，说明里带上其余目标失败的原因。
func TestChat_AllTargetsFail(t *testing.T) {
	a := newFakeChat(t, failWith(http.StatusNotFound, "model 'chat' not found"))
	b := newFakeChat(t, nil)
	b.srv.Close()
	c := newFakeChat(t, failWith(http.StatusInternalServerError, "boom"))
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b"), c.upstream("c")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "", 1), target("b", "real-b", 1), target("c", "", 0)}})

	call, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}}, "", (&chatOutput{}).emit)

	// 错误按第一个目标定的：a 找不到模型
	wantError(t, err, http.StatusNotFound, "model_not_found")
	var e *llm.Error
	errors.As(err, &e)
	if !strings.Contains(e.Message, "上游 a 找不到模型 chat") {
		t.Errorf("说明里应有第一个目标失败的原因，实际 %q", e.Message)
	}
	for _, want := range []string{"其它目标也试过了", "上游 b 上的模型 real-b", "连不上上游 b", "上游 c 上的模型 chat", "HTTP 500"} {
		if !strings.Contains(e.Message, want) {
			t.Errorf("说明里应有 %q，实际 %q", want, e.Message)
		}
	}
	// 每个目标都试过一次
	if len(a.requests()) != 1 || len(c.requests()) != 1 {
		t.Errorf("每个目标应各试一次，实际 a=%d c=%d", len(a.requests()), len(c.requests()))
	}
	if call == nil || call.Target.Upstream.ID != "a" {
		t.Errorf("应返回第一个失败的尝试（上游 a），实际 %+v", call)
	}
	if records := s.Records(); len(records) != 3 {
		t.Errorf("三个目标应各有一条记录，实际 %d 条", len(records))
	} else if records[2].Upstream != "a" || records[2].Error == "" || records[1].Upstream != "b" || records[1].Error == "" || records[0].Upstream != "c" || records[0].Error == "" {
		t.Errorf("三条记录都应带上失败原因，实际 %+v", records)
	}
}

// 说明里附的「其余目标为什么失败」每一条都有长度上限：上游给的错误正文可能很长。
func TestWithOtherFailures_BriefsTheRest(t *testing.T) {
	long := llm.NewError(http.StatusBadGateway, llm.TypeUpstream, "upstream_error", strings.Repeat("长", 500))

	err := withOtherFailures(llm.NewError(502, llm.TypeUpstream, "upstream_error", "第一个失败了"), []targetFailure{
		{target: Target{Upstream: upstream.Upstream{ID: "b"}, Model: "m"}, err: long},
	})

	var e *llm.Error
	errors.As(err, &e)
	want := "第一个失败了（这条路由的其它目标也试过了，同样失败：上游 b 上的模型 m: " + strings.Repeat("长", failureBriefLen) + "…）"
	if e.Message != want {
		t.Errorf("说明不符合预期:\n得到 %q\n期望 %q", e.Message, want)
	}
	// 原来的错误不被修改
	if long.Message != strings.Repeat("长", 500) {
		t.Error("不应修改原来的错误")
	}
	// 不是给调用方的错误时原样返回
	plain := errors.New("内部错误")
	if withOtherFailures(plain, nil) != plain {
		t.Error("别的错误应原样返回")
	}
}

// 调用方断开了：请求就此结束，不换目标（换了也没人接收）。
func TestChat_CallerGoneDoesNotFailover(t *testing.T) {
	a := newFakeChat(t, func(_ http.ResponseWriter, r *http.Request, _ chatSeen) {
		// 一直不回答，直到调用方断开
		<-r.Context().Done()
	})
	b := newFakeChat(t, nil)
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	defer cancel()

	_, err := s.Chat(ctx, &llm.ChatRequest{Model: "chat", Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}}, "", (&chatOutput{}).emit)

	if err == nil {
		t.Fatal("调用方断开之后应返回错误")
	}
	if len(b.requests()) != 0 {
		t.Errorf("调用方断开时不应换目标，实际请求了上游 b %d 次", len(b.requests()))
	}
}

// 换不换目标只看「是不是这个目标的上游出的错」。下面几种情况换了也没用：请求本身的问题、调用方断开。
// 这里把对话适配器换成假的，因为这几种情况没法靠假的 HTTP 服务稳定地造出来。
func TestChat_OnlyUpstreamFailuresFailOver(t *testing.T) {
	newService := func(t *testing.T) *Service {
		a := newFakeChat(t, nil)
		b := newFakeChat(t, nil)
		return newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
			routing.Route{Name: "chat", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
	}
	messages := []llm.Message{{Role: llm.RoleUser, Content: "你好"}}

	// 适配器按请求算被取了几次，就是试了几个目标
	providers := func(p upstream.ChatProvider) (*Service, *int32) {
		original := chatProviderFor
		t.Cleanup(func() { chatProviderFor = original })
		asked := new(int32)
		chatProviderFor = func(upstream.Upstream) (upstream.ChatProvider, bool) {
			*asked++
			return p, true
		}
		return newService(t), asked
	}

	t.Run("请求本身的问题", func(t *testing.T) {
		s, asked := providers(&fakeChatProvider{err: llm.BadParameter("temperature", "取值超出范围")})

		_, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Messages: messages}, "", (&chatOutput{}).emit)

		wantError(t, err, http.StatusBadRequest, "")
		if *asked != 1 {
			t.Errorf("请求本身有问题时不该换目标，实际试了 %d 个", *asked)
		}
	})

	t.Run("向调用方写出响应失败", func(t *testing.T) {
		s, asked := providers(&fakeChatProvider{})
		stop := errors.New("调用方已经断开")

		_, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Messages: messages}, "", func(*Call, []byte) error {
			return stop
		})

		if !errors.Is(err, stop) {
			t.Errorf("emit 的错误应原样返回，实际 %v", err)
		}
		if *asked != 1 {
			t.Errorf("调用方断开时不该换目标，实际试了 %d 个", *asked)
		}
	})

	t.Run("不支持对话的上游跳过", func(t *testing.T) {
		original := chatProviderFor
		t.Cleanup(func() { chatProviderFor = original })
		chatProviderFor = func(u upstream.Upstream) (upstream.ChatProvider, bool) {
			if u.ID == "a" {
				return nil, false
			}
			return &fakeChatProvider{}, true
		}
		s := newService(t)

		call, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Messages: messages}, "", (&chatOutput{}).emit)

		if err != nil {
			t.Fatalf("Chat() 报错: %v", err)
		}
		if call.Target.Upstream.ID != "b" {
			t.Errorf("应交给支持对话的目标 b，实际 %+v", call.Target)
		}
	})

	t.Run("都不支持对话", func(t *testing.T) {
		original := chatProviderFor
		t.Cleanup(func() { chatProviderFor = original })
		chatProviderFor = func(upstream.Upstream) (upstream.ChatProvider, bool) { return nil, false }
		s := newService(t)

		_, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Messages: messages}, "", (&chatOutput{}).emit)

		wantError(t, err, http.StatusNotImplemented, "unsupported_upstream")
	})
}

// 规则的命中次数按请求记，不按尝试记：一个请求换了目标重试，只算一次。
func TestChat_HitsCountedOncePerRequest(t *testing.T) {
	a := newFakeChat(t, failWith(http.StatusInternalServerError, "boom"))
	b := newFakeChat(t, nil)
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "gemma3:4b", 1), target("b", "gemma3:4b", 1)}})

	_, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "你好"},
		{Role: llm.RoleSystem, Content: "位置靠后的指令"},
	}}, "", (&chatOutput{}).emit)

	if err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	// 两个目标那边的模型都属于 gemma 家族，两次尝试都做了 system 置顶的转换
	if hits := hitsOf(s, "system-first"); hits != 1 {
		t.Errorf("一次请求只应记 1 次命中，实际 %d", hits)
	}
}

// 一个路由的各个目标可能是不同的模型：每个目标按自己那边的模型转换。
func TestChat_TransformsForEachTarget(t *testing.T) {
	a := newFakeChat(t, failWith(http.StatusInternalServerError, "boom"))
	b := newFakeChat(t, nil)
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "gemma3:4b", 1), target("b", "qwen2.5:7b", 1)}})

	_, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "一"},
		{Role: llm.RoleUser, Content: "二"},
	}}, "", (&chatOutput{}).emit)

	if err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	// gemma 的模板要求角色交替：连续的两条 user 合并成一条。qwen 不用合并
	if got := a.requests(); len(got) != 1 || got[0].Roles != "user" {
		t.Errorf("发给 gemma 的应是合并之后的一条消息，实际 %+v", got)
	}
	if got := b.requests(); len(got) != 1 || got[0].Roles != "user, user" {
		t.Errorf("发给 qwen 的应是原来的两条消息，实际 %+v", got)
	}
	records := s.Records()
	if len(records) != 2 || records[0].Model != "qwen2.5:7b" || records[0].Family != "qwen" || records[0].Error != "" ||
		records[1].Model != "gemma3:4b" || records[1].Family != "gemma" || records[1].Error == "" {
		t.Errorf("两个目标的记录应各自记下那边的模型和家族，实际 %+v", records)
	}
}

// 路由指向的上游已经不在了（不该发生：保存路由和删除上游时都检查过），跳过它；一个不剩时说明原因。
func TestChat_RouteTargetsMissing(t *testing.T) {
	a := newFakeChat(t, nil)
	routes := []routing.Route{{Name: "chat", Targets: []routing.Target{target("gone", "", 1), target("a", "real-model", 1)}}}

	t.Run("还剩一个", func(t *testing.T) {
		s := newRouted(t, nil, []upstream.Upstream{a.upstream("a")}, routes...)

		call, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}}, "", (&chatOutput{}).emit)

		if err != nil {
			t.Fatalf("Chat() 报错: %v", err)
		}
		if call.Target.Upstream.ID != "a" || call.Target.Model != "real-model" {
			t.Errorf("应交给还在的那个目标，实际 %+v", call.Target)
		}
	})

	t.Run("一个不剩", func(t *testing.T) {
		s := newRouted(t, nil, nil, routes...)

		_, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}}, "", (&chatOutput{}).emit)

		// 不能退回去按模型名找上游：chat 是给调用方看的名字，上游那边没有它
		wantError(t, err, http.StatusServiceUnavailable, "route_unavailable")
	})
}

// 选不出去处的请求不留转换记录、不调用 emit。
func TestChat_Unroutable(t *testing.T) {
	s := newRouted(t, nil, nil)

	call, err := s.Chat(context.Background(), &llm.ChatRequest{Model: "chat", Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}}, "", (&chatOutput{}).emit)

	wantError(t, err, http.StatusServiceUnavailable, "no_upstream")
	if call != nil || len(s.Records()) != 0 {
		t.Errorf("选不出去处时不应有调用和记录，实际 call=%v 记录 %d 条", call, len(s.Records()))
	}
}

// ---- 模型列表、试一试、查一查 ----

// 模型列表先列路由，再列各上游的模型；和路由重名的上游模型不列（请求它时走的是路由）。
func TestModels_WithRoutes(t *testing.T) {
	a := newFakeChat(t, nil, "a-model", "shared")
	b := newFakeChat(t, nil, "b-model", "shared")
	s := newRouted(t, nil, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "shared", Targets: []routing.Target{target("a", "", 1)}},
		routing.Route{Name: "alias", Targets: []routing.Target{target("b", "b-model", 1)}})

	got := s.Models(context.Background())

	var keys []string
	for _, e := range got {
		if e.Route != "" {
			keys = append(keys, "路由 "+e.Route)
			continue
		}
		keys = append(keys, e.Upstream.ID+"/"+e.Model.ID)
	}
	if want := []string{"路由 shared", "路由 alias", "a/a-model", "b/b-model"}; strings.Join(keys, ", ") != strings.Join(want, ", ") {
		t.Errorf("模型列表 = %v，期望 %v", keys, want)
	}
}

// 试一试：模型名命中路由时，按排在第一位的那个目标转换，并说明命中的路由和目标个数。
func TestPreview_Routed(t *testing.T) {
	a := newFakeChat(t, nil)
	s := newRouted(t, nil, []upstream.Upstream{a.upstream("a")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "gemma3:4b", 1), target("a", "qwen2.5:7b", 0)}})
	messages := func() []llm.Message {
		return []llm.Message{{Role: llm.RoleUser, Content: "一"}, {Role: llm.RoleUser, Content: "二"}}
	}

	got := s.Preview(context.Background(), &llm.ChatRequest{Model: "chat", Messages: messages()})

	if got.Model != "gemma3:4b" || got.Family != "gemma" || got.Upstream != "a" || got.Route != "chat" || got.RouteTargets != 2 {
		t.Errorf("试一试的结果不符合预期: %+v", got)
	}
	if got.After != "user" || len(got.Messages) != 1 || got.Messages[0].Content != "一\n\n二" {
		t.Errorf("应按第一个目标的模型（gemma）转换，实际 %+v", got.Messages)
	}

	// 没有命中路由时不带路由信息
	got = s.Preview(context.Background(), &llm.ChatRequest{Model: "随便写", Messages: messages()})
	if got.Route != "" || got.RouteTargets != 0 || got.Upstream != "a" || got.After != "user, user" {
		t.Errorf("没有命中路由时不应带路由信息，实际 %+v", got)
	}
}

// 查一查：说清楚一个模型名会交给谁。
func TestLookup(t *testing.T) {
	ctx := context.Background()
	a := newFakeChat(t, nil, "a-model")
	b := newFakeChat(t, nil, "b-model")
	s := newRouted(t, nil, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "a-model", 3), target("b", "", 1), target("b", "b-model", 0)}})

	got := s.Lookup(ctx, "chat")

	if got.Model != "chat" || got.Via != ViaRoute || got.Route.Name != "chat" || got.Upstream != "" || got.Error != "" {
		t.Errorf("命中的应是路由: %+v", got)
	}
	if shares := fmt.Sprint(got.Shares); shares != "[0.75 0.25 0]" {
		t.Errorf("比例不符合预期: %s", shares)
	}

	// 没有命中路由：按模型名直接找上游
	if got := s.Lookup(ctx, "b-model"); got.Via != ViaUpstream || got.Upstream != "b" || got.Error != "" || got.Route.Name != "" {
		t.Errorf("没有命中路由时应直接找上游 b: %+v", got)
	}

	// 找不到模型：说明原因
	if got := s.Lookup(ctx, "ghost"); got.Via != "" || got.Error == "" || !strings.Contains(got.Error, "ghost") {
		t.Errorf("找不到模型时应说明原因: %+v", got)
	}

	empty, _ := newService(t)
	if got := empty.Lookup(ctx, "x"); got.Via != "" || !strings.Contains(got.Error, "还没有添加上游") {
		t.Errorf("没有上游时应说明原因: %+v", got)
	}
}
