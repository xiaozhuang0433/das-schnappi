package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/config"
)

const responsePath = "/v1/responses"

// responseObject 是假上游的 Responses 非流式应答（OpenAI 的写法）。带着一个网关不认识的字段 some_future_field。
const responseObject = `{"id":"resp-fake","object":"response","created_at":1798600000,"status":"completed","model":"qwen2.5:7b","output":[{"id":"msg-fake","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"你好！很高兴见到你。","annotations":[]}]}],"error":null,"usage":{"input_tokens":8,"output_tokens":12,"total_tokens":20},"some_future_field":{"x": 1}}`

// responseStreamLines 是假上游的 Responses 流式应答（OpenAI 的写法），每一项是流里的一行：
// 每个事件是 event: 一行、data: 一行、空一行；没有结束标记，以 response.completed 收尾。
var responseStreamLines = []string{
	"event: response.created\n",
	`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp-fake","object":"response","status":"in_progress","model":"qwen2.5:7b","output":[],"error":null}}` + "\n",
	"\n",
	"event: response.output_text.delta\n",
	`data: {"type":"response.output_text.delta","sequence_number":1,"item_id":"msg-fake","output_index":0,"content_index":0,"delta":"你好"}` + "\n",
	"\n",
	"event: response.completed\n",
	`data: {"type":"response.completed","sequence_number":2,"response":{"id":"resp-fake","object":"response","status":"completed","model":"qwen2.5:7b","output":[{"id":"msg-fake","type":"message","role":"assistant","content":[{"type":"output_text","text":"你好"}]}],"error":null,"usage":{"input_tokens":8,"output_tokens":2,"total_tokens":10}}}` + "\n",
	"\n",
}

// failedEvent 是一个失败的收尾事件，接在流的中途。
const failedEvent = "event: response.failed\ndata: " +
	`{"type":"response.failed","sequence_number":2,"response":{"id":"resp-fake","object":"response","status":"failed","model":"qwen2.5:7b","output":[],"error":{"code":"server_error","message":"context canceled"}}}` + "\n\n"

// errorEvent 是一个错误事件。
const errorEvent = "event: error\ndata: " +
	`{"type":"error","code":"server_error","message":"模型加载失败","param":null,"sequence_number":0}` + "\n\n"

// responseModelReply 是假上游的 Responses 接口（OpenAI 的写法）。按模型名区分：
//   - missing：不存在（404）；rejected：返回 400；html：回一个网页；garbage：回一段不是 JSON 的文字；
//     failed：状态码 200，应答体却是一个失败的 response 对象
//   - 流式：broken-stream 输出过内容之后没有收尾事件就断了；cut-stream 输出过内容之后连接突然断开；
//     error-event 的第一个事件就是一条错误；failed-event 输出过一个事件之后是一个失败的收尾事件
//
// 其余的模型照常回答。
func responseModelReply(w http.ResponseWriter, req map[string]any) {
	stream, _ := req["stream"].(bool)
	switch req["model"] {
	case "missing":
		replyError(w, http.StatusNotFound, "model 'missing' not found")
		return
	case "rejected":
		replyError(w, http.StatusBadRequest, "input is required")
		return
	case "html":
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<!DOCTYPE html>\n<html>登录页</html>\n"))
		return
	case "garbage":
		_, _ = w.Write([]byte("这不是 JSON"))
		return
	case "failed":
		_, _ = w.Write([]byte(`{"id":"resp-fake","object":"response","status":"failed","model":"qwen2.5:7b","output":[],"error":{"code":"server_error","message":"模型加载失败"}}`))
		return
	}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(responseObject))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	first := strings.Join(responseStreamLines[:3], "")
	switch req["model"] {
	case "broken-stream":
		// 输出过一个事件、一段文字，然后没有收尾事件就断了
		_, _ = w.Write([]byte(strings.Join(responseStreamLines[:6], "")))
		return
	case "cut-stream":
		_, _ = w.Write([]byte(first))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	case "error-event":
		_, _ = w.Write([]byte(errorEvent))
		return
	case "failed-event":
		_, _ = w.Write([]byte(first + failedEvent))
		return
	}
	_, _ = w.Write([]byte(strings.Join(responseStreamLines, "")))
}

