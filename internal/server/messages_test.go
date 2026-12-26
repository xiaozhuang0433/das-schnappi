package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/config"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
)

// messageObject 是假上游的 Anthropic 写法的非流式应答。带着一个网关不认识的字段 some_future_field。
const messageObject = `{"id":"msg-fake","type":"message","role":"assistant","model":"qwen2.5:7b","content":[{"type":"text","text":"你好！很高兴见到你。"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":8,"output_tokens":12},"some_future_field":{"x": 1}}`

// messageStreamLines 是假上游的 Anthropic 写法的流式应答，每一项是流里的一行：
// 每个事件是 event: 一行、data: 一行、空一行；没有结束标记，以 message_stop 收尾。模型名只在 message_start 事件的 message 对象里。
var messageStreamLines = []string{
	"event: message_start\n",
	`data: {"type":"message_start","message":{"id":"msg-fake","type":"message","role":"assistant","model":"qwen2.5:7b","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":8,"output_tokens":1}}}` + "\n",
	"\n",
	"event: content_block_start\n",
	`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n",
	"\n",
	"event: content_block_delta\n",
	`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"你好"}}` + "\n",
	"\n",
	"event: content_block_stop\n",
	`data: {"type":"content_block_stop","index":0}` + "\n",
	"\n",
	"event: message_delta\n",
	`data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":2}}` + "\n",
	"\n",
	"event: message_stop\n",
	`data: {"type":"message_stop"}` + "\n",
	"\n",
}

// messageErrorEvent 是 Anthropic 写法的一个错误事件，接在流的中途。
const messageErrorEvent = "event: error\ndata: " +
	`{"type":"error","error":{"type":"api_error","message":"context canceled"}}` + "\n\n"

