package openai

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// toolBody 是一份带工具的对话请求：工具定义，加上一轮「模型调用工具、调用方回结果」的历史。
// 两条工具结果给出的先后故意和调用的先后相反：调用方靠 tool_call_id 对应，结果谁先谁后都行。
const toolBody = `{
	"model": "m",
	"messages": [
		{"role": "user", "content": "巴黎和东京的天气怎么样"},
		{"role": "assistant", "content": null, "tool_calls": [
			{"id": "call_a", "type": "function", "function": {"name": "get_weather", "arguments": "{\"city\": \"Paris\"}"}},
			{"id": "call_b", "type": "function", "function": {"name": "get_weather", "arguments": "{\"city\":\"Tokyo\",\"unit\":\"c\"}"}}
		]},
		{"role": "tool", "content": "11 度", "tool_call_id": "call_b"},
		{"role": "tool", "content": "5 度", "tool_call_id": "call_a"}
	],
	"tools": [{"type": "function", "function": {"name": "get_weather", "description": "查天气", "parameters": {"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}],
	"tool_choice": "auto",
	"parallel_tool_calls": false
}`

func TestDecodeChatRequest_Tools(t *testing.T) {
	req, err := DecodeChatRequest([]byte(toolBody))
	if err != nil {
		t.Fatalf("带工具的请求不应报错: %v", err)
	}

	wantMessages := []llm.Message{
		{Role: llm.RoleUser, Content: "巴黎和东京的天气怎么样"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
			{ID: "call_a", Name: "get_weather", Arguments: `{"city": "Paris"}`},
			{ID: "call_b", Name: "get_weather", Arguments: `{"city":"Tokyo","unit":"c"}`},
		}},
		// 工具结果按调用方给的先后保留；被执行的工具名按 tool_call_id 找到之后填上
		{Role: llm.RoleTool, Content: "11 度", ToolCallID: "call_b", Name: "get_weather"},
		{Role: llm.RoleTool, Content: "5 度", ToolCallID: "call_a", Name: "get_weather"},
	}
	wantTools := []llm.Tool{{
		Name: "get_weather", Description: "查天气",
		// 参数的 schema 原样保留
		Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`),
	}}
	if !reflect.DeepEqual(req.Messages, wantMessages) {
		t.Errorf("消息不符合预期:\n实际 %+v\n期望 %+v", req.Messages, wantMessages)
	}
	if !reflect.DeepEqual(req.Tools, wantTools) {
		t.Errorf("工具不符合预期:\n实际 %+v\n期望 %+v", req.Tools, wantTools)
	}
	if req.ParallelToolCalls == nil || *req.ParallelToolCalls {
		t.Errorf("parallel_tool_calls 为 false 时必须保留，实际 %v", req.ParallelToolCalls)
	}
}

func TestDecodeChatRequest_ToolVariants(t *testing.T) {
	const base = `"model":"m","messages":[{"role":"user","content":"hi"}]`
	const weather = `{"type":"function","function":{"name":"get_weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}`
	// called 是一轮完整的工具调用：模型调用了 get_time（没带 type、参数留空），调用方回了结果
	const called = `{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","function":{"name":"get_time","arguments":""}}]},` +
		`{"role":"tool","content":"12 点","tool_call_id":"call_1"}`
	tests := []struct {
		name  string
		body  string
		check func(t *testing.T, req *llm.ChatRequest)
	}{
		{
			// 不许调用工具：工具定义不带给模型
			"tool_choice 为 none",
			`{` + base + `,"tools":[` + weather + `],"tool_choice":"none"}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.Tools != nil {
					t.Errorf("tool_choice 为 none 时不应带上工具，实际 %+v", req.Tools)
				}
			},
		},
		{
			"tool_choice 为 none、也没给工具",
			`{` + base + `,"tool_choice":"none"}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.Tools != nil {
					t.Errorf("不应带上工具，实际 %+v", req.Tools)
				}
			},
		},
		{
			"工具是空数组",
			`{` + base + `,"tools":[]}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.Tools != nil {
					t.Errorf("空数组应视为没有工具，实际 %+v", req.Tools)
				}
			},
		},
		{
			"工具是 null",
			`{` + base + `,"tools":null}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.Tools != nil {
					t.Errorf("null 应视为没有工具，实际 %+v", req.Tools)
				}
			},
		},
		{
			"工具没有 parameters",
			`{` + base + `,"tools":[{"type":"function","function":{"name":"get_time","description":"现在几点"}}]}`,
			func(t *testing.T, req *llm.ChatRequest) {
				want := []llm.Tool{{Name: "get_time", Description: "现在几点"}}
				if !reflect.DeepEqual(req.Tools, want) {
					t.Errorf("工具 = %+v，期望 %+v", req.Tools, want)
				}
			},
		},
		{
			"工具的 strict 是 false",
			`{` + base + `,"tools":[{"type":"function","function":{"name":"get_time","strict":false}}]}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if len(req.Tools) != 1 || req.Tools[0].Name != "get_time" {
					t.Errorf("strict 为 false 是允许的，实际 %+v", req.Tools)
				}
			},
		},
		{
			"parallel_tool_calls 为 true",
			`{` + base + `,"parallel_tool_calls":true}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.ParallelToolCalls == nil || !*req.ParallelToolCalls {
					t.Errorf("parallel_tool_calls 应为 true，实际 %v", req.ParallelToolCalls)
				}
			},
		},
		{
			"tool_choice 是 null",
			`{` + base + `,"tool_choice":null}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.Tools != nil {
					t.Errorf("null 应视为没有设置，实际 %+v", req.Tools)
				}
			},
		},
		{
			"parallel_tool_calls 是 null",
			`{` + base + `,"parallel_tool_calls":null}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.ParallelToolCalls != nil {
					t.Errorf("null 应视为没有设置，实际 %v", *req.ParallelToolCalls)
				}
			},
		},
		{
			// 有的客户端把上一轮应答里的 assistant 消息原样带回来，里面这两个字段的值是 null
			"assistant 消息里 function_call 和 tool_calls 都是 null",
			`{"model":"m","messages":[{"role":"assistant","content":null,"function_call":null,"tool_calls":null},{"role":"user","content":"hi"}]}`,
			func(t *testing.T, req *llm.ChatRequest) {
				m := req.Messages[0]
				if m.Role != llm.RoleAssistant || m.Content != "" || m.ToolCalls != nil {
					t.Errorf("消息不符合预期: %+v", m)
				}
			},
		},
		{
			"工具调用没带 type、arguments 是空的",
			`{"model":"m","messages":[` + called + `]}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if len(req.Messages[0].ToolCalls) != 1 {
					t.Fatalf("没带 type 的工具调用应视为 function，实际 %+v", req.Messages[0].ToolCalls)
				}
				if got := req.Messages[0].ToolCalls[0].Arguments; got != "{}" {
					t.Errorf("空的 arguments 应当作没有参数（{}），实际 %q", got)
				}
				if got := req.Messages[1].Name; got != "get_time" {
					t.Errorf("工具结果应填上被执行的工具名，实际 %q", got)
				}
			},
		},
		{
			"工具调用的 arguments 没给",
			`{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_time"}}]},{"role":"tool","content":"12 点","tool_call_id":"call_1"}]}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if got := req.Messages[0].ToolCalls[0].Arguments; got != "{}" {
					t.Errorf("没给 arguments 应当作没有参数（{}），实际 %q", got)
				}
			},
		},
		{
			"工具结果是内容块数组",
			`{"model":"m","messages":[` +
				`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},` +
				`{"role":"tool","content":[{"type":"text","text":"11 "},{"type":"text","text":"度"}],"tool_call_id":"call_1"}]}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if got := req.Messages[1].Content; got != "11 度" {
					t.Errorf("内容块应拼成一段文本，实际 %q", got)
				}
			},
		},
		{
			// 被执行的工具名取自那一次调用，不是这一轮里的第一次
			"两次调用的结果先后颠倒",
			`{"model":"m","messages":[` +
				`{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"get_weather","arguments":"{}"}},{"id":"b","type":"function","function":{"name":"get_time","arguments":"{}"}}]},` +
				`{"role":"tool","content":"12 点","tool_call_id":"b"},{"role":"tool","content":"晴","tool_call_id":"a"}]}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.Messages[1].Name != "get_time" || req.Messages[2].Name != "get_weather" {
					t.Errorf("工具结果的工具名 = %q、%q，期望 get_time、get_weather", req.Messages[1].Name, req.Messages[2].Name)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := DecodeChatRequest([]byte(tt.body))
			if err != nil {
				t.Fatalf("不应报错: %v", err)
			}
			tt.check(t, req)
		})
	}
}

