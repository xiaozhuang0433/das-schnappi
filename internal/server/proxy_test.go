package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/config"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/openai"
	"github.com/xiaozhuang0433/das-schnappi/internal/settings"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// chatBody 是一份普通的对话请求：system 消息故意放在靠后的位置，让转换规则有的可做。
const chatBody = `{"model":"qwen2.5:7b","messages":[{"role":"user","content":"你好"},{"role":"system","content":"指令"}]}`

// chatOllama 是一个行为像 Ollama 的测试服务：应答 /api/chat、/api/embed 和 /api/tags，并记下最近一次收到的对话或向量请求。
// 请求里的模型名决定它怎么应答：正常模型照常回答；missing 返回 404；rejected 返回 400；
// broken-stream 流到一半就断开；tools、single-tool、no-tools 是会用工具的模型（见 toolModelReply）。
type chatOllama struct {
	*httptest.Server
	mu   sync.Mutex
	last map[string]any
	// chats 是一共收到多少个对话请求。
	chats atomic.Int32
}

// streamReply 是 chatOllama 的流式应答（逐行 JSON，格式取自 Ollama 官方文档的示例）。
var streamReply = []string{
	`{"model":"qwen2.5:7b","created_at":"2026-12-24T09:00:00.000000001+08:00","message":{"role":"assistant","content":"你好"},"done":false}`,
	`{"model":"qwen2.5:7b","created_at":"2026-12-24T09:00:00.100000001+08:00","message":{"role":"assistant","content":"！"},"done":false}`,
	`{"model":"qwen2.5:7b","created_at":"2026-12-24T09:00:00.200000001+08:00","message":{"role":"assistant","content":""},"done_reason":"stop","done":true,"prompt_eval_count":8,"eval_count":6}`,
}