// messageModelReply 是假上游的 /v1/messages（Anthropic 的写法）。按模型名区分：
//   - missing：不存在（404）；rejected：返回 400；html：回一个网页；garbage：回一段不是 JSON 的文字；
//     error-object：状态码 200，应答体却是一条错误
//   - 流式：broken-stream 输出过内容之后没有 message_stop 就断了；cut-stream 输出过内容之后连接突然断开；
//     error-event 的第一个事件就是一条错误；error-mid 输出过一个事件之后是一个错误事件
//
// 其余的模型照常回答。max_tokens 是 Anthropic 要求必填的，缺了回 400（Ollama 也这么把关）。
func messageModelReply(w http.ResponseWriter, req map[string]any) {
	if req["max_tokens"] == nil {
		anthropicError(w, http.StatusBadRequest, "invalid_request_error", "max_tokens is required and must be positive")
		return
	}
	stream, _ := req["stream"].(bool)
	switch req["model"] {
	case "missing":
		anthropicError(w, http.StatusNotFound, "not_found_error", "model 'missing' not found")
		return
	case "rejected":
		anthropicError(w, http.StatusBadRequest, "invalid_request_error", "max_tokens: Input should be greater than 0")
		return
	case "html":
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!DOCTYPE html>\n<html>登录页</html>\n"))
		return
	case "garbage":
		_, _ = w.Write([]byte("这不是 JSON"))
		return
	case "error-object":
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"模型加载失败"}}`))
		return
	}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(messageObject))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	first := strings.Join(messageStreamLines[:3], "")
	switch req["model"] {
	case "broken-stream":
		// 输出过一段文字，然后没有 message_stop 就断了
		_, _ = w.Write([]byte(strings.Join(messageStreamLines[:9], "")))
		return
	case "cut-stream":
		_, _ = w.Write([]byte(first))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	case "error-event":
		_, _ = w.Write([]byte(messageErrorEvent))
		return
	case "error-mid":
		_, _ = w.Write([]byte(first + messageErrorEvent))
		return
	}
	_, _ = w.Write([]byte(strings.Join(messageStreamLines, "")))
}

// messageBody 是一份普通的 Anthropic 写法的对话请求。
const messageBody = `{"model":"qwen2.5:7b","max_tokens":64,"messages":[{"role":"user","content":"你好"}]}`

// postMessages 发一个 Anthropic 写法的对话请求并返回响应。
func postMessages(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, messagesPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// anthropicErrorBody 是 Anthropic 写法的错误体（带状态码的错误响应，和流里 error 事件的数据是同一个样子）。
type anthropicErrorBody struct {
	Type  string `json:"type"`
	Error struct {
		Type    string  `json:"type"`
		Message string  `json:"message"`
		Code    *string `json:"code"`
		Param   *string `json:"param"`
	} `json:"error"`
}

// decodeAnthropicError 解析一个 Anthropic 写法的错误体，并检查它的外层：type 是 error，里面没有 OpenAI 写法才有的 code、param。
func decodeAnthropicError(t *testing.T, rec *httptest.ResponseRecorder) anthropicErrorBody {
	t.Helper()
	var got anthropicErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("错误体不是合法的 JSON: %v；响应: %s", err, rec.Body)
	}
	if got.Type != "error" || got.Error.Type == "" || got.Error.Message == "" {
		t.Errorf("错误体不符合 Anthropic 的写法: %s", rec.Body)
	}
	if got.Error.Code != nil || got.Error.Param != nil {
		t.Errorf("Anthropic 的错误里不应有 code、param: %s", rec.Body)
	}
	return got
}

// lastMessageError 取出流里最后一个事件的数据（一个 error 事件），按 Anthropic 的错误体解析。
func lastMessageError(t *testing.T, rec *httptest.ResponseRecorder) anthropicErrorBody {
	t.Helper()
	var data string
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if payload, ok := strings.CutPrefix(line, "data: "); ok {
			data = payload
		}
	}
	var got anthropicErrorBody
	if err := json.Unmarshal([]byte(data), &got); err != nil {
		t.Fatalf("最后一个事件的数据不是 JSON: %v（%q）", err, data)
	}
	if got.Type != "error" || got.Error.Code != nil {
		t.Errorf("最后应是一个 Anthropic 写法的 error 事件，实际: %s", data)
	}
	return got
}

func TestMessages_NonStream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postMessages(t, h, `{"model":"qwen2.5:7b","max_tokens":64,"system":"请简短回答","messages": [{"role": "user", "content": "你好"}]}`)

	if rec.Code != http.StatusOK || rec.Body.String() != messageObject {
		t.Fatalf("状态码 = %d，应答应和上游的原样应答相同\n实际 %s\n期望 %s", rec.Code, rec.Body, messageObject)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	for header, want := range map[string]string{
		upstreamHeader:  "fake",
		modelHeader:     "qwen2.5:7b",
		transformHeader: "",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q，期望 %q", header, got, want)
		}
	}
	// 请求原样带到上游（顶层的字段按名字排了先后，字段之间的空白不留）
	if got := f.rawRequest(); got != `{"max_tokens":64,"messages":[{"role": "user", "content": "你好"}],"model":"qwen2.5:7b","system":"请简短回答"}` {
		t.Errorf("上游收到的请求不符合预期: %s", got)
	}
}

// system、tools、工具的调用和结果、思考的开关、带图片的内容块、网关不认识的参数：一概原样带到上游，messages 不做结构转换。
func TestMessages_ForwardsWhatItDoesNotInterpret(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	body := `{"model":"qwen2.5:7b","max_tokens": 1024,"system": [{"type":"text","text":"靠后的指令","cache_control": {"type": "ephemeral"}}],` +
		`"messages":[{"role":"user","content":[{"type":"text","text":"看图"},` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA=="}},{"type":"text","text":"<>&\""}]},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"get_weather","input":{"city": "巴黎"}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"11 度","is_error":false}]}],` +
		`"tools":[{"name":"get_weather","description":"查天气","input_schema":{"type":"object"}}],"tool_choice": {"type": "auto"},` +
		`"thinking": {"type": "enabled", "budget_tokens": 512},"temperature": 0,"metadata": {"user_id": "u1"},"some_future_param": {"x": [1, 2]}}`

	rec := postMessages(t, h, body)

	if rec.Code != http.StatusOK || rec.Body.String() != messageObject {
		t.Fatalf("状态码 = %d；响应: %s", rec.Code, rec.Body)
	}
	// 只有顶层的字段排了先后；每个字段的值里面的写法和调用方给的一样
	var want any
	_ = json.Unmarshal([]byte(body), &want)
	if got := parseJSON(t, f.rawRequest()); !sameValue(got, want) {
		t.Errorf("上游收到的请求应和调用方给的是同一个值\n实际 %s\n期望 %s", f.rawRequest(), body)
	}
	// 不经路由、也不过转换规则：不带这两个响应头
	for _, header := range []string{transformHeader} {
		if got := rec.Header().Get(header); got != "" {
			t.Errorf("不应设置 %s，实际 %q", header, got)
		}
	}
}

func TestMessages_Stream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postMessages(t, h, `{"model":"qwen2.5:7b","max_tokens":64,"messages":[{"role":"user","content":"你好"}],"stream":true}`)

	want := strings.Join(messageStreamLines, "")
	if rec.Code != http.StatusOK || !rec.Flushed || rec.Body.String() != want {
		t.Fatalf("流应和上游的流逐字节相同\n实际 %q\n期望 %q", rec.Body.String(), want)
	}
	for header, want := range map[string]string{
		"Content-Type":      "text/event-stream; charset=utf-8",
		"Cache-Control":     "no-cache",
		"X-Accel-Buffering": "no",
		upstreamHeader:      "fake",
		modelHeader:         "qwen2.5:7b",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q，期望 %q", header, got, want)
		}
	}
	if got := events(rec); strings.Join(got, " ") != "message_start content_block_start content_block_delta content_block_stop message_delta message_stop" {
		t.Errorf("事件的先后 = %v", got)
	}
	if got := f.request()["stream"]; got != true {
		t.Errorf("上游收到的 stream = %v，期望 true", got)
	}
}

// 模型名是路由名时换回路由名：非流式在顶层；流式只在 message_start 事件的 message 对象里，别的行一个字节都不动。
func TestMessages_RouteAlias(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	added := postJSON(t, h, routesPath, `{"name":"chat","targets":[{"upstream":"fake","model":"qwen2.5:7b","weight":1}]}`, nil)
	if added.Code != http.StatusOK {
		t.Fatalf("添加路由: %d %s", added.Code, added.Body)
	}

	t.Run("非流式", func(t *testing.T) {
		rec := postMessages(t, h, `{"model":"chat","max_tokens":64,"messages":[{"role":"user","content":"你好"}]}`)

		want := strings.Replace(messageObject, `"model":"qwen2.5:7b"`, `"model":"chat"`, 1)
		if rec.Code != http.StatusOK || rec.Body.String() != want {
			t.Errorf("只有模型名应换回路由名，实际 %d:\n实际 %s\n期望 %s", rec.Code, rec.Body, want)
		}
		if got := rec.Header().Get(modelHeader); got != "qwen2.5:7b" {
			t.Errorf("%s = %q，期望 qwen2.5:7b（上游那边的名字）", modelHeader, got)
		}
		if got := f.request()["model"]; got != "qwen2.5:7b" {
			t.Errorf("上游那边的模型名 = %v，期望 qwen2.5:7b", got)
		}
	})
	t.Run("流式", func(t *testing.T) {
		rec := postMessages(t, h, `{"model":"chat","max_tokens":64,"messages":[{"role":"user","content":"你好"}],"stream":true}`)

		// 只有第 2 行（message_start 的数据行）里换
		var expected []string
		for i, line := range messageStreamLines {
			if i == 1 {
				line = strings.Replace(line, `"model":"qwen2.5:7b"`, `"model":"chat"`, 1)
			}
			expected = append(expected, line)
		}
		if rec.Code != http.StatusOK || rec.Body.String() != strings.Join(expected, "") {
			t.Errorf("实际 %d:\n实际 %q\n期望 %q", rec.Code, rec.Body.String(), strings.Join(expected, ""))
		}
		if strings.Count(rec.Body.String(), `"model":"chat"`) != 1 || strings.Contains(rec.Body.String(), "qwen2.5:7b") {
			t.Errorf("应只在 message_start 事件里换模型名，实际 %q", rec.Body.String())
		}
	})
}

func TestMessages_UpstreamErrors(t *testing.T) {
	f := newFakeOllama(t)
	s := newProxyServer(t, f)
	h := s.Handler()
	maxTokens := `"max_tokens":64`
	tests := []struct {
		name   string
		body   string
		status int
		typ    string
		inText string
	}{
		{"模型不存在", `{"model":"missing",` + maxTokens + `,"messages":[]}`, http.StatusNotFound, "not_found_error", "model 'missing' not found"},
		{"上游拒绝了请求", `{"model":"rejected",` + maxTokens + `,"messages":[]}`, http.StatusBadRequest, "invalid_request_error", "上游拒绝了请求: max_tokens: Input should be greater than 0"},
		// 缺 max_tokens 是 Anthropic 要求必填的：网关不替上游把关，照转，上游怎么说就怎么回
		{"缺 max_tokens 由上游报错", `{"model":"qwen2.5:7b","messages":[]}`, http.StatusBadRequest, "invalid_request_error", "max_tokens is required and must be positive"},
		{"上游回的不是 JSON", `{"model":"garbage",` + maxTokens + `,"messages":[]}`, http.StatusBadGateway, "api_error", "不是一个 JSON 对象"},
		{"状态码 200、应答却是一条错误", `{"model":"error-object",` + maxTokens + `,"messages":[]}`, http.StatusBadGateway, "api_error", "模型加载失败"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postMessages(t, h, tt.body)

			got := decodeAnthropicError(t, rec)
			if rec.Code != tt.status || got.Error.Type != tt.typ || !strings.Contains(got.Error.Message, tt.inText) {
				t.Errorf("状态码 = %d，期望 %d；响应: %s", rec.Code, tt.status, rec.Body)
			}
			if upstream := rec.Header().Get(upstreamHeader); upstream != "fake" {
				t.Errorf("%s = %q，期望 fake", upstreamHeader, upstream)
			}
		})
	}

	f.Close()
	rec := postMessages(t, s.Handler(), messageBody)
	if got := decodeAnthropicError(t, rec); rec.Code != http.StatusBadGateway || got.Error.Type != "api_error" || !strings.Contains(got.Error.Message, "连不上上游") {
		t.Errorf("连不上上游：状态码 = %d，期望 502 api_error；响应: %s", rec.Code, rec.Body)
	}
}

