package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// ---- 测试用的假模型 ----

// toolModelReply 是会用工具的假模型的行为，请求和应答都是 OpenAI 的写法（Ollama 的 OpenAI 兼容接口也是这个写法）。
//
//   - tools：请求里带着工具、最后一条是 user 消息时，模型发起两个工具调用；最后一条是工具结果时，照着结果回答
//   - single-tool：同上，但只发起一个调用
//   - no-tools：这个模型不支持工具，请求里带了工具就报错
//
// 不属于以上情形（比如请求里没有工具）时返回 false，由调用方照常回答。
func toolModelReply(w http.ResponseWriter, req map[string]any, stream bool) bool {
	messages, _ := req["messages"].([]any)
	tools, _ := req["tools"].([]any)
	var last map[string]any
	if len(messages) > 0 {
		last, _ = messages[len(messages)-1].(map[string]any)
	}
	model, _ := req["model"].(string)

	if model == "no-tools" {
		if len(tools) == 0 {
			return false
		}
		replyError(w, http.StatusBadRequest, "model 'no-tools' does not support tools")
		return true
	}
	var calls []string
	switch {
	case len(tools) > 0 && last["role"] == "user":
		// 两个调用的参数写法不一样：一个带空格，一个不带
		calls = append(calls, `{"id":"call_paris","type":"function","function":{"name":"get_weather","arguments":"{\"city\": \"Paris\"}"}}`)
		if model == "tools" {
			calls = append(calls, `{"id":"call_tokyo","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"}}`)
		}
	case last["role"] == "tool":
	default:
		return false
	}

	w.Header().Set("Content-Type", "application/json")
	if !stream {
		if len(calls) > 0 {
			fmt.Fprintf(w, `{"id":"chatcmpl-tools","object":"chat.completion","model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[%s]},"logprobs":null,"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":8,"completion_tokens":12,"total_tokens":20}}`,
				model, strings.Join(calls, ","))
		} else {
			fmt.Fprintf(w, `{"id":"chatcmpl-tools","object":"chat.completion","model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"巴黎 11 度，东京 5 度。"},"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":14,"completion_tokens":12,"total_tokens":26}}`, model)
		}
		return true
	}

	// 流式：开头的角色分片、每个调用一个分片、结束原因、结束标记，行间用空行隔开
	w.Header().Set("Content-Type", "text/event-stream")
	const head = `{"id":"chatcmpl-tools","object":"chat.completion.chunk","model":"MODEL","choices":[{"index":0,"delta":`
	write := func(delta, finish string) {
		fmt.Fprint(w, "data: "+strings.Replace(head, "MODEL", model, 1)+delta+`,"logprobs":null,"finish_reason":`+finish+`}]}`+"\n\n")
	}
	write(`{"role":"assistant","content":null}`, "null")
	if len(calls) > 0 {
		for i, call := range calls {
			// 流式里每个调用多一个序号，说明它是这次应答里的第几个
			write(`{"tool_calls":[{"index":`+strconv.Itoa(i)+`,`+call[1:]+`]}`, "null")
		}
		write(`{}`, `"tool_calls"`)
	} else {
		write(`{"content":"巴黎 11 度，东京 5 度。"}`, "null")
		write(`{}`, `"stop"`)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	return true
}

// ---- 检查用的工具 ----

// toolDefs 是一个工具定义，OpenAI 的写法。
const toolDefs = `"tools":[{"type":"function","function":{"name":"get_weather","description":"查天气","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`

// toolBody 是带工具定义的请求：假模型 tools 收到之后会发起两个工具调用。
const toolBody = `{"model":"tools","messages":[{"role":"user","content":"巴黎和东京的天气怎么样"}],` + toolDefs + `}`

// sameValue 判断两段 JSON 解析出来是不是同一个值（不管字段先后和空白）。
func sameValue(a, b any) bool {
	return reflect.DeepEqual(a, b)
}

// parseJSON 把一段 JSON 解析成通用的值。
func parseJSON(t *testing.T, text string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("不是合法 JSON: %v；内容 %s", err, text)
	}
	return v
}

// ---- 入口到上游走一遍 ----

// 模型发起的工具调用在应答里原样交回：标识、参数的写法都是上游给的。
func TestChatCompletions_ToolCall_NonStream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postChat(t, h, toolBody)

	want := `{"id":"chatcmpl-tools","object":"chat.completion","model":"tools","choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[` +
		`{"id":"call_paris","type":"function","function":{"name":"get_weather","arguments":"{\"city\": \"Paris\"}"}},` +
		`{"id":"call_tokyo","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"}}` +
		`]},"logprobs":null,"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":8,"completion_tokens":12,"total_tokens":20}}`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("应答应原样交回，实际 %d:\n实际 %s\n期望 %s", rec.Code, rec.Body, want)
	}
	// 工具定义原样带给上游
	if got := f.request()["tools"]; !sameValue(got, parseJSON(t, `[{"type":"function","function":{"name":"get_weather","description":"查天气","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`)) {
		t.Errorf("上游收到的工具定义不符合预期: %v", got)
	}
}

