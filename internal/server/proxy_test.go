package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/config"
	"github.com/xiaozhuang0433/das-schnappi/internal/settings"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// chatBody 是一份普通的对话请求：system 消息故意放在靠后的位置，让转换规则有的可做。
const chatBody = `{"model":"qwen2.5:7b","messages":[{"role":"user","content":"你好"},{"role":"system","content":"指令"}]}`

// completionReply 是假上游的非流式应答（OpenAI 的格式）。带着一个网关不认识的字段 some_future_field，用来看应答是不是原样交回的。
const completionReply = `{"id":"chatcmpl-fake","object":"chat.completion","created":1798600000,"model":"qwen2.5:7b","system_fingerprint":"fp_fake","choices":[{"index":0,"message":{"role":"assistant","content":"你好！很高兴见到你。","refusal":null},"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":12,"total_tokens":20},"some_future_field":{"x": 1}}`

// streamLines 是假上游的流式应答（OpenAI 的格式），每一项是流里的一行：开头的角色分片、两段文本、带用量的收尾分片、结束标记，行间用空行隔开。
var streamLines = []string{
	`data: {"id":"chatcmpl-fake","object":"chat.completion.chunk","created":1798600000,"model":"qwen2.5:7b","system_fingerprint":"fp_fake","choices":[{"index":0,"delta":{"role":"assistant","content":""},"logprobs":null,"finish_reason":null}]}`,
	``,
	`data: {"id":"chatcmpl-fake","object":"chat.completion.chunk","created":1798600000,"model":"qwen2.5:7b","system_fingerprint":"fp_fake","choices":[{"index":0,"delta":{"content":"你好"},"logprobs":null,"finish_reason":null}]}`,
	``,
	`data: {"id":"chatcmpl-fake","object":"chat.completion.chunk","created":1798600000,"model":"qwen2.5:7b","system_fingerprint":"fp_fake","choices":[{"index":0,"delta":{"content":"！"},"logprobs":null,"finish_reason":null}]}`,
	``,
	`data: {"id":"chatcmpl-fake","object":"chat.completion.chunk","created":1798600000,"model":"qwen2.5:7b","system_fingerprint":"fp_fake","choices":[{"index":0,"delta":{},"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":6,"total_tokens":14}}`,
	``,
	`data: [DONE]`,
	``,
}

// chatOllama 是一个行为像 Ollama 的 OpenAI 兼容接口的测试服务：应答 /v1/chat/completions、/v1/completions、/v1/responses、
// /v1/messages（Anthropic 的写法）、/v1/embeddings、/v1/audio/…（见 audio_test.go）和 /api/tags（列模型仍然走 Ollama 自己的接口），
// 并记下最近一次收到的请求。
// 请求里的模型名决定它怎么应答：正常模型照常回答；missing 返回 404；rejected 返回 400；html 回一个网页；
// broken-stream 流到一半就断开；error-in-stream 的流第一行就是一条错误；
// tools、single-tool、no-tools 是会用工具的模型（见 tools_test.go）。
type chatOllama struct {
	*httptest.Server
	mu   sync.Mutex
	last map[string]any
	// raw 是最近一次收到的请求体的原文。
	raw string
	// chats 是一共收到多少个对话请求。
	chats atomic.Int32
	// uploads 是转写、翻译接口收到过的上传（见 audio_test.go），最新的在后面。
	uploads []seenUpload
}