// 流式请求里上游出错的几种情况。开工之前就出错的（包括第一个事件就是一条错误），调用方拿到带正常状态码的 JSON 错误，不是一个流；
// 流到一半出错的，网关在流里写一个 error 事件，上游报错的那个事件不交出去。
func TestMessages_StreamErrors(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()
	const base = `{"model":"%s","max_tokens":64,"messages":[],"stream":true}`
	said := strings.Join(messageStreamLines[:3], "")

	for _, tt := range []struct {
		model  string
		status int
		typ    string
	}{
		{"missing", http.StatusNotFound, "not_found_error"},
		{"html", http.StatusBadGateway, "api_error"},
		{"error-event", http.StatusBadGateway, "api_error"},
	} {
		rec := postMessages(t, h, strings.Replace(base, "%s", tt.model, 1))

		got := decodeAnthropicError(t, rec)
		if rec.Code != tt.status || got.Error.Type != tt.typ {
			t.Errorf("%s：状态码 = %d，期望 %d %s；响应: %s", tt.model, rec.Code, tt.status, tt.typ, rec.Body)
		}
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") || rec.Flushed {
			t.Errorf("%s：流不应开始: Content-Type=%q flushed=%v", tt.model, rec.Header().Get("Content-Type"), rec.Flushed)
		}
	}
	// 第一个事件就是错误时，说明里带着上游的原话
	rec := postMessages(t, h, strings.Replace(base, "%s", "error-event", 1))
	if got := decodeAnthropicError(t, rec); !strings.Contains(got.Error.Message, "context canceled") {
		t.Errorf("说明里应带上上游的原话，实际: %s", rec.Body)
	}

	// 输出过一个事件之后，是一个错误事件
	rec = postMessages(t, h, strings.Replace(base, "%s", "error-mid", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200（流已经开始）；响应: %s", rec.Code, rec.Body)
	}
	if !strings.HasPrefix(rec.Body.String(), said) {
		t.Errorf("出错之前交出去的内容应原样到达调用方，实际: %q", rec.Body.String())
	}
	if got := events(rec); strings.Join(got, " ") != "message_start error" {
		t.Errorf("事件的先后 = %v（上游报错的那个事件不应交出去，最后应是网关的错误事件）", got)
	}
	if last := lastMessageError(t, rec); last.Error.Type != "api_error" || !strings.Contains(last.Error.Message, "context canceled") {
		t.Errorf("最后应是一个带上游说明的 error 事件，实际: %+v", last)
	}
	if strings.Contains(rec.Body.String(), "message_stop") {
		t.Errorf("出错的流不应有收尾事件，实际: %q", rec.Body.String())
	}

	// 输出过内容之后、没有 message_stop 就断了
	rec = postMessages(t, h, strings.Replace(base, "%s", "broken-stream", 1))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), strings.Join(messageStreamLines[:9], "")) {
		t.Fatalf("状态码 = %d，响应: %q", rec.Code, rec.Body.String())
	}
	if last := lastMessageError(t, rec); last.Error.Type != "api_error" || !strings.Contains(last.Error.Message, "没有 message_stop") {
		t.Errorf("最后应是一条说明流断了的错误，实际: %+v", last)
	}

	// 输出过内容之后、连接突然断开
	rec = postMessages(t, h, strings.Replace(base, "%s", "cut-stream", 1))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), said) {
		t.Fatalf("状态码 = %d，响应: %q", rec.Code, rec.Body.String())
	}
	if last := lastMessageError(t, rec); last.Error.Type != "api_error" || !strings.Contains(last.Error.Message, "EOF") {
		t.Errorf("最后应是一条说明连接断开的错误，实际: %+v", last)
	}
}