func newFakeOllama(t *testing.T) *chatOllama {
	t.Helper()
	f := &chatOllama{}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":[{"model":"qwen2.5:7b","details":{"family":"qwen2"}},{"model":"llama3.2:3b","details":{"family":"llama"}}]}`))
	})
	mux.HandleFunc("/api/embed", func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.last = req
		f.mu.Unlock()
		embedModelReply(w, req)
	})
	mux.HandleFunc("/api/chat", func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		f.last = req
		f.mu.Unlock()
		f.chats.Add(1)

		stream, _ := req["stream"].(bool)
		switch req["model"] {
		case "missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"model 'missing' not found"}`))
			return
		case "rejected":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid prompt"}`))
			return
		case "broken-stream":
			_, _ = w.Write([]byte(streamReply[0] + "\n"))
			return
		case "tools", "single-tool", "no-tools":
			// 会调用工具的模型（见 tools_test.go）；不适用时照常回答
			if toolModelReply(w, req, stream) {
				return
			}
		}
		if !stream {
			_, _ = w.Write([]byte(`{"model":"qwen2.5:7b","created_at":"2026-12-24T09:00:00+08:00","message":{"role":"assistant","content":"你好！很高兴见到你。"},"done":true,"prompt_eval_count":8,"eval_count":12,"eval_duration":1000}`))
			return
		}
		for _, line := range streamReply {
			_, _ = w.Write([]byte(line + "\n"))
		}
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func (f *chatOllama) upstream() upstream.Upstream {
	return upstream.Upstream{ID: "fake", Name: "假 Ollama", Type: upstream.TypeOllama, BaseURL: f.URL}
}

// request 取上游最近一次收到的对话请求。
func (f *chatOllama) request() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last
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
	ID                string `json:"id"`
	Object            string `json:"object"`
	Created           int64  `json:"created"`
	Model             string `json:"model"`
	SystemFingerprint string `json:"system_fingerprint"`
	Choices           []struct {
		Message struct {
			Role    string  `json:"role"`
			Content string  `json:"content"`
			Refusal *string `json:"refusal"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage llm.Usage `json:"usage"`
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
	var got completion
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("响应不是合法 JSON: %v", err)
	}

	if !strings.HasPrefix(got.ID, "chatcmpl-") || got.Object != openai.ObjectCompletion || got.Created == 0 ||
		got.Model != "qwen2.5:7b" || got.SystemFingerprint != "fp_ollama" {
		t.Errorf("响应的公共字段不符合预期: id=%q object=%q created=%d model=%q fingerprint=%q",
			got.ID, got.Object, got.Created, got.Model, got.SystemFingerprint)
	}
	if len(got.Choices) != 1 {
		t.Fatalf("应只有一个候选结果，实际 %d 个: %s", len(got.Choices), rec.Body)
	}
	choice := got.Choices[0]
	if choice.Message.Role != "assistant" || choice.Message.Content != "你好！很高兴见到你。" ||
		choice.FinishReason != "stop" || choice.Message.Refusal != nil {
		t.Errorf("候选结果不符合预期: %+v", choice)
	}
	if want := (llm.Usage{PromptTokens: 8, CompletionTokens: 12, TotalTokens: 20}); got.Usage != want {
		t.Errorf("usage = %+v，期望 %+v", got.Usage, want)
	}

	// 调用方能看到请求交给了谁、被哪条规则改过
	if got := rec.Header().Get(upstreamHeader); got != "fake" {
		t.Errorf("%s = %q，期望 fake", upstreamHeader, got)
	}
	if got := rec.Header().Get(transformHeader); got != "system-first" {
		t.Errorf("%s = %q，期望 system-first", transformHeader, got)
	}

	// 上游收到的是转换之后的请求：system 在最前面
	req := f.request()
	if req["model"] != "qwen2.5:7b" || req["stream"] != false {
		t.Errorf("上游收到的模型名或流式标记不对: %v", req)
	}
	messages, _ := req["messages"].([]any)
	if len(messages) != 2 {
		t.Fatalf("上游应收到 2 条消息，实际 %v", req["messages"])
	}
	first, _ := messages[0].(map[string]any)
	if first["role"] != "system" || first["content"] != "指令" {
		t.Errorf("上游收到的第一条应是 system 消息，实际 %v", messages)
	}
}

func TestChatCompletions_ParametersForwarded(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	body := `{"model":"qwen2.5:7b","messages":[{"role":"user","content":"hi"}],"temperature":0,"top_p":0.9,` +
		`"max_tokens":100,"stop":["。","！"],"seed":3,"frequency_penalty":0.1,"presence_penalty":0.2,"response_format":{"type":"json_object"}}`

	rec := postChat(t, h, body)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d；响应: %s", rec.Code, rec.Body)
	}
	options, _ := f.request()["options"].(map[string]any)
	want := map[string]any{
		"temperature": float64(0), "top_p": 0.9, "num_predict": float64(100), "stop": []any{"。", "！"},
		"seed": float64(3), "frequency_penalty": 0.1, "presence_penalty": 0.2,
	}
	for key, value := range want {
		if !reflect.DeepEqual(options[key], value) {
			t.Errorf("上游收到的 %s = %v，期望 %v（全部: %v）", key, options[key], value, options)
		}
	}
	if len(options) != len(want) {
		t.Errorf("上游不应收到没有设置的参数: %v", options)
	}
	if got := f.request()["format"]; got != "json" {
		t.Errorf("json_object 输出格式应转成上游的 format=json，实际 %v", got)
	}
	// 没有规则命中时不带转换记录的响应头
	if got := rec.Header().Get(transformHeader); got != "" {
		t.Errorf("没有命中规则时不应设置 %s，实际 %q", transformHeader, got)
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
	if f.request()["stream"] != true {
		t.Error("流式请求应要求上游也流式返回")
	}

	got := sseData(t, rec)
	if len(got) != 5 {
		t.Fatalf("流里应有 5 条数据，实际 %d 条:\n%s", len(got), rec.Body)
	}
	if !strings.Contains(got[0], `"delta":{"role":"assistant","content":"","refusal":null}`) {
		t.Errorf("第一条应带着角色: %s", got[0])
	}
	for i, text := range []string{"你好", "！"} {
		if !strings.Contains(got[i+1], `"content":"`+text+`"`) || strings.Contains(got[i+1], `"role"`) {
			t.Errorf("第 %d 条应是只带文本 %q 的分片: %s", i+2, text, got[i+1])
		}
	}
	if !strings.Contains(got[3], `"finish_reason":"stop"`) {
		t.Errorf("倒数第二条应带结束原因: %s", got[3])
	}
	for _, line := range got[:4] {
		if !strings.Contains(line, `"object":"chat.completion.chunk"`) {
			t.Errorf("每条分片都应标明类型: %s", line)
		}
	}
	if got[4] != "[DONE]" {
		t.Errorf("最后一条应是结束标记，实际 %q", got[4])
	}
}

func TestChatCompletions_StreamWithUsage(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postChat(t, h, `{"model":"qwen2.5:7b","messages":[{"role":"user","content":"你好"}],"stream":true,"stream_options":{"include_usage":true}}`)

	got := sseData(t, rec)
	if len(got) != 6 {
		t.Fatalf("流里应有 6 条数据（含用量），实际 %d 条", len(got))
	}
	if !strings.Contains(got[4], `"choices":[]`) || !strings.Contains(got[4], `"usage":{"prompt_tokens":8,"completion_tokens":6,"total_tokens":14}`) {
		t.Errorf("结束之前应有一条只带用量的分片: %s", got[4])
	}
}

func TestChatCompletions_BadRequests(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()
	tests := []struct {
		name   string
		body   string
		code   string
		param  string
		inText string
	}{
		{"不是 JSON", `{model: m}`, "invalid_json", "", "不是合法的 JSON"},
		{"请求体是空的", ``, "invalid_json", "", "不是合法的 JSON"},
		{"缺 model", `{"messages":[{"role":"user","content":"hi"}]}`, "", "model", "必须提供 model"},
		{"参数拼错", `{"model":"m","messages":[{"role":"user","content":"hi"}],"temperautre":1}`, "", "temperautre", "无法识别的参数"},
		{"要求必须调用工具", `{"model":"m","messages":[{"role":"user","content":"hi"}],"tool_choice":"required"}`, "unsupported", "tool_choice", "暂不支持 tool_choice 为 required"},
		{"工具结果没有对应的调用", `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"tool","content":"结果","tool_call_id":"call_1"}]}`, "", "messages[1]", "必须紧跟在带 tool_calls 的 assistant 消息后面"},
		{"带图片", `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`, "unsupported", "messages[0].content", "暂不支持 image_url"},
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
}

func TestChatCompletions_TooLarge(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := postChat(t, h, `{"model":"m","messages":[{"role":"user","content":"`+strings.Repeat("a", maxChatBody)+`"}]}`)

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
		status int
		code   string
		inText string
	}{
		{"模型不存在", "missing", http.StatusNotFound, "model_not_found", "model 'missing' not found"},
		{"上游认为请求不合法", "rejected", http.StatusBadRequest, "", "invalid prompt"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postChat(t, h, `{"model":"`+tt.model+`","messages":[{"role":"user","content":"hi"}]}`)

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
	if strings.Contains(rec.Body.String(), "[DONE]") {
		t.Error("出错的流不应写结束标记")
	}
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
