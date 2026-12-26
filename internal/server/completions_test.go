package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/config"
)

const completePath = "/v1/completions"

// textReply 是假上游的文本补全非流式应答（OpenAI 的写法）。带着一个网关不认识的字段 some_future_field，用来看应答是不是原样交回的。
const textReply = `{"id":"cmpl-fake","object":"text_completion","created":1798600000,"model":"qwen2.5:7b","system_fingerprint":"fp_fake","choices":[{"text":"你好！很高兴见到你。","index":0,"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":12,"total_tokens":20},"some_future_field":{"x": 1}}`

// textStreamLines 是假上游的文本补全流式应答（OpenAI 的写法），每一项是流里的一行：两段文字、带用量的收尾分片、结束标记，行间用空行隔开。
var textStreamLines = []string{
	`data: {"id":"cmpl-fake","object":"text_completion","created":1798600000,"model":"qwen2.5:7b","system_fingerprint":"fp_fake","choices":[{"text":"你好","index":0,"logprobs":null,"finish_reason":null}]}`,
	``,
	`data: {"id":"cmpl-fake","object":"text_completion","created":1798600000,"model":"qwen2.5:7b","system_fingerprint":"fp_fake","choices":[{"text":"！","index":0,"logprobs":null,"finish_reason":null}]}`,
	``,
	`data: {"id":"cmpl-fake","object":"text_completion","created":1798600000,"model":"qwen2.5:7b","system_fingerprint":"fp_fake","choices":[{"text":"","index":0,"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":6,"total_tokens":14}}`,
	``,
	`data: [DONE]`,
	``,
}

// completionModelReply 是假上游的文本补全接口（OpenAI 的写法）。按模型名区分，和对话接口的那几个名字一样：
//   - missing：不存在（404）；rejected：返回 400；html：回一个网页；garbage：回一段不是 JSON 的文字；
//     error-in-reply：状态码 200，应答体里却是一条错误
//   - broken-stream：流到一半、没有结束标记就断了；cut-stream：流到一半连接突然断开；error-in-stream：流的第一行就是一条错误
//
// 其余的模型照常回答。
func completionModelReply(w http.ResponseWriter, req map[string]any) {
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
	case "garbage":
		_, _ = w.Write([]byte("这不是 JSON"))
		return
	case "error-in-reply":
		_, _ = w.Write([]byte(`{"error":{"message":"模型加载失败","type":"api_error","param":null,"code":null}}`))
		return
	}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(textReply))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	switch req["model"] {
	case "broken-stream":
		// 交出开头的几行，然后没有结束标记就断了
		_, _ = w.Write([]byte(strings.Join(textStreamLines[:4], "\n") + "\n"))
		return
	case "cut-stream":
		// 交出开头的一行，然后把连接直接掐断
		_, _ = w.Write([]byte(textStreamLines[0] + "\n"))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	case "error-in-stream":
		_, _ = w.Write([]byte(`data: {"error":{"message":"模型加载失败","type":"api_error","param":null,"code":null}}` + "\n"))
		return
	}
	for _, line := range textStreamLines {
		_, _ = w.Write([]byte(line + "\n"))
	}
}

// postComplete 发一个文本补全请求并返回响应。
func postComplete(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, completePath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// lastData 取出流式响应里最后一条数据行的内容。
func lastData(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	data := sseData(t, rec)
	return data[len(data)-1]
}

func TestCompletions_NonStream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postComplete(t, h, `{"model":"qwen2.5:7b","prompt":"你好","max_tokens": 8, "temperature": 0.2}`)

	if rec.Code != http.StatusOK || rec.Body.String() != textReply {
		t.Fatalf("状态码 = %d，应答应和上游的原样应答相同\n实际 %s\n期望 %s", rec.Code, rec.Body, textReply)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	// 去向照常说明；没有结构转换，所以没有转换的响应头
	if got := rec.Header().Get(upstreamHeader); got != "fake" {
		t.Errorf("%s = %q，期望 fake", upstreamHeader, got)
	}
	if got := rec.Header().Get(modelHeader); got != "qwen2.5:7b" {
		t.Errorf("%s = %q，期望 qwen2.5:7b", modelHeader, got)
	}
	if got := rec.Header().Get(transformHeader); got != "" {
		t.Errorf("%s = %q，文本补全不做结构转换", transformHeader, got)
	}
	// 请求原样带到上游（顶层的字段按名字排了先后，字段之间的空白不留）
	if got := f.rawRequest(); got != `{"max_tokens":8,"model":"qwen2.5:7b","prompt":"你好","temperature":0.2}` {
		t.Errorf("上游收到的请求不符合预期: %s", got)
	}
}

// prompt 的写法、采样的参数、网关不认识的参数：一概原样带到上游，上游怎么应答就怎么交回。
func TestCompletions_ForwardsWhatItDoesNotInterpret(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	body := `{"model":"qwen2.5:7b","prompt":["a", "b"],"max_tokens":100,"stop":["。", "！"],"echo":true,"best_of":3,` +
		`"logprobs":1,"suffix":"…","some_future_param": {"x": [1, 2], "y": "<>&\\"},"n": 12345678901234567890}`

	rec := postComplete(t, h, body)

	if rec.Code != http.StatusOK || rec.Body.String() != textReply {
		t.Fatalf("状态码 = %d；响应: %s", rec.Code, rec.Body)
	}
	want := `{"best_of":3,"echo":true,"logprobs":1,"max_tokens":100,"model":"qwen2.5:7b","n":12345678901234567890,` +
		`"prompt":["a", "b"],"some_future_param":{"x": [1, 2], "y": "<>&\\"},"stop":["。", "！"],"suffix":"…"}`
	if got := f.rawRequest(); got != want {
		t.Errorf("上游收到的请求应和调用方给的是同一个值\n实际 %s\n期望 %s", got, want)
	}
}

func TestCompletions_Stream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postComplete(t, h, `{"model":"qwen2.5:7b","prompt":"你好","stream":true,"max_tokens":16}`)

	want := strings.Join(textStreamLines, "\n") + "\n"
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
	if got := f.request()["stream"]; got != true {
		t.Errorf("上游收到的 stream = %v，期望 true", got)
	}
	if got := f.request()["max_tokens"]; got != float64(16) {
		t.Errorf("上游收到的 max_tokens = %v，期望 16", got)
	}
}

