package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// ---- 测试用的假模型 ----

// toolModelReply 是会用工具的假模型的行为，应答的写法取自 Ollama 官方文档里的例子。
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
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"model 'no-tools' does not support tools"}`))
		return true
	}
	message := ""
	switch {
	case len(tools) > 0 && last["role"] == "user":
		message = `{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"city":"Paris"}}}`
		if model == "tools" {
			message += `,{"function":{"name":"get_weather","arguments":{"city":"Tokyo"}}}`
		}
		message += `]}`
	case last["role"] == "tool":
		message = `{"role":"assistant","content":"巴黎 11 度，东京 5 度。"}`
	default:
		return false
	}
	const final = `{"model":"MODEL","message":{"role":"assistant","content":""},"done_reason":"stop","done":true,"total_duration":885095291,"prompt_eval_count":8,"eval_count":12}`
	w.Header().Set("Content-Type", "application/json")
	if !stream {
		fmt.Fprintf(w, `{"model":%q,"message":%s,"done_reason":"stop","done":true,"total_duration":885095291,"prompt_eval_count":8,"eval_count":12}`, model, message)
		return true
	}
	fmt.Fprintf(w, `{"model":%q,"message":%s,"done":false}`+"\n", model, message)
	fmt.Fprint(w, strings.Replace(final, "MODEL", model, 1)+"\n")
	return true
}

// ---- 检查用的工具 ----

// toolDefs 是一个工具定义，OpenAI 的写法。
const toolDefs = `"tools":[{"type":"function","function":{"name":"get_weather","description":"查天气","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`

// toolBody 是带工具定义的请求：假模型 tools 收到之后会发起两个工具调用。
const toolBody = `{"model":"tools","messages":[{"role":"user","content":"巴黎和东京的天气怎么样"}],` + toolDefs + `}`

var toolCallID = regexp.MustCompile(`^call_[A-Za-z0-9]{24}$`)

// seenCall 是应答里模型发起的一次工具调用。流式应答里多一个 index，说明它是这次应答里的第几个。
type seenCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// checkToolCalls 核对模型发起的工具调用：类型是 function，工具名和参数对得上，标识是网关编的、互不相同。
// wantArgs 是每个调用的参数（JSON 文本），按先后。stream 为 true 时还要核对序号：从 0 起、按先后接着排
// （非流式的应答里没有序号）。
func checkToolCalls(t *testing.T, calls []seenCall, wantArgs []string, stream bool) {
	t.Helper()
	if len(calls) != len(wantArgs) {
		t.Fatalf("应有 %d 个工具调用，实际 %d 个: %+v", len(wantArgs), len(calls), calls)
	}
	seen := make(map[string]bool, len(calls))
	for i, c := range calls {
		if (stream && c.Index != i) || c.Type != "function" || c.Function.Name != "get_weather" || c.Function.Arguments != wantArgs[i] {
			t.Errorf("第 %d 个工具调用不符合预期: %+v（期望序号 %d、参数 %s）", i+1, c, i, wantArgs[i])
		}
		if !toolCallID.MatchString(c.ID) {
			t.Errorf("标识 %q 不符合 call_ 加一串字母数字的写法", c.ID)
		}
		if seen[c.ID] {
			t.Errorf("标识 %q 和另一个调用重复了", c.ID)
		}
		seen[c.ID] = true
	}
}

// seenChunk 是流式响应里一个分片中需要检查的字段。
type seenChunk struct {
	Choices []struct {
		Delta struct {
			Role      string     `json:"role"`
			Content   *string    `json:"content"`
			ToolCalls []seenCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
}

func decodeChunk(t *testing.T, line string) seenChunk {
	t.Helper()
	var c seenChunk
	if err := json.Unmarshal([]byte(line), &c); err != nil {
		t.Fatalf("分片不是合法 JSON: %v；内容 %s", err, line)
	}
	return c
}

// sameJSON 判断上游收到的一段 JSON 是不是期望的样子；want 是期望的 JSON 文本。
func sameJSON(t *testing.T, got any, want string) bool {
	t.Helper()
	var expected any
	if err := json.Unmarshal([]byte(want), &expected); err != nil {
		t.Fatalf("测试里的期望值不是合法 JSON: %v", err)
	}
	return reflect.DeepEqual(got, expected)
}

// ---- 入口到上游走一遍 ----

func TestChatCompletions_ToolCall_NonStream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postChat(t, h, toolBody)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200；响应: %s", rec.Code, rec.Body)
	}
	var got struct {
		Choices []struct {
			Message struct {
				Role      string     `json:"role"`
				Content   *string    `json:"content"`
				ToolCalls []seenCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage llm.Usage `json:"usage"`
	}
	decodeJSON(t, rec, &got)
	if len(got.Choices) != 1 {
		t.Fatalf("应只有一个候选结果，实际 %d 个: %s", len(got.Choices), rec.Body)
	}
	choice := got.Choices[0]
	if choice.Message.Role != "assistant" || choice.Message.Content != nil {
		t.Errorf("模型只调用工具时 content 应为 null，实际 %v", choice.Message)
	}
	if choice.FinishReason != "tool_calls" {
		t.Errorf("结束原因 = %q，期望 tool_calls", choice.FinishReason)
	}
	// 参数从上游的对象变成 JSON 文本；标识由网关编
	checkToolCalls(t, choice.Message.ToolCalls, []string{`{"city":"Paris"}`, `{"city":"Tokyo"}`}, false)
	if want := (llm.Usage{PromptTokens: 8, CompletionTokens: 12, TotalTokens: 20}); got.Usage != want {
		t.Errorf("usage = %+v，期望 %+v", got.Usage, want)
	}

	// 上游收到的是 Ollama 的写法：工具定义原样换成上游的结构
	if got := f.request()["tools"]; !sameJSON(t, got, `[{"type":"function","function":{"name":"get_weather","description":"查天气","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]`) {
		t.Errorf("上游收到的工具定义不符合预期: %v", got)
	}
}

func TestChatCompletions_ToolCall_Single(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()
	body := strings.Replace(toolBody, `"model":"tools"`, `"model":"single-tool"`, 1)

	rec := postChat(t, h, body)

	var got struct {
		Choices []struct {
			Message struct {
				ToolCalls []seenCall `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	decodeJSON(t, rec, &got)
	if len(got.Choices) != 1 {
		t.Fatalf("应只有一个候选结果: %s", rec.Body)
	}
	checkToolCalls(t, got.Choices[0].Message.ToolCalls, []string{`{"city":"Paris"}`}, false)
	if got.Choices[0].FinishReason != "tool_calls" {
		t.Errorf("结束原因 = %q，期望 tool_calls", got.Choices[0].FinishReason)
	}
}

func TestChatCompletions_ToolCall_Stream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postChat(t, h, strings.TrimSuffix(toolBody, "}")+`,"stream":true}`)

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
	if !strings.Contains(got[0], `"delta":{"role":"assistant","content":"","refusal":null}`) {
		t.Errorf("第一条应带着角色: %s", got[0])
	}
	var calls []seenCall
	for _, line := range got[1:3] {
		c := decodeChunk(t, line)
		if len(c.Choices) != 1 || c.Choices[0].Delta.Content != nil || len(c.Choices[0].Delta.ToolCalls) != 1 || c.Choices[0].FinishReason != nil {
			t.Fatalf("工具调用的分片应只带一个工具调用（content 为 null），实际 %s", line)
		}
		calls = append(calls, c.Choices[0].Delta.ToolCalls[0])
	}
	// 每个调用一个分片，序号从 0 起接着排
	checkToolCalls(t, calls, []string{`{"city":"Paris"}`, `{"city":"Tokyo"}`}, true)
	finish := decodeChunk(t, got[3])
	if len(finish.Choices) != 1 || finish.Choices[0].FinishReason == nil || *finish.Choices[0].FinishReason != "tool_calls" {
		t.Errorf("倒数第二条的结束原因应是 tool_calls: %s", got[3])
	}
	if got[4] != "[DONE]" {
		t.Errorf("最后一条应是结束标记，实际 %q", got[4])
	}
}

// 模型调用工具之后，调用方把上一轮应答里的 assistant 消息和工具结果带回来：历史按上游的写法发出去，模型照着结果回答。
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

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200；响应: %s", rec.Code, rec.Body)
	}
	var got struct {
		Choices []struct {
			Message struct {
				Role    string  `json:"role"`
				Content *string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	decodeJSON(t, rec, &got)
	if len(got.Choices) != 1 || got.Choices[0].Message.Content == nil || *got.Choices[0].Message.Content != "巴黎 11 度，东京 5 度。" ||
		got.Choices[0].FinishReason != "stop" {
		t.Fatalf("模型照着工具结果回答时应是一段普通的文本，实际: %s", rec.Body)
	}

	// 上游那边：调用不带 id，参数是直接嵌在请求体里的对象；结果按调用的先后排好，带着被执行的工具名
	if messages, _ := f.request()["messages"].([]any); !sameJSON(t, messages, `[
		{"role":"user","content":"巴黎和东京的天气怎么样"},
		{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"city": "Paris"}}},{"function":{"name":"get_weather","arguments":{"city":"Tokyo"}}}]},
		{"role":"tool","content":"5 度","tool_name":"get_weather"},
		{"role":"tool","content":"11 度","tool_name":"get_weather"}]`) {
		t.Errorf("上游收到的消息不符合预期: %v", messages)
	}
}

func TestChatCompletions_ToolChoiceNone(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postChat(t, h, strings.TrimSuffix(toolBody, "}")+`,"tool_choice":"none"}`)

	var got struct {
		Choices []struct {
			Message struct {
				Content *string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	decodeJSON(t, rec, &got)
	// 工具定义不带给模型，模型也就不会调用工具
	if _, has := f.request()["tools"]; has {
		t.Errorf("tool_choice 为 none 时不应把工具带给上游，实际上游收到: %v", f.request()["tools"])
	}
	if len(got.Choices) != 1 || got.Choices[0].Message.Content == nil || got.Choices[0].FinishReason != "stop" {
		t.Errorf("应是一段普通的文本回答，实际: %s", rec.Body)
	}
}

// 调用方说了不许一次调用多个工具：模型发起了两个，只把第一个交给它。
func TestChatCompletions_ParallelToolCallsOff(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	body := strings.TrimSuffix(toolBody, "}") + `,"parallel_tool_calls":false}`

	t.Run("非流式", func(t *testing.T) {
		rec := postChat(t, h, body)

		var got struct {
			Choices []struct {
				Message struct {
					ToolCalls []seenCall `json:"tool_calls"`
				} `json:"message"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
		}
		decodeJSON(t, rec, &got)
		if len(got.Choices) != 1 {
			t.Fatalf("应只有一个候选结果: %s", rec.Body)
		}
		checkToolCalls(t, got.Choices[0].Message.ToolCalls, []string{`{"city":"Paris"}`}, false)
		if got.Choices[0].FinishReason != "tool_calls" {
			t.Errorf("结束原因 = %q，期望 tool_calls", got.Choices[0].FinishReason)
		}
	})

	t.Run("流式", func(t *testing.T) {
		rec := postChat(t, h, strings.TrimSuffix(body, "}")+`,"stream":true}`)

		got := sseData(t, rec)
		if len(got) != 4 {
			t.Fatalf("流里应有 4 条数据（角色、一个工具调用、结束原因、结束标记），实际 %d 条:\n%s", len(got), rec.Body)
		}
		c := decodeChunk(t, got[1])
		if len(c.Choices) != 1 {
			t.Fatalf("分片不符合预期: %s", got[1])
		}
		checkToolCalls(t, c.Choices[0].Delta.ToolCalls, []string{`{"city":"Paris"}`}, true)
		if !strings.Contains(got[2], `"finish_reason":"tool_calls"`) || got[3] != "[DONE]" {
			t.Errorf("流的收尾不符合预期: %s / %s", got[2], got[3])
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
	if !strings.Contains(rec.Body.String(), "does not support tools") {
		t.Errorf("说明里应带上上游的原话: %s", rec.Body)
	}
}