func TestMessages_NoUpstream(t *testing.T) {
	s := New(Options{Config: config.Default(), Logger: newDiscardLogger(), Web: testWeb})

	rec := postMessages(t, s.Handler(), messageBody)

	if got := decodeAnthropicError(t, rec); rec.Code != http.StatusServiceUnavailable || got.Error.Type != "api_error" {
		t.Errorf("没有上游时应返回 503 api_error，实际 %d %s", rec.Code, rec.Body)
	}
}

func TestMessages_BadRequests(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	tests := []struct {
		name   string
		body   string
		inText string
	}{
		{"不是 JSON", `{model: m}`, "不是合法的 JSON"},
		{"请求体是数组", `["m"]`, "必须是一个 JSON 对象"},
		{"缺 model", `{"max_tokens":32,"messages":[]}`, "必须提供 model"},
		{"缺 messages", `{"model":"qwen2.5:7b","max_tokens":32}`, "必须提供 messages"},
		{"messages 是 null", `{"model":"qwen2.5:7b","max_tokens":32,"messages":null}`, "必须提供 messages"},
		{"stream 的类型不对", `{"model":"qwen2.5:7b","max_tokens":32,"messages":[],"stream":"yes"}`, "类型不对"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postMessages(t, h, tt.body)

			got := decodeAnthropicError(t, rec)
			if rec.Code != http.StatusBadRequest || got.Error.Type != "invalid_request_error" || !strings.Contains(got.Error.Message, tt.inText) {
				t.Errorf("状态码 = %d，期望 400 invalid_request_error；响应: %s", rec.Code, rec.Body)
			}
		})
	}
	if f.request() != nil {
		t.Errorf("有问题的请求不应发给上游，实际上游收到: %v", f.request())
	}
}