// 模型名是路由名时，应答里的模型名换回调用方请求的名字：非流式和流式（每一行分片）都换，其余的一个字节都不动。
func TestCompletions_RouteAlias(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	added := postJSON(t, h, routesPath, `{"name":"text","targets":[{"upstream":"fake","model":"qwen2.5:7b","weight":1}]}`, nil)
	if added.Code != http.StatusOK {
		t.Fatalf("添加路由: %d %s", added.Code, added.Body)
	}

	t.Run("非流式", func(t *testing.T) {
		rec := postComplete(t, h, `{"model":"text","prompt":"你好"}`)

		want := strings.Replace(textReply, `"model":"qwen2.5:7b"`, `"model":"text"`, 1)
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
		rec := postComplete(t, h, `{"model":"text","prompt":"你好","stream":true}`)

		var want []string
		for _, line := range textStreamLines {
			want = append(want, strings.Replace(line, `"model":"qwen2.5:7b"`, `"model":"text"`, 1))
		}
		if rec.Code != http.StatusOK || rec.Body.String() != strings.Join(want, "\n")+"\n" {
			t.Errorf("每一行分片里的模型名都应换回路由名，实际 %d:\n实际 %q\n期望 %q", rec.Code, rec.Body.String(), strings.Join(want, "\n")+"\n")
		}
	})
}

func TestCompletions_UpstreamErrors(t *testing.T) {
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
		{"模型不存在", `{"model":"missing","prompt":"hi"}`, http.StatusNotFound, "model_not_found", "model 'missing' not found"},
		{"上游拒绝了请求", `{"model":"rejected","prompt":"hi"}`, http.StatusBadRequest, "", "上游拒绝了请求: invalid prompt"},
		{"上游回的不是 JSON", `{"model":"garbage","prompt":"hi"}`, http.StatusBadGateway, "upstream_bad_response", "不是一个 JSON 对象"},
		{"状态码 200、应答里是一条错误", `{"model":"error-in-reply","prompt":"hi"}`, http.StatusBadGateway, "upstream_error", "模型加载失败"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postComplete(t, h, tt.body)

			var got chatError
			decodeJSON(t, rec, &got)
			if rec.Code != tt.status || !strings.Contains(got.Error.Message, tt.inText) {
				t.Errorf("状态码 = %d，期望 %d；响应: %s", rec.Code, tt.status, rec.Body)
			}
			if (got.Error.Code == nil) != (tt.code == "") || (tt.code != "" && *got.Error.Code != tt.code) {
				t.Errorf("code 不符合预期: %s", rec.Body)
			}
			// 失败的请求也带上去向
			if upstream := rec.Header().Get(upstreamHeader); upstream != "fake" {
				t.Errorf("%s = %q，期望 fake", upstreamHeader, upstream)
			}
		})
	}

	f.Close()
	rec := postComplete(t, s.Handler(), `{"model":"qwen2.5:7b","prompt":"hi"}`)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"upstream_unreachable"`) {
		t.Errorf("连不上上游：状态码 = %d，期望 502 upstream_unreachable；响应: %s", rec.Code, rec.Body)
	}
}

// 流式请求里上游出错的几种情况：开工之前就出错的，调用方拿到带正常状态码的 JSON 错误，不是一个流；
// 流到一半断了的，已经发出的部分收不回来，网关在流里写一条错误。
func TestCompletions_StreamErrors(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()
	const base = `{"model":"%s","prompt":"hi","stream":true}`

	for _, model := range []string{"missing", "html", "error-in-stream"} {
		rec := postComplete(t, h, strings.Replace(base, "%s", model, 1))

		want := map[string]int{"missing": http.StatusNotFound, "html": http.StatusBadGateway, "error-in-stream": http.StatusBadGateway}[model]
		if rec.Code != want {
			t.Errorf("%s：状态码 = %d，期望 %d；响应: %s", model, rec.Code, want, rec.Body)
		}
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") || rec.Flushed {
			t.Errorf("%s：流不应开始: Content-Type=%q flushed=%v", model, rec.Header().Get("Content-Type"), rec.Flushed)
		}
	}

	// 流到一半、规规矩矩地收尾但没有结束标记
	rec := postComplete(t, h, strings.Replace(base, "%s", "broken-stream", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200（流已经开始）；响应: %s", rec.Code, rec.Body)
	}
	if last := lastData(t, rec); !strings.Contains(last, `"code":"upstream_bad_response"`) || !strings.Contains(last, "断了") {
		t.Errorf("最后一条应是一条说明流断了错误，实际: %s", last)
	}
	if !strings.HasPrefix(rec.Body.String(), strings.Join(textStreamLines[:4], "\n")+"\n") {
		t.Errorf("断掉之前交出去的内容应原样到达调用方，实际: %q", rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "[DONE]") {
		t.Error("出错的流不应写结束标记")
	}

	// 流到一半、连接突然断开
	rec = postComplete(t, h, strings.Replace(base, "%s", "cut-stream", 1))
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200（流已经开始）；响应: %s", rec.Code, rec.Body)
	}
	if last := lastData(t, rec); !strings.Contains(last, `"code":"upstream_bad_response"`) || !strings.Contains(last, "EOF") {
		t.Errorf("最后一条应是一条说明连接断了的错误，实际: %s", last)
	}
	if !strings.HasPrefix(rec.Body.String(), textStreamLines[0]+"\n") || strings.Contains(rec.Body.String(), "[DONE]") {
		t.Errorf("断掉之前交出去的内容应原样到达调用方、之后不再有结束标记，实际: %q", rec.Body.String())
	}
}

func TestCompletions_NoUpstream(t *testing.T) {
	s := New(Options{Config: config.Default(), Logger: newDiscardLogger(), Web: testWeb})

	rec := postComplete(t, s.Handler(), `{"model":"m","prompt":"hi"}`)

	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"no_upstream"`) {
		t.Errorf("没有上游时应返回 503 no_upstream，实际 %d %s", rec.Code, rec.Body)
	}
}