func newFakeOllama(t *testing.T) *chatOllama {
	t.Helper()
	f := &chatOllama{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":[{"model":"qwen2.5:7b","details":{"family":"qwen2"}},{"model":"llama3.2:3b","details":{"family":"llama"}}]}`))
	})
	mux.HandleFunc("/v1/embeddings", func(w http.ResponseWriter, r *http.Request) {
		req, ok := f.remember(w, r)
		if !ok {
			return
		}
		embedModelReply(w, req)
	})
	mux.HandleFunc("/v1/completions", func(w http.ResponseWriter, r *http.Request) {
		req, ok := f.remember(w, r)
		if !ok {
			return
		}
		completionModelReply(w, req)
	})
	mux.HandleFunc("/v1/responses", func(w http.ResponseWriter, r *http.Request) {
		req, ok := f.remember(w, r)
		if !ok {
			return
		}
		responseModelReply(w, req)
	})
	mux.HandleFunc("/v1/messages", func(w http.ResponseWriter, r *http.Request) {
		req, ok := f.remember(w, r)
		if !ok {
			return
		}
		messageModelReply(w, req)
	})
	mux.HandleFunc("/v1/audio/speech", func(w http.ResponseWriter, r *http.Request) {
		req, ok := f.remember(w, r)
		if !ok {
			return
		}
		speechModelReply(w, req)
	})
	for path := range map[string]bool{transcriptionsPath: true, translationsPath: true} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			f.rememberUpload(w, r)
		})
	}
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		req, ok := f.remember(w, r)
		if !ok {
			return
		}
		f.chats.Add(1)

		stream, _ := req["stream"].(bool)
		switch req["model"] {
		case "missing":
			replyError(w, http.StatusNotFound, "model 'missing' not found")
			return
		case "rejected":
			replyError(w, http.StatusBadRequest, "invalid prompt")
			return
		case "html":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!DOCTYPE html>\n<html>登录页</html>\n"))
			return
		case "broken-stream":
			w.Header().Set("Content-Type", "text/event-stream")
			// 交出开头的分片，然后没有结束标记就断了
			_, _ = w.Write([]byte(streamLines[0] + "\n" + streamLines[1] + "\n"))
			return
		case "error-in-stream":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(`data: {"error":{"message":"模型加载失败","type":"api_error","param":null,"code":null}}` + "\n"))
			return
		case "tools", "single-tool", "no-tools":
			// 会调用工具的模型（见 tools_test.go）；不适用时照常回答
			if toolModelReply(w, req, stream) {
				return
			}
		}
		if !stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(completionReply))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, line := range streamLines {
			_, _ = w.Write([]byte(line + "\n"))
		}
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

// remember 解析并记下收到的请求体，返回解析出来的内容。请求体不是 JSON 时回应 400。
func (f *chatOllama) remember(w http.ResponseWriter, r *http.Request) (map[string]any, bool) {
	body, _ := io.ReadAll(r.Body)
	var req map[string]any
	if err := json.Unmarshal(body, &req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return nil, false
	}
	f.mu.Lock()
	f.last, f.raw = req, string(body)
	f.mu.Unlock()
	return req, true
}

func (f *chatOllama) upstream() upstream.Upstream {
	return upstream.Upstream{ID: "fake", Name: "假 Ollama", Type: upstream.TypeOllama, BaseURL: f.URL}
}

// request 取上游最近一次收到的请求（解析之后的）。
func (f *chatOllama) request() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last
}

// rawRequest 取上游最近一次收到的请求体的原文。
func (f *chatOllama) rawRequest() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.raw
}

// newProxyServer 搭一个服务实例，它的上游指向 f。
func newProxyServer(t *testing.T, f *chatOllama) *Server {
	t.Helper()
	return New(testOptions(settingsWithUpstreams(t, f.upstream())))
}

// settingsWithUpstreams 搭一份带这几个上游的运行时配置（直接放进数据库，不经过管理接口）。
func settingsWithUpstreams(t *testing.T, list ...upstream.Upstream) *settings.Service {
	t.Helper()
	return newSettings(t, func(st *store.Store) {
		for _, u := range list {
			if _, err := st.InsertUpstream(u); err != nil {
				t.Fatalf("放入上游: %v", err)
			}
		}
	})
}

// postChat 发一个对话请求并返回响应。
func postChat(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, chatCompletionsPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// sseData 取出 SSE 响应里每一行 data 的内容。
func sseData(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "data: ") {
			t.Fatalf("流式响应的每一行都应该是数据行，实际 %q", line)
		}
		out = append(out, strings.TrimPrefix(line, "data: "))
	}
	return out
}

// completion 是非流式响应里需要检查的字段。
type completion struct {
	ID    string `json:"id"`
	Model string `json:"model"`
}

// replyError 按 OpenAI 的格式写一个出错的状态码。
func replyError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"message": message, "type": "api_error", "param": nil, "code": nil},
	})
}

// anthropicError 按 Anthropic 的格式写一个出错的状态码。
func anthropicError(w http.ResponseWriter, status int, typ, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type":  "error",
		"error": map[string]any{"type": typ, "message": message},
	})
}