// postResponses 发一个 Responses 请求并返回响应。
func postResponses(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, responsePath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// events 取出 Responses 的流里每个事件的类型（event: 行），网关自己写的错误事件也在其中。
func events(rec *httptest.ResponseRecorder) []string {
	var out []string
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			out = append(out, name)
		}
	}
	return out
}

// lastEvent 取出流里最后一个事件的数据（data: 行的内容），解析成 JSON。
func lastEvent(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var data string
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if payload, ok := strings.CutPrefix(line, "data: "); ok {
			data = payload
		}
	}
	var event map[string]any
	if err := json.Unmarshal([]byte(data), &event); err != nil {
		t.Fatalf("最后一个事件的数据不是 JSON: %v（%q）", err, data)
	}
	return event
}

func TestResponses_NonStream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postResponses(t, h, `{"model":"qwen2.5:7b","input":"你好","instructions": "请简短回答", "max_output_tokens":32}`)

	if rec.Code != http.StatusOK || rec.Body.String() != responseObject {
		t.Fatalf("状态码 = %d，应答应和上游的原样应答相同\n实际 %s\n期望 %s", rec.Code, rec.Body, responseObject)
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
	if got := f.rawRequest(); got != `{"input":"你好","instructions":"请简短回答","max_output_tokens":32,"model":"qwen2.5:7b"}` {
		t.Errorf("上游收到的请求不符合预期: %s", got)
	}
}

// input 是一串条目、工具的定义和调用记录、reasoning、网关不认识的参数：一概原样带到上游。input 不做结构转换。
func TestResponses_ForwardsWhatItDoesNotInterpret(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	body := `{"model":"qwen2.5:7b","instructions": "请简短",` +
		`"input":[{"type":"message","role":"system","content":"靠后的指令"},{"role":"user","content":"巴黎的天气"},` +
		`{"type":"function_call","call_id":"call_a","name":"get_weather","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"call_a","output":"11 度"}],` +
		`"tools":[{"type":"function","name":"get_weather","parameters":{"type":"object"}}],"tool_choice":"auto","reasoning": {"effort": "low"},` +
		`"text":{"format": {"type": "json_object"}},"max_output_tokens": 64,"some_future_param": {"x": [1, 2], "y": "<>&\\"}}`

	rec := postResponses(t, h, body)

	if rec.Code != http.StatusOK || rec.Body.String() != responseObject {
		t.Fatalf("状态码 = %d；响应: %s", rec.Code, rec.Body)
	}
	// 只有顶层的字段排了先后；input 里面的条目、每个条目里面的字段都是调用方的原文
	want := `{"input":[{"type":"message","role":"system","content":"靠后的指令"},` +
		`{"role":"user","content":"巴黎的天气"},` +
		`{"type":"function_call","call_id":"call_a","name":"get_weather","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"call_a","output":"11 度"}],` +
		`"instructions":"请简短","max_output_tokens":64,"model":"qwen2.5:7b","reasoning":{"effort": "low"},` +
		`"some_future_param":{"x": [1, 2], "y": "<>&\\"},"text":{"format": {"type": "json_object"}},"tool_choice":"auto",` +
		`"tools":[{"type":"function","name":"get_weather","parameters":{"type":"object"}}]}`
	if got := f.rawRequest(); got != want {
		t.Errorf("上游收到的请求应和调用方给的是同一个值（条目的先后也不动）\n实际 %s\n期望 %s", got, want)
	}
}