// fixToolCallIDs 把工具调用的编号换成按次序生成的固定值：call_1、call_2……测试结束后恢复。
func fixToolCallIDs(t *testing.T) {
	t.Helper()
	original := newToolCallID
	next := 0
	newToolCallID = func() string {
		next++
		return fmt.Sprintf("call_%d", next)
	}
	t.Cleanup(func() { newToolCallID = original })
}

func TestNewToolCallID(t *testing.T) {
	seen := make(map[string]bool, 200)
	for i := 0; i < 200; i++ {
		id := newToolCallID()
		// 写法照 OpenAI 的：call_ 加一串字母数字
		if !toolCallIDPattern.MatchString(id) {
			t.Fatalf("标识 %q 不符合 call_ 加 24 个字母数字的写法", id)
		}
		if seen[id] {
			t.Fatalf("标识重复: %q", id)
		}
		seen[id] = true
	}
}

var toolCallIDPattern = regexp.MustCompile(`^call_[a-z0-9]{24}$`)

func TestEncoder_Completion_ToolCalls(t *testing.T) {
	const head = `{"id":"chatcmpl-abc","object":"chat.completion","created":1700000000,"model":"m","system_fingerprint":"fp_ollama","choices":[{"index":0,`
	const tail = `"logprobs":null,"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`
	tests := []struct {
		name string
		res  llm.ChatResponse
		want string
	}{
		{
			// content 是 null、结束原因是 tool_calls，都是 OpenAI 的写法
			name: "模型只调用工具、一个字没说",
			res: llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{Name: "get_weather", Arguments: `{"city":"Paris"}`}},
				FinishReason: llm.FinishStop,
				Usage:        llm.Usage{PromptTokens: 122, CompletionTokens: 33, TotalTokens: 155},
			},
			want: head + `"message":{"role":"assistant","content":null,"refusal":null,` +
				`"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]},` +
				`"logprobs":null,"finish_reason":"tool_calls"}],` +
				`"usage":{"prompt_tokens":122,"completion_tokens":33,"total_tokens":155}}`,
		},
		{
			name: "模型一边说话一边调用工具",
			res: llm.ChatResponse{
				Content:      "我来查一下。",
				ToolCalls:    []llm.ToolCall{{Name: "get_weather", Arguments: `{"city":"Paris"}`}, {Name: "get_time", Arguments: ""}},
				FinishReason: llm.FinishStop,
			},
			want: head + `"message":{"role":"assistant","content":"我来查一下。","refusal":null,` +
				`"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}},` +
				`{"id":"call_2","type":"function","function":{"name":"get_time","arguments":"{}"}}]},` + tail,
		},
		{
			name: "上游给了标识时照用",
			res: llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{ID: "call_upstream", Name: "get_weather", Arguments: "{}"}},
				FinishReason: llm.FinishStop,
			},
			want: head + `"message":{"role":"assistant","content":null,"refusal":null,` +
				`"tool_calls":[{"id":"call_upstream","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},` + tail,
		},
		{
			// 话没说完就被长度上限截断了：结束原因如实写 length，不改成 tool_calls
			name: "调用工具时达到了长度上限",
			res: llm.ChatResponse{
				ToolCalls:    []llm.ToolCall{{Name: "get_weather", Arguments: "{}"}},
				FinishReason: llm.FinishLength,
			},
			want: head + `"message":{"role":"assistant","content":null,"refusal":null,` +
				`"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},` +
				`"logprobs":null,"finish_reason":"length"}],"usage":{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}}`,
		},
		{
			// 结束原因没给时按正常结束算，有工具调用就是 tool_calls
			name: "上游没给结束原因",
			res: llm.ChatResponse{
				ToolCalls: []llm.ToolCall{{Name: "get_weather", Arguments: "{}"}},
			},
			want: head + `"message":{"role":"assistant","content":null,"refusal":null,` +
				`"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},` + tail,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixToolCallIDs(t)
			e := &Encoder{ID: "chatcmpl-abc", Model: "m", Created: 1700000000, Fingerprint: "fp_ollama"}

			got, err := json.Marshal(e.Completion(&tt.res))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("编码结果不符合预期:\n实际 %s\n期望 %s", got, tt.want)
			}
		})
	}
}