func TestChatCompletions_NonStream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postChat(t, h, chatBody)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200；响应: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q，期望 application/json", ct)
	}
	// 上游的应答原样交回：网关不认识的字段（some_future_field）、它自己的标识（system_fingerprint）都在
	if rec.Body.String() != completionReply {
		t.Errorf("应答应原样交回:\n实际 %s\n期望 %s", rec.Body, completionReply)
	}

	// 调用方能看到请求交给了谁、被哪条规则改过
	if got := rec.Header().Get(upstreamHeader); got != "fake" {
		t.Errorf("%s = %q，期望 fake", upstreamHeader, got)
	}
	if got := rec.Header().Get(modelHeader); got != "qwen2.5:7b" {
		t.Errorf("%s = %q，期望 qwen2.5:7b", modelHeader, got)
	}
	if got := rec.Header().Get(transformHeader); got != "system-first" {
		t.Errorf("%s = %q，期望 system-first", transformHeader, got)
	}

	// 上游收到的是转换之后的请求：system 在最前面，消息本身是原样
	if got := f.rawRequest(); got != `{"messages":[{"role":"system","content":"指令"},{"role":"user","content":"你好"}],"model":"qwen2.5:7b"}` {
		t.Errorf("上游收到的请求不符合预期:\n实际 %s", got)
	}
}

// 网关不认识的参数原样带给上游：不校验、不改写，支不支持由上游说了算。
func TestChatCompletions_ForwardsOtherFields(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	body := `{"model":"qwen2.5:7b","messages":[{"role":"user","content":"hi"}],` +
		`"temperature": 0, "top_p": 0.9, "max_tokens": 100, "stop": ["。", "！"], "seed": 3, "frequency_penalty": 0.1, "presence_penalty": 0.2,` +
		`"response_format": {"type": "json_object"}, "logprobs": true, "top_logprobs": 2, "reasoning_effort": "low", "service_tier": "auto",` +
		`"some_future_param": {"x": [1, 2], "y": "<>&"}}`

	rec := postChat(t, h, body)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d；响应: %s", rec.Code, rec.Body)
	}
	// 每个字段值里面的写法和调用方给的一样；只是顶层的字段按名字排了先后，字段之间的空白不留
	want := `{"frequency_penalty":0.1,"logprobs":true,"max_tokens":100,"messages":[{"role":"user","content":"hi"}],"model":"qwen2.5:7b",` +
		`"presence_penalty":0.2,"reasoning_effort":"low","response_format":{"type": "json_object"},"seed":3,"service_tier":"auto",` +
		`"some_future_param":{"x": [1, 2], "y": "<>&"},"stop":["。", "！"],"temperature":0,"top_logprobs":2,"top_p":0.9}`
	if got := f.rawRequest(); got != want {
		t.Errorf("上游收到的请求不符合预期:\n实际 %s\n期望 %s", got, want)
	}
	// 没有规则命中时不带转换记录的响应头
	if got := rec.Header().Get(transformHeader); got != "" {
		t.Errorf("没有命中规则时不应设置 %s，实际 %q", transformHeader, got)
	}
}

// 网关不替上游把关：参数的写法不对、调用的历史对不上、带着图片，都交给上游去判断，上游怎么说就怎么回。
func TestChatCompletions_DoesNotJudgeWhatItForwards(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	bodies := []string{
		// 参数拼错了名字，或者类型不对
		`{"model":"qwen2.5:7b","messages":[{"role":"user","content":"hi"}],"temperautre":1,"temperature":"hot"}`,
		// 要求必须调用工具，或者指定调哪一个
		`{"model":"qwen2.5:7b","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"f"}}],"tool_choice":{"type":"function","function":{"name":"f"}}}`,
		// 工具结果没有对应的调用
		`{"model":"qwen2.5:7b","messages":[{"role":"user","content":"hi"},{"role":"tool","content":"结果","tool_call_id":"call_1"}]}`,
		// 带图片的消息，和模型思考的内容
		`{"model":"qwen2.5:7b","messages":[{"role":"user","content":[{"type":"text","text":"看图"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]},{"role":"assistant","content":null,"reasoning_content":"想一想","tool_calls":[{"id":"call_a","type":"function","function":{"name":"f","arguments":"{}"}}]}]}`,
	}
	for i, body := range bodies {
		rec := postChat(t, h, body)

		if rec.Code != http.StatusOK {
			t.Errorf("第 %d 个请求：应由上游判断，网关照常转发并原样交回应答，实际 %d %s", i+1, rec.Code, rec.Body)
			continue
		}
		var got, want any
		_ = json.Unmarshal([]byte(f.rawRequest()), &got)
		_ = json.Unmarshal([]byte(body), &want)
		if !sameValue(got, want) {
			t.Errorf("第 %d 个请求：上游收到的应和调用方给的一样，实际 %s", i+1, f.rawRequest())
		}
	}

	// 上游认为请求不合法：照上游说的回，说明里带上上游的原话
	rec := postChat(t, h, `{"model":"rejected","messages":[{"role":"user","content":"hi"}],"temperature":"hot"}`)
	var got chatError
	decodeJSON(t, rec, &got)
	if rec.Code != http.StatusBadRequest || !strings.Contains(got.Error.Message, "上游拒绝了请求: invalid prompt") {
		t.Errorf("上游拒绝请求时应返回 400 并说明原因，实际 %d %s", rec.Code, rec.Body)
	}
}