// 请求体的上限和对话接口一样是 32 MB：16 MB 的消息通过，33 MB 被拒（request_too_large）。
func TestMessages_TooLarge(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postMessages(t, h, `{"model":"qwen2.5:7b","max_tokens":64,"messages":[{"role":"user","content":"`+strings.Repeat("a", 16<<20)+`"}]}`)
	if rec.Code != http.StatusOK || rec.Body.String() != messageObject {
		t.Errorf("16 MB 的请求应通过，实际 %d；响应: %.120s", rec.Code, rec.Body)
	}

	rec = postMessages(t, h, `{"model":"qwen2.5:7b","max_tokens":64,"messages":[{"role":"user","content":"`+strings.Repeat("a", 33<<20)+`"}]}`)
	if got := decodeAnthropicError(t, rec); rec.Code != http.StatusRequestEntityTooLarge || got.Error.Type != "request_too_large" {
		t.Errorf("状态码 = %d，期望 413 request_too_large；响应: %.120s", rec.Code, rec.Body)
	}
}

// /v1/messages 只登记了 POST：其余方法落到 /v1/ 的兜底。Anthropic 的客户端来查 /v1/messages/count_tokens 也是，
// 这两种客户端只认 Anthropic 的错误格式。
func TestMessages_WrongMethod(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := send(t, h, http.MethodGet, messagesPath, "", nil)
	if got := decodeAnthropicError(t, rec); rec.Code != http.StatusNotFound || got.Error.Type != "not_found_error" ||
		!strings.Contains(got.Error.Message, "接口不存在: GET /v1/messages") {
		t.Errorf("状态码 = %d，期望 404 not_found_error；响应: %s", rec.Code, rec.Body)
	}

	rec = send(t, h, http.MethodPost, messagesPath+"/count_tokens", messageBody, map[string]string{"Content-Type": "application/json"})
	if got := decodeAnthropicError(t, rec); rec.Code != http.StatusNotFound || got.Error.Type != "not_found_error" ||
		!strings.Contains(got.Error.Message, "接口不存在: POST /v1/messages/count_tokens") {
		t.Errorf("状态码 = %d，期望 404 not_found_error；响应: %s", rec.Code, rec.Body)
	}
}