func TestResponses_Stream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postResponses(t, h, `{"model":"qwen2.5:7b","input":"你好","stream":true}`)

	want := strings.Join(responseStreamLines, "")
	if rec.Code != http.StatusOK || rec.Body.String() != want {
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
	if got := events(rec); strings.Join(got, " ") != "response.created response.output_text.delta response.completed" {
		t.Errorf("事件的先后 = %v", got)
	}
	if got := f.request()["stream"]; got != true {
		t.Errorf("上游收到的 stream = %v，期望 true", got)
	}
}

// 模型名是路由名时换回路由名：非流式在顶层；流式在带 response 对象的事件里（created、completed），别的行一个字节都不动。
func TestResponses_RouteAlias(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	added := postJSON(t, h, routesPath, `{"name":"chat","targets":[{"upstream":"fake","model":"qwen2.5:7b","weight":1}]}`, nil)
	if added.Code != http.StatusOK {
		t.Fatalf("添加路由: %d %s", added.Code, added.Body)
	}

	t.Run("非流式", func(t *testing.T) {
		rec := postResponses(t, h, `{"model":"chat","input":"你好"}`)

		want := strings.Replace(responseObject, `"model":"qwen2.5:7b"`, `"model":"chat"`, 1)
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
		rec := postResponses(t, h, `{"model":"chat","input":"你好","stream":true}`)

		// 第 2 行（created 的数据行）和第 8 行（completed 的数据行）里换，event: 行和 delta 的那几行原样
		var expected []string
		for i, line := range responseStreamLines {
			if i == 1 || i == 7 {
				line = strings.Replace(line, `"model":"qwen2.5:7b"`, `"model":"chat"`, 1)
			}
			expected = append(expected, line)
		}
		if rec.Code != http.StatusOK || rec.Body.String() != strings.Join(expected, "") {
			t.Errorf("实际 %d:\n实际 %q\n期望 %q", rec.Code, rec.Body.String(), strings.Join(expected, ""))
		}
		if strings.Count(rec.Body.String(), `"model":"chat"`) != 2 || strings.Contains(rec.Body.String(), "qwen2.5:7b") {
			t.Errorf("应只在两个带 response 的事件里换模型名，实际 %q", rec.Body.String())
		}
	})
}