func TestChatCompletions_Stream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postChat(t, h, `{"model":"qwen2.5:7b","messages":[{"role":"user","content":"你好"}],"stream":true}`)

	if rec.Code != http.StatusOK || !rec.Flushed {
		t.Fatalf("状态码 = %d，已刷新 = %v；响应: %s", rec.Code, rec.Flushed, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Errorf("Content-Type = %q，期望 text/event-stream", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("Cache-Control = %q，期望 no-cache", cc)
	}
	if got := rec.Header().Get("X-Accel-Buffering"); got != "no" {
		t.Errorf("X-Accel-Buffering = %q，期望 no", got)
	}
	if f.request()["stream"] != true {
		t.Error("流式请求应要求上游也流式返回")
	}
	// 上游的流原样交回：每一行、行间的空行、结束标记都照旧
	if rec.Body.String() != strings.Join(streamLines, "\n")+"\n" {
		t.Errorf("流式应答应原样交回:\n实际 %q\n期望 %q", rec.Body.String(), strings.Join(streamLines, "\n")+"\n")
	}
}

func TestChatCompletions_BadRequests(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	tests := []struct {
		name   string
		body   string
		code   string
		param  string
		inText string
	}{
		{"不是 JSON", `{model: m}`, "invalid_json", "", "不是合法的 JSON"},
		{"请求体是空的", ``, "invalid_json", "", "不是合法的 JSON"},
		{"不是对象", `["m"]`, "invalid_json", "", "必须是一个 JSON 对象"},
		{"缺 model", `{"messages":[{"role":"user","content":"hi"}]}`, "", "model", "必须提供 model"},
		{"缺 messages", `{"model":"m"}`, "", "messages", "必须提供 messages"},
		{"消息没有 role", `{"model":"m","messages":[{"content":"hi"}]}`, "", "messages[0].role", "消息必须有 role"},
		{"content 是数字", `{"model":"m","messages":[{"role":"user","content":42}]}`, "", "messages[0].content", "content 必须是字符串"},
		{"stream 的类型不对", `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":"yes"}`, "", "stream", "类型不对"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postChat(t, h, tt.body)

			// 出错时按 OpenAI 的错误格式应答
			var got struct {
				Error struct {
					Message string  `json:"message"`
					Type    string  `json:"type"`
					Param   *string `json:"param"`
					Code    *string `json:"code"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusBadRequest {
				t.Fatalf("状态码 = %d，期望 400 的 JSON 错误；响应: %s", rec.Code, rec.Body)
			}
			if got.Error.Type != "invalid_request_error" || !strings.Contains(got.Error.Message, tt.inText) {
				t.Errorf("错误不符合预期: %s", rec.Body)
			}
			if (got.Error.Param == nil) != (tt.param == "") || (tt.param != "" && *got.Error.Param != tt.param) {
				t.Errorf("param 不符合预期: %s", rec.Body)
			}
			if tt.code == "" && got.Error.Code != nil {
				t.Errorf("没有代码时 code 应为 null: %s", rec.Body)
			}
			if tt.code != "" && (got.Error.Code == nil || *got.Error.Code != tt.code) {
				t.Errorf("code 应为 %q: %s", tt.code, rec.Body)
			}
		})
	}
	// 请求本身的问题在上游之前就拦下：没有发给上游
	if f.request() != nil {
		t.Errorf("有问题的请求不应发给上游，实际上游收到: %v", f.request())
	}
}

func TestChatCompletions_TooLarge(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := postChat(t, h, `{"model":"m","messages":[{"role":"user","content":"`+strings.Repeat("a", maxBody)+`"}]}`)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("状态码 = %d，期望 413；响应: %.120s", rec.Code, rec.Body)
	}
}

func TestChatCompletions_UpstreamErrors(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	tests := []struct {
		name   string
		model  string
		stream bool
		status int
		code   string
		inText string
	}{
		{"模型不存在", "missing", false, http.StatusNotFound, "model_not_found", "model 'missing' not found"},
		{"上游认为请求不合法", "rejected", false, http.StatusBadRequest, "", "上游拒绝了请求: invalid prompt"},
		// 状态码是 200，内容却不是一个应答：按应答格式不对处理
		{"应答不是 JSON", "html", false, http.StatusBadGateway, "upstream_bad_response", "不是一个 JSON 对象"},
		{"流式请求，上游却没有按事件流应答", "html", true, http.StatusBadGateway, "upstream_bad_response", "没有按事件流应答"},
		{"应答里是一条错误", "error-in-stream", true, http.StatusBadGateway, "upstream_error", "在应答里返回了错误: 模型加载失败"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postChat(t, h, withStream(`{"model":"`+tt.model+`","messages":[{"role":"user","content":"hi"}]`, tt.stream))

			if rec.Code != tt.status {
				t.Fatalf("状态码 = %d，期望 %d；响应: %s", rec.Code, tt.status, rec.Body)
			}
			var got struct {
				Error struct{ Message, Code string } `json:"error"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &got)
			if !strings.Contains(got.Error.Message, tt.inText) || (tt.code != "" && got.Error.Code != tt.code) {
				t.Errorf("错误不符合预期: %s", rec.Body)
			}
		})
	}
}

// withStream 在一份请求体的最后加上 stream 字段。
func withStream(body string, stream bool) string {
	return strings.TrimSuffix(body, "}") + `,"stream":` + strconv.FormatBool(stream) + `}`
}

func TestChatCompletions_UpstreamUnreachable(t *testing.T) {
	f := newFakeOllama(t)
	s := newProxyServer(t, f)
	f.Close()

	rec := postChat(t, s.Handler(), chatBody)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("状态码 = %d，期望 502；响应: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"code":"upstream_unreachable"`) {
		t.Errorf("错误码不符合预期: %s", rec.Body)
	}
}

// 上游在流开始之前就出错：调用方拿到的应该是一个带正常状态码的 JSON 错误，而不是一个流。
func TestChatCompletions_StreamErrorBeforeStart(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := postChat(t, h, `{"model":"missing","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("状态码 = %d，期望 404；响应: %s", rec.Code, rec.Body)
	}
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") || rec.Flushed {
		t.Errorf("流不应开始: Content-Type=%q flushed=%v", rec.Header().Get("Content-Type"), rec.Flushed)
	}
}

// 上游的流第一行就是一条错误：什么都没交出去，调用方拿到的同样是一个带正常状态码的 JSON 错误。
func TestChatCompletions_StreamErrorOnFirstLine(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := postChat(t, h, `{"model":"error-in-stream","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"upstream_error"`) ||
		!strings.Contains(rec.Body.String(), "模型加载失败") {
		t.Errorf("应返回 502 upstream_error 并带上上游的说明，实际 %d %s", rec.Code, rec.Body)
	}
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") || rec.Flushed {
		t.Errorf("流不应开始: Content-Type=%q flushed=%v", rec.Header().Get("Content-Type"), rec.Flushed)
	}
}

// 上游的流中途断了：已经发出去的文本收不回来，只能在流里告诉调用方出错了。
func TestChatCompletions_StreamBreaks(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := postChat(t, h, `{"model":"broken-stream","messages":[{"role":"user","content":"hi"}],"stream":true}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200（流已经开始）；响应: %s", rec.Code, rec.Body)
	}
	got := sseData(t, rec)
	last := got[len(got)-1]
	if !strings.Contains(last, `"error":{`) || !strings.Contains(last, "断了") || last == "[DONE]" {
		t.Errorf("最后一条应是错误而不是结束标记，实际: %s", last)
	}
	if !strings.HasPrefix(rec.Body.String(), streamLines[0]+"\n") {
		t.Errorf("断掉之前交出去的内容应原样到达调用方，实际: %q", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "[DONE]") {
		t.Error("出错的流不应写结束标记")
	}
}

// 模型名是路由名时，应答里的模型名换回调用方请求的名字：非流式和流式（每一行分片）都换，其余的一个字节都不动。
func TestChatCompletions_RouteAlias(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	added := postJSON(t, h, routesPath, `{"name":"chat","targets":[{"upstream":"fake","model":"qwen2.5:7b","weight":1}]}`, nil)
	if added.Code != http.StatusOK {
		t.Fatalf("添加路由: %d %s", added.Code, added.Body)
	}
	messages := `"messages":[{"role":"user","content":"hi"}]`

	t.Run("非流式", func(t *testing.T) {
		rec := postChat(t, h, `{"model":"chat",`+messages+`}`)

		want := strings.Replace(completionReply, `"model":"qwen2.5:7b"`, `"model":"chat"`, 1)
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("只有模型名应换回路由名，实际 %d:\n实际 %s\n期望 %s", rec.Code, rec.Body, want)
		}
		if got := rec.Header().Get(modelHeader); got != "qwen2.5:7b" {
			t.Errorf("%s = %q，期望 qwen2.5:7b（上游那边的名字）", modelHeader, got)
		}
	})
	t.Run("流式", func(t *testing.T) {
		rec := postChat(t, h, `{"model":"chat","stream":true,`+messages+`}`)

		var want []string
		for _, line := range streamLines {
			want = append(want, strings.Replace(line, `"model":"qwen2.5:7b"`, `"model":"chat"`, 1))
		}
		if rec.Code != http.StatusOK || rec.Body.String() != strings.Join(want, "\n")+"\n" {
			t.Errorf("每一行分片里的模型名都应换回路由名，实际 %d:\n实际 %q\n期望 %q", rec.Code, rec.Body.String(), strings.Join(want, "\n")+"\n")
		}
	})
}

func TestChatCompletions_NoUpstream(t *testing.T) {
	s := New(Options{Config: config.Default(), Logger: newDiscardLogger(), Web: testWeb})

	rec := postChat(t, s.Handler(), chatBody)

	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"no_upstream"`) {
		t.Errorf("没有上游时应返回 503 no_upstream，实际 %d %s", rec.Code, rec.Body)
	}
}

// 数据面的接口不走控制台的登录：调用方用的是另一套鉴权。
func TestChatCompletions_NotBehindConsoleLogin(t *testing.T) {
	f := newFakeOllama(t)
	sv := newSettings(t, func(st *store.Store) {
		if _, err := st.InsertUpstream(f.upstream()); err != nil {
			t.Fatalf("放入上游: %v", err)
		}
		if _, err := st.InsertUser(auth.User{Username: "alice", PasswordHash: testHash(t, "secret-密码")}); err != nil {
			t.Fatalf("放入账号: %v", err)
		}
	})
	h := New(testOptions(sv)).Handler()

	if rec := postChat(t, h, chatBody); rec.Code != http.StatusOK {
		t.Errorf("没有登录也应能调用对话接口，实际 %d %s", rec.Code, rec.Body)
	}
	if rec := get(t, h, modelsPath); rec.Code != http.StatusOK {
		t.Errorf("没有登录也应能读取模型列表，实际 %d %s", rec.Code, rec.Body)
	}
}

func TestModels(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := get(t, h, modelsPath)

	var got struct {
		Object string `json:"object"`
		Data   []struct {
			ID      string `json:"id"`
			Object  string `json:"object"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d；响应: %s（%v）", rec.Code, rec.Body, err)
	}
	if got.Object != "list" || len(got.Data) != 2 {
		t.Fatalf("不符合预期: %s", rec.Body)
	}
	want := []string{"qwen2.5:7b", "llama3.2:3b"}
	for i, id := range want {
		if got.Data[i].ID != id || got.Data[i].Object != "model" || got.Data[i].OwnedBy != "fake" {
			t.Errorf("第 %d 项 = %+v，期望 %s / model / fake", i+1, got.Data[i], id)
		}
	}
}

func TestModels_Empty(t *testing.T) {
	s := New(Options{Config: config.Default(), Logger: newDiscardLogger(), Web: testWeb})

	rec := get(t, s.Handler(), modelsPath)

	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"object":"list","data":[]}` {
		t.Errorf("没有上游时应返回空列表，实际 %d %s", rec.Code, rec.Body)
	}
}

func TestV1_NotFound(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := get(t, h, "/v1/chat/completions")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"error":{`) {
		t.Errorf("GET 对话接口应回 OpenAI 格式的 404，实际 %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/nope", strings.NewReader("{}"))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusNotFound || !strings.Contains(rr.Body.String(), "接口不存在: POST /v1/nope") {
		t.Errorf("没登记的接口应回 OpenAI 格式的 404，实际 %d %s", rr.Code, rr.Body)
	}
}