func TestEncoder_Event_ToolCalls(t *testing.T) {
	const chunkHead = `{"id":"id","object":"chat.completion.chunk","created":7,"model":"m","system_fingerprint":"fp_ollama","choices":[`
	tests := []struct {
		name         string
		includeUsage bool
		events       []llm.StreamEvent
		want         []string // 每个 SSE 数据行的 data 内容，不含结束标记
	}{
		{
			// 上游把整轮的两个工具调用放在同一帧里：每个调用各成一个分片，序号接着排
			name:         "只有工具调用，并附带用量",
			includeUsage: true,
			events: []llm.StreamEvent{
				{ToolCalls: []llm.ToolCall{
					{Name: "get_weather", Arguments: `{"city":"Paris"}`},
					{Name: "get_time", Arguments: "{}"},
				}},
				{Done: true, FinishReason: llm.FinishStop, Usage: llm.Usage{PromptTokens: 237, CompletionTokens: 21, TotalTokens: 258}},
			},
			want: []string{
				chunkHead + `{"index":0,"delta":{"role":"assistant","content":"","refusal":null},"logprobs":null,"finish_reason":null}]}`,
				// 一次工具调用是一个完整的分片：序号、标识、工具名、参数都在里面，content 是 null
				chunkHead + `{"index":0,"delta":{"content":null,"refusal":null,"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]},"logprobs":null,"finish_reason":null}]}`,
				chunkHead + `{"index":0,"delta":{"content":null,"refusal":null,"tool_calls":[{"index":1,"id":"call_2","type":"function","function":{"name":"get_time","arguments":"{}"}}]},"logprobs":null,"finish_reason":null}]}`,
				chunkHead + `{"index":0,"delta":{"content":"","refusal":null},"logprobs":null,"finish_reason":"tool_calls"}]}`,
				chunkHead + `],"usage":{"prompt_tokens":237,"completion_tokens":21,"total_tokens":258}}`,
			},
		},
		{
			name: "一边说话一边调用工具",
			events: []llm.StreamEvent{
				{Delta: "我来"},
				{Delta: "查一下。"},
				{ToolCalls: []llm.ToolCall{{Name: "get_weather", Arguments: `{"city":"Paris"}`}}},
				{Done: true, FinishReason: llm.FinishStop},
			},
			want: []string{
				chunkHead + `{"index":0,"delta":{"role":"assistant","content":"","refusal":null},"logprobs":null,"finish_reason":null}]}`,
				chunkHead + `{"index":0,"delta":{"content":"我来","refusal":null},"logprobs":null,"finish_reason":null}]}`,
				chunkHead + `{"index":0,"delta":{"content":"查一下。","refusal":null},"logprobs":null,"finish_reason":null}]}`,
				chunkHead + `{"index":0,"delta":{"content":null,"refusal":null,"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}}]},"logprobs":null,"finish_reason":null}]}`,
				chunkHead + `{"index":0,"delta":{"content":"","refusal":null},"logprobs":null,"finish_reason":"tool_calls"}]}`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixToolCallIDs(t)
			e := &Encoder{ID: "id", Model: "m", Created: 7, Fingerprint: "fp_ollama", IncludeUsage: tt.includeUsage}
			var b strings.Builder

			for _, ev := range tt.events {
				if err := e.Event(&b, ev); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.Done(&b); err != nil {
				t.Fatal(err)
			}

			var got []string
			for _, line := range strings.Split(b.String(), "\n") {
				if line != "" {
					if !strings.HasPrefix(line, "data: ") {
						t.Fatalf("每一行都应该是 SSE 的数据行，实际 %q", line)
					}
					got = append(got, strings.TrimPrefix(line, "data: "))
				}
			}
			want := append(append([]string{}, tt.want...), "[DONE]")
			if !reflect.DeepEqual(got, want) {
				t.Errorf("流的内容不符合预期:\n实际:\n%s\n期望:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}