func TestResponses_UpstreamErrors(t *testing.T) {
	f := newFakeOllama(t)
	s := newProxyServer(t, f)
	h := s.Handler()
	tests := []struct {
		name   string
		body   string
		status int
		code   string
		inText string
	}{
		{"模型不存在", `{"model":"missing","input":"hi"}`, http.StatusNotFound, "model_not_found", "model 'missing' not found"},
		{"上游拒绝了请求", `{"model":"rejected","input":"hi"}`, http.StatusBadRequest, "", "上游拒绝了请求: input is required"},
		{"上游回的不是 JSON", `{"model":"garbage","input":"hi"}`, http.StatusBadGateway, "upstream_bad_response", "不是一个 JSON 对象"},
		{"状态码 200、应答却是一个失败的 response", `{"model":"failed","input":"hi"}`, http.StatusBadGateway, "upstream_error", "模型加载失败"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postResponses(t, h, tt.body)

			var got chatError
			decodeJSON(t, rec, &got)
			if rec.Code != tt.status || !strings.Contains(got.Error.Message, tt.inText) {
				t.Errorf("状态码 = %d，期望 %d；响应: %s", rec.Code, tt.status, rec.Body)
			}
			if (got.Error.Code == nil) != (tt.code == "") || (tt.code != "" && *got.Error.Code != tt.code) {
				t.Errorf("code 不符合预期: %s", rec.Body)
			}
			if upstream := rec.Header().Get(upstreamHeader); upstream != "fake" {
				t.Errorf("%s = %q，期望 fake", upstreamHeader, upstream)
			}
		})
	}

	f.Close()
	rec := postResponses(t, s.Handler(), `{"model":"qwen2.5:7b","input":"hi"}`)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"upstream_unreachable"`) {
		t.Errorf("连不上上游：状态码 = %d，期望 502 upstream_unreachable；响应: %s", rec.Code, rec.Body)
	}
}

// 流式请求里上游出错的几种情况。开工之前就出错的（包括第一个事件就是一条错误），调用方拿到带正常状态码的 JSON 错误，不是一个流；
// 流到一半出错的，网关在流里写一个 error 事件，上游报错的那个事件不交出去。
func TestResponses_StreamErrors(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()
	const base = `{"model":"%s","input":"hi","stream":true}`
	said := strings.Join(responseStreamLines[:3], "")

	for _, tt := range []struct {
		model  string
		status int
		code   string
	}{
		{"missing", http.StatusNotFound, "model_not_found"},
		{"html", http.StatusBadGateway, "upstream_bad_response"},
		{"error-event", http.StatusBadGateway, "upstream_error"},
	} {
		rec := postResponses(t, h, strings.Replace(base, "%s", tt.model, 1))

		var got chatError
		decodeJSON(t, rec, &got)
		if rec.Code != tt.status || got.Error.Code == nil || *got.Error.Code != tt.code {
			t.Errorf("%s：状态码 = %d，期望 %d %s；响应: %s", tt.model, rec.Code, tt.status, tt.code, rec.Body)
		}
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") || rec.Flushed {
			t.Errorf("%s：流不应开始: Content-Type=%q flushed=%v", tt.model, rec.Header().Get("Content-Type"), rec.Flushed)
		}
	}
	// 第一个事件就是错误时，说明里带着上游的原话
	rec := postResponses(t, h, strings.Replace(base, "%s", "error-event", 1))
	if !strings.Contains(rec.Body.String(), "模型加载失败") {
		t.Errorf("说明里应带上上游的原话，实际: %s", rec.Body)
	}

	// 输出过一个事件之后，是一个失败的收尾事件
	rec = postResponses(t, h, strings.Replace(base, "%s", "failed-event", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200（流已经开始）；响应: %s", rec.Code, rec.Body)
	}
	if !strings.HasPrefix(rec.Body.String(), said) {
		t.Errorf("出错之前交出去的内容应原样到达调用方，实际: %q", rec.Body.String())
	}
	if got := events(rec); strings.Join(got, " ") != "response.created error" {
		t.Errorf("事件的先后 = %v（上游失败的那个事件不应交出去，最后应是网关的错误事件）", got)
	}
	if last := lastEvent(t, rec); last["type"] != "error" || last["code"] != "upstream_error" ||
		!strings.Contains(last["message"].(string), "context canceled") {
		t.Errorf("最后应是一个带上游说明的 error 事件，实际: %v", last)
	}
	if strings.Contains(rec.Body.String(), "response.completed") || strings.Contains(rec.Body.String(), "[DONE]") {
		t.Errorf("出错的流不应有收尾事件或结束标记，实际: %q", rec.Body.String())
	}

	// 输出过内容之后、没有收尾事件就断了
	rec = postResponses(t, h, strings.Replace(base, "%s", "broken-stream", 1))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), strings.Join(responseStreamLines[:6], "")) {
		t.Fatalf("状态码 = %d，响应: %q", rec.Code, rec.Body.String())
	}
	if last := lastEvent(t, rec); last["code"] != "upstream_bad_response" || !strings.Contains(last["message"].(string), "没有收尾事件") {
		t.Errorf("最后应是一条说明流断了的错误，实际: %v", last)
	}

	// 输出过内容之后、连接突然断开
	rec = postResponses(t, h, strings.Replace(base, "%s", "cut-stream", 1))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), said) {
		t.Fatalf("状态码 = %d，响应: %q", rec.Code, rec.Body.String())
	}
	if last := lastEvent(t, rec); last["code"] != "upstream_bad_response" || !strings.Contains(last["message"].(string), "EOF") {
		t.Errorf("最后应是一条说明连接断了的错误，实际: %v", last)
	}
}

func TestResponses_NoUpstream(t *testing.T) {
	s := New(Options{Config: config.Default(), Logger: newDiscardLogger(), Web: testWeb})

	rec := postResponses(t, s.Handler(), `{"model":"m","input":"hi"}`)

	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"no_upstream"`) {
		t.Errorf("没有上游时应返回 503 no_upstream，实际 %d %s", rec.Code, rec.Body)
	}
}