// 流式的工具调用：每个分片原样交回，序号、结束原因都是上游给的。
func TestChatCompletions_ToolCall_Stream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postChat(t, h, withStream(toolBody, true))

	if rec.Code != http.StatusOK || !rec.Flushed {
		t.Fatalf("状态码 = %d，已刷新 = %v；响应: %s", rec.Code, rec.Flushed, rec.Body)
	}
	if f.request()["stream"] != true {
		t.Error("流式请求应要求上游也流式返回")
	}
	got := sseData(t, rec)
	if len(got) != 5 {
		t.Fatalf("流里应有 5 条数据（角色、两个工具调用、结束原因、结束标记），实际 %d 条:\n%s", len(got), rec.Body)
	}
	if !strings.Contains(got[1], `{"index":0,"id":"call_paris","type":"function","function":{"name":"get_weather","arguments":"{\"city\": \"Paris\"}"}}`) ||
		!strings.Contains(got[2], `{"index":1,"id":"call_tokyo","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"}}`) ||
		!strings.Contains(got[3], `"finish_reason":"tool_calls"`) || got[4] != "[DONE]" {
		t.Errorf("工具调用的分片应原样交回，实际:\n%s", rec.Body)
	}
}

// 模型调用工具之后，调用方把上一轮应答里的 assistant 消息和工具结果带回来：网关不核对这段历史，原样发给上游。
func TestChatCompletions_ToolResultRoundTrip(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	// 两条结果给出的先后和调用的先后相反，参数的文本里空白也不一样
	body := `{"model":"tools","messages":[
		{"role":"user","content":"巴黎和东京的天气怎么样"},
		{"role":"assistant","content":null,"tool_calls":[
			{"id":"call_a","type":"function","function":{"name":"get_weather","arguments":"{\"city\": \"Paris\"}"}},
			{"id":"call_b","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"}}]},
		{"role":"tool","content":"11 度","tool_call_id":"call_b"},
		{"role":"tool","content":"5 度","tool_call_id":"call_a"}],` + toolDefs + `}`

	rec := postChat(t, h, body)

	want := `{"id":"chatcmpl-tools","object":"chat.completion","model":"tools","choices":[{"index":0,"message":{"role":"assistant","content":"巴黎 11 度，东京 5 度。"},"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":14,"completion_tokens":12,"total_tokens":26}}`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("模型照着工具结果回答，应答应原样交回，实际 %d:\n实际 %s\n期望 %s", rec.Code, rec.Body, want)
	}
	// 上游收到的和调用方给的一样：先后的次序没有动，调用的标识、参数的写法都照旧
	if !sameValue(f.request(), parseJSON(t, body)) {
		t.Errorf("上游收到的请求应和调用方给的一样，实际 %s", f.rawRequest())
	}
}

// tool_choice、parallel_tool_calls、思考的档位这些和工具有关的参数，网关一概原样带给上游。
func TestChatCompletions_ToolParametersForwarded(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	parameters := []string{
		`"tool_choice":"none"`,
		`"tool_choice":"required"`,
		`"tool_choice":{"type":"function","function":{"name":"get_weather"}}`,
		`"parallel_tool_calls":false`,
		`"strict":true`,
		`"reasoning_effort":"high"`,
	}
	for _, parameter := range parameters {
		body := strings.TrimSuffix(toolBody, "}") + `,` + parameter + `}`

		rec := postChat(t, h, body)

		if rec.Code != http.StatusOK {
			t.Errorf("带 %s 的请求应成功，实际 %d %s", parameter, rec.Code, rec.Body)
			continue
		}
		if !sameValue(f.request(), parseJSON(t, body)) {
			t.Errorf("带 %s 的请求：上游收到的应和调用方给的一样，实际 %s", parameter, f.rawRequest())
		}
	}
}

// 调用方说了不许一次调用多个工具，而模型发起了两个：网关不替它裁剪，原样交回，由上游和调用方自己商量。
func TestChatCompletions_ParallelToolCallsNotTrimmed(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()
	body := strings.TrimSuffix(toolBody, "}") + `,"parallel_tool_calls":false}`

	t.Run("非流式", func(t *testing.T) {
		rec := postChat(t, h, body)

		var got struct {
			Choices []struct {
				Message struct {
					ToolCalls []struct{ ID string } `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		decodeJSON(t, rec, &got)
		if len(got.Choices) != 1 || len(got.Choices[0].Message.ToolCalls) != 2 {
			t.Errorf("上游给了两个调用，网关不应裁剪，实际: %s", rec.Body)
		}
	})
	t.Run("流式", func(t *testing.T) {
		rec := postChat(t, h, withStream(body, true))

		if got := sseData(t, rec); len(got) != 5 || got[4] != "[DONE]" {
			t.Errorf("上游给了两个调用，网关不应裁剪，实际 %d 条:\n%s", len(got), rec.Body)
		}
	})
}

// 上游说这个模型不支持工具：照上游给的状态码报错，说明里带上上游的原话。
func TestChatCompletions_ModelWithoutTools(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()
	body := strings.Replace(toolBody, `"model":"tools"`, `"model":"no-tools"`, 1)

	rec := postChat(t, h, body)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("状态码 = %d，期望 400；响应: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "上游拒绝了请求: model 'no-tools' does not support tools") {
		t.Errorf("说明里应带上上游的原话: %s", rec.Body)
	}
}