// /v1/messages 要带调用密钥。Anthropic 的 SDK 把密钥放在 x-api-key 请求头里，这里也认；错误按 Anthropic 的格式。
func TestMessages_RequiresAPIKey(t *testing.T) {
	key, cfg := newTestKey(t, "laptop")
	h := newKeyedServer(t, newFakeOllama(t), nil, cfg).Handler()

	// wantAnthropicUnauthorized 检查响应是不是一个符合预期的 401：Anthropic 的错误格式、带 WWW-Authenticate，说明里包含 inText。
	wantAnthropicUnauthorized := func(t *testing.T, rec *httptest.ResponseRecorder, inText string) {
		t.Helper()
		got := decodeAnthropicError(t, rec)
		if rec.Code != http.StatusUnauthorized || got.Error.Type != "authentication_error" || !strings.Contains(got.Error.Message, inText) {
			t.Errorf("状态码 = %d，期望 401 authentication_error；响应: %s", rec.Code, rec.Body)
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
			t.Errorf("WWW-Authenticate = %q，期望 Bearer", got)
		}
	}

	for _, tt := range []struct {
		name    string
		headers map[string]string
		inText  string
	}{
		{"没有带密钥", nil, "x-api-key"},
		{"带了 Authorization 但没写 Bearer", map[string]string{"Authorization": key}, "x-api-key"},
		{"密钥不对", map[string]string{"x-api-key": wrongKey(key)}, "调用密钥不对"},
		{"x-api-key 是空的", map[string]string{"x-api-key": " "}, "没有提供调用密钥"},
		{"两个头都有、Bearer 里的不对", map[string]string{"x-api-key": key, "Authorization": "Bearer " + wrongKey(key)}, "调用密钥不对"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := send(t, h, http.MethodPost, messagesPath, messageBody, tt.headers)

			wantAnthropicUnauthorized(t, rec, tt.inText)
		})
	}

	for name, headers := range map[string]map[string]string{
		"放在 x-api-key 里":     {"x-api-key": key},
		"放在 Authorization 里": {"Authorization": "Bearer " + key},
		"两个头都带":              {"x-api-key": key, "Authorization": "Bearer " + key},
	} {
		t.Run("通过："+name, func(t *testing.T) {
			if rec := send(t, h, http.MethodPost, messagesPath, messageBody, headers); rec.Code != http.StatusOK {
				t.Errorf("带着密钥时应能调用，实际 %d %s", rec.Code, rec.Body)
			}
		})
	}

	// /v1/messages… 之外的接口不认 x-api-key：那边是 OpenAI 的生态，只认 Authorization: Bearer
	rec := send(t, h, http.MethodPost, chatCompletionsPath, chatBody, map[string]string{"x-api-key": key})
	wantUnauthorized(t, rec, "", "没有提供调用密钥")
	rec = send(t, h, http.MethodPost, messagesPath+"/count_tokens", "{}", map[string]string{"x-api-key": wrongKey(key)})
	wantAnthropicUnauthorized(t, rec, "调用密钥不对")
}

// 数据面的接口不走控制台的登录：登录账号配了之后，不带会话也能调 /v1/messages。
func TestMessages_NotBehindConsoleLogin(t *testing.T) {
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

	if rec := postMessages(t, h, messageBody); rec.Code != http.StatusOK {
		t.Errorf("没有登录也应能调用 /v1/messages，实际 %d %s", rec.Code, rec.Body)
	}
}