func TestResponses_BadRequests(t *testing.T) {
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
		{"请求体是数组", `["m"]`, "invalid_json", "", "必须是一个 JSON 对象"},
		{"缺 model", `{"input":"你好"}`, "", "model", "必须提供 model"},
		{"缺 input", `{"model":"qwen2.5:7b","instructions":"x"}`, "", "input", "必须提供 input"},
		{"input 是 null", `{"model":"qwen2.5:7b","input":null}`, "", "input", "必须提供 input"},
		{"stream 的类型不对", `{"model":"qwen2.5:7b","input":"你好","stream":1}`, "", "stream", "参数 stream 的类型不对"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postResponses(t, h, tt.body)

			var got chatError
			decodeJSON(t, rec, &got)
			if rec.Code != http.StatusBadRequest || got.Error.Type != "invalid_request_error" || !strings.Contains(got.Error.Message, tt.inText) {
				t.Errorf("状态码 = %d，期望 400 的 JSON 错误；响应: %s", rec.Code, rec.Body)
			}
			if (got.Error.Param == nil) != (tt.param == "") || (tt.param != "" && *got.Error.Param != tt.param) {
				t.Errorf("param 不符合预期: %s", rec.Body)
			}
			if (got.Error.Code == nil) != (tt.code == "") {
				t.Errorf("code 不符合预期: %s", rec.Body)
			}
		})
	}
	if f.request() != nil {
		t.Errorf("有问题的请求不应发给上游，实际上游收到: %v", f.request())
	}
}

// 请求体的上限和对话接口一样是 32 MB：16 MB 的 input 通过，33 MB 被拒。
func TestResponses_TooLarge(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postResponses(t, h, `{"model":"qwen2.5:7b","input":"`+strings.Repeat("a", 16<<20)+`"}`)
	if rec.Code != http.StatusOK || rec.Body.String() != responseObject {
		t.Errorf("16 MB 的请求应通过，实际 %d；响应: %.120s", rec.Code, rec.Body)
	}

	rec = postResponses(t, h, `{"model":"qwen2.5:7b","input":"`+strings.Repeat("a", 33<<20)+`"}`)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("状态码 = %d，期望 413；响应: %.120s", rec.Code, rec.Body)
	}
}

// /v1/responses 只登记了 POST：其余方法落到 /v1/ 的兜底，是 OpenAI 格式的 404。
func TestResponses_WrongMethod(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := send(t, h, http.MethodGet, responsePath, "", nil)

	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "接口不存在: GET /v1/responses") {
		t.Errorf("状态码 = %d，期望 404；响应: %s", rec.Code, rec.Body)
	}
}

// Responses 接口和对话接口一样要带调用密钥。
func TestResponses_RequiresAPIKey(t *testing.T) {
	key, cfg := newTestKey(t, "laptop")
	h := newKeyedServer(t, newFakeOllama(t), nil, cfg).Handler()
	const body = `{"model":"qwen2.5:7b","input":"你好"}`

	wantUnauthorized(t, send(t, h, http.MethodPost, responsePath, body, map[string]string{"Content-Type": "application/json"}), "", "没有提供调用密钥")

	withKey := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + key}
	if rec := send(t, h, http.MethodPost, responsePath, body, withKey); rec.Code != http.StatusOK {
		t.Errorf("带着密钥时应能调用，实际 %d %s", rec.Code, rec.Body)
	}
}