func TestCompletions_BadRequests(t *testing.T) {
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
		{"请求体是数组", `["m"]`, "invalid_json", "", "必须是一个 JSON 对象"},
		{"缺 model", `{"prompt":"你好"}`, "", "model", "必须提供 model"},
		{"缺 prompt", `{"model":"qwen2.5:7b"}`, "", "prompt", "必须提供 prompt"},
		{"prompt 是 null", `{"model":"qwen2.5:7b","prompt":null}`, "", "prompt", "必须提供 prompt"},
		{"stream 的类型不对", `{"model":"qwen2.5:7b","prompt":"你好","stream":"yes"}`, "", "stream", "参数 stream 的类型不对"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postComplete(t, h, tt.body)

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
	// 请求本身的问题在上游之前就拦下：没有发给上游
	if f.request() != nil {
		t.Errorf("有问题的请求不应发给上游，实际上游收到: %v", f.request())
	}
}

// 请求体的上限和对话接口一样是 32 MB：16 MB 的提示通过，33 MB 被拒。
func TestCompletions_TooLarge(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postComplete(t, h, `{"model":"qwen2.5:7b","prompt":"`+strings.Repeat("a", 16<<20)+`"}`)
	if rec.Code != http.StatusOK || rec.Body.String() != textReply {
		t.Errorf("16 MB 的请求应通过，实际 %d；响应: %.120s", rec.Code, rec.Body)
	}

	rec = postComplete(t, h, `{"model":"qwen2.5:7b","prompt":"`+strings.Repeat("a", 33<<20)+`"}`)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("状态码 = %d，期望 413；响应: %.120s", rec.Code, rec.Body)
	}
}

// /v1/completions 只登记了 POST：其余方法落到 /v1/ 的兜底，是 OpenAI 格式的 404。
func TestCompletions_WrongMethod(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := send(t, h, http.MethodGet, completePath, "", nil)

	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "接口不存在: GET /v1/completions") {
		t.Errorf("状态码 = %d，期望 404；响应: %s", rec.Code, rec.Body)
	}
}

// 文本补全接口和对话接口一样要带调用密钥。
func TestCompletions_RequiresAPIKey(t *testing.T) {
	key, cfg := newTestKey(t, "laptop")
	h := newKeyedServer(t, newFakeOllama(t), nil, cfg).Handler()
	const body = `{"model":"qwen2.5:7b","prompt":"你好"}`

	wantUnauthorized(t, send(t, h, http.MethodPost, completePath, body, map[string]string{"Content-Type": "application/json"}), "", "没有提供调用密钥")

	withKey := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + key}
	if rec := send(t, h, http.MethodPost, completePath, body, withKey); rec.Code != http.StatusOK {
		t.Errorf("带着密钥时应能调用，实际 %d %s", rec.Code, rec.Body)
	}
}
