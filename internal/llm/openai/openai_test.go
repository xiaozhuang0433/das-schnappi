package openai

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

func f(v float64) *float64 { return &v }
func i(v int) *int         { return &v }

func TestDecodeChatRequest(t *testing.T) {
	body := `{
		"model": "qwen2.5:7b",
		"messages": [
			{"role": "system", "content": "你是助手"},
			{"role": "user", "content": "你好"},
			{"role": "user", "content": [{"type": "text", "text": "第一段"}, {"type": "text", "text": "第二段"}]},
			{"role": "assistant", "content": null}
		],
		"temperature": 0, "top_p": 0.9, "max_completion_tokens": 512, "stop": ["。", "！"],
		"seed": 42, "frequency_penalty": 0.5, "presence_penalty": null,
		"response_format": {"type": "json_object"}, "stream": true,
		"stream_options": {"include_usage": true}, "n": 1,
		"store": true, "user": "u-1", "metadata": {"a": 1}
	}`

	req, err := DecodeChatRequest([]byte(body))

	if err != nil {
		t.Fatalf("DecodeChatRequest() 报错: %v", err)
	}
	want := &llm.ChatRequest{
		Model: "qwen2.5:7b",
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "你是助手"},
			{Role: llm.RoleUser, Content: "你好"},
			{Role: llm.RoleUser, Content: "第一段第二段"},
			{Role: llm.RoleAssistant, Content: ""},
		},
		Temperature: f(0), TopP: f(0.9), MaxTokens: i(512), Stop: []string{"。", "！"}, Seed: i(42),
		FrequencyPenalty: f(0.5), JSONMode: true, Stream: true, IncludeUsage: true,
	}
	if *req.Temperature != 0 {
		t.Error("temperature 设为 0 时必须保留，不能和「没有设置」混淆")
	}
	got, _ := json.Marshal(req)
	exp, _ := json.Marshal(want)
	// 中间格式没有 JSON 标签，不能直接比较序列化结果，所以逐项比
	if req.Model != want.Model || !reflect.DeepEqual(req.Messages, want.Messages) || !eq(req.Temperature, want.Temperature) ||
		!eq(req.TopP, want.TopP) || !eq(req.MaxTokens, want.MaxTokens) || strings.Join(req.Stop, "") != strings.Join(want.Stop, "") ||
		!eq(req.Seed, want.Seed) || !eq(req.FrequencyPenalty, want.FrequencyPenalty) || req.PresencePenalty != nil ||
		!req.JSONMode || !req.Stream || !req.IncludeUsage {
		t.Errorf("解析结果不符合预期:\n实际 %s\n期望 %s", got, exp)
	}
}

// eq 比较两个可比较的指针指向的值；两个都是 nil 也算相等。
func eq[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func TestDecodeChatRequest_Minimal(t *testing.T) {
	req, err := DecodeChatRequest([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`))

	if err != nil {
		t.Fatalf("最小请求不应报错: %v", err)
	}
	// 没有设置的采样参数都保持 nil：交给上游用自己的默认值
	if req.Model != "m" || len(req.Messages) != 1 || req.Temperature != nil || req.TopP != nil || req.MaxTokens != nil ||
		req.Seed != nil || req.Stop != nil || req.FrequencyPenalty != nil || req.PresencePenalty != nil || req.JSONMode ||
		req.Stream || req.IncludeUsage {
		t.Errorf("没有设置的参数应保持零值，实际 %+v", req)
	}
}

func TestDecodeChatRequest_AcceptsVariants(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		check func(t *testing.T, req *llm.ChatRequest)
	}{
		{"旧的 max_tokens", `{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":10}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.MaxTokens == nil || *req.MaxTokens != 10 {
					t.Errorf("MaxTokens = %v，期望 10", req.MaxTokens)
				}
			}},
		{"max_tokens 为 0", `{"model":"m","messages":[{"role":"user","content":"hi"}],"max_tokens":0}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.MaxTokens == nil || *req.MaxTokens != 0 {
					t.Errorf("MaxTokens 设为 0 时必须保留，实际 %v", req.MaxTokens)
				}
			}},
		{"stop 是单个字符串", `{"model":"m","messages":[{"role":"user","content":"hi"}],"stop":"###"}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if len(req.Stop) != 1 || req.Stop[0] != "###" {
					t.Errorf("Stop = %v，期望 [###]", req.Stop)
				}
			}},
		{"stop 是空值", `{"model":"m","messages":[{"role":"user","content":"hi"}],"stop":""}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.Stop != nil {
					t.Errorf("空的 stop 应视为没有设置，实际 %v", req.Stop)
				}
			}},
		{"developer 角色", `{"model":"m","messages":[{"role":"developer","content":"指令"}]}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.Messages[0].Role != llm.RoleDeveloper {
					t.Errorf("developer 角色应原样进入中间格式，由转换规则处理，实际 %q", req.Messages[0].Role)
				}
			}},
		{"输出格式是 text", `{"model":"m","messages":[{"role":"user","content":"hi"}],"response_format":{"type":"text"}}`,
			func(t *testing.T, req *llm.ChatRequest) {
				if req.JSONMode {
					t.Error("text 格式不应开启 JSON 模式")
				}
			}},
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

// manyTools 是 129 个工具定义：比 OpenAI 规定的上限多一个。
var manyTools = `[` + strings.TrimSuffix(strings.Repeat(`{"type":"function","function":{"name":"f"}},`, 129), ",") + `]`

func TestDecodeChatRequest_Rejects(t *testing.T) {
	const base = `"model":"m","messages":[{"role":"user","content":"hi"}]`
	tests := []struct {
		name  string
		body  string
		want  string // 错误说明里应包含的内容
		param string
		code  string
	}{
		{"不是 JSON", `{model: m}`, "不是合法的 JSON", "", "invalid_json"},
		{"不是对象", `["model"]`, "必须是一个 JSON 对象", "", "invalid_json"},
		{"缺 model", `{"messages":[{"role":"user","content":"hi"}]}`, "必须提供 model", "model", ""},
		{"model 是空的", `{"model":"","messages":[{"role":"user","content":"hi"}]}`, "必须提供 model", "model", ""},
		{"缺 messages", `{"model":"m"}`, "必须提供 messages", "messages", ""},
		{"messages 是空的", `{"model":"m","messages":[]}`, "必须提供 messages", "messages", ""},
		{"参数名拼错", `{` + base + `,"temperautre":0.5}`, "无法识别的参数: temperautre", "temperautre", ""},
		{"参数类型不对", `{` + base + `,"temperature":"high"}`, "参数 temperature 的类型不对", "temperature", ""},
		{"消息里有函数调用", `{"model":"m","messages":[{"role":"assistant","content":null,"function_call":{"name":"f","arguments":"{}"}}]}`, "暂不支持函数调用相关的消息", "messages[0]", "unsupported"},
		// ---- 工具定义和 tool_choice ----
		{"工具定义没带 type", `{` + base + `,"tools":[{"function":{"name":"f"}}]}`, "工具定义必须带 type", "tools[0].type", ""},
		{"工具类型不是 function", `{` + base + `,"tools":[{"type":"web_search"}]}`, "暂不支持 function 之外的工具类型", "tools[0].type", "unsupported"},
		{"工具名不合法", `{` + base + `,"tools":[{"type":"function","function":{"name":"查 天气"}}]}`, "工具名只能由字母", "tools[0].function.name", ""},
		{"工具要求 strict", `{` + base + `,"tools":[{"type":"function","function":{"name":"f","strict":true}}]}`, "暂不支持 strict", "tools[0].function.strict", "unsupported"},
		{"工具的 parameters 不是对象", `{` + base + `,"tools":[{"type":"function","function":{"name":"f","parameters":[]}}]}`, "parameters 必须是一个 JSON 对象", "tools[0].function.parameters", ""},
		{"工具太多", `{` + base + `,"tools":` + manyTools + `}`, "工具最多 128 个", "tools", ""},
		{"tools 不是数组", `{` + base + `,"tools":{"type":"function"}}`, "参数 tools 必须是工具定义组成的数组", "tools", ""},
		{"tool_choice 是 required", `{` + base + `,"tool_choice":"required"}`, "暂不支持 tool_choice 为 required", "tool_choice", "unsupported"},
		{"tool_choice 指定了函数", `{` + base + `,"tool_choice":{"type":"function","function":{"name":"f"}}}`, "暂不支持用 tool_choice 指定函数", "tool_choice", "unsupported"},
		{"tool_choice 不认识", `{` + base + `,"tool_choice":"maybe"}`, "参数 tool_choice 必须是", "tool_choice", ""},
		{"tool_choice 不是字符串也不是对象", `{` + base + `,"tool_choice":42}`, "参数 tool_choice 必须是", "tool_choice", ""},
		{"tool_choice 指定函数但没写函数名", `{` + base + `,"tool_choice":{"type":"function"}}`, "参数 tool_choice 必须是", "tool_choice", ""},
		// ---- 消息里的工具调用和工具结果 ----
		{"不是 assistant 的消息带了 tool_calls", `{"model":"m","messages":[{"role":"user","content":"hi","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}}]}]}`, "只有 assistant 消息能带 tool_calls", "messages[0].tool_calls", ""},
		{"工具调用没带 id", `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","content":"结果","tool_call_id":"call_1"}]}`, "工具调用必须带 id", "messages[0].tool_calls[0].id", ""},
		{"工具调用的类型不是 function", `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"custom","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","content":"结果","tool_call_id":"call_1"}]}`, "暂不支持 function 之外的工具调用", "messages[0].tool_calls[0].type", "unsupported"},
		{"工具调用的 arguments 不是字符串", `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":{"a":1}}}]},{"role":"tool","content":"结果","tool_call_id":"call_1"}]}`, "arguments 必须是字符串", "messages[0].tool_calls[0].function.arguments", ""},
		{"工具调用的 arguments 不是 JSON 对象", `{"model":"m","messages":[{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"[1,2]"}}]},{"role":"tool","content":"结果","tool_call_id":"call_1"}]}`, "arguments 必须是一个 JSON 对象", "messages[0].tool_calls[0].function.arguments", ""},
		{"工具结果没带 tool_call_id", `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},{"role":"tool","content":"晴"}]}`, "工具结果必须带 tool_call_id", "messages[2].tool_call_id", ""},
		{"工具结果没有对应的调用", `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"tool","content":"结果","tool_call_id":"call_1"}]}`, "role 为 tool 的消息必须紧跟在带 tool_calls 的 assistant 消息后面", "messages[1]", ""},
		{"工具调用没有结果", `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{}"}}]}]}`, "还没有结果：get_weather", "messages", ""},
		{"工具调用之后接的不是工具结果", `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},{"role":"user","content":"继续"}]}`, "还没有结果：get_weather", "messages[2]", ""},
		{"两次调用只回了一条结果", `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{}"}},{"id":"call_2","type":"function","function":{"name":"get_time","arguments":"{}"}}]},{"role":"tool","content":"晴","tool_call_id":"call_1"},{"role":"user","content":"继续"}]}`, "还没有结果：get_time", "messages[3]", ""},
		{"工具结果对不上调用", `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},{"role":"tool","content":"晴","tool_call_id":"call_9"}]}`, "这条工具结果对应的调用不在前一条 assistant 消息的 tool_calls 里", "messages[2].tool_call_id", ""},
		{"同一次调用回了两条结果", `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},{"role":"tool","content":"晴","tool_call_id":"call_1"},{"role":"tool","content":"雨","tool_call_id":"call_1"}]}`, "同一次工具调用只能回一条结果", "messages[3].tool_call_id", ""},
		{"同一条消息里工具调用的 id 重复", `{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{}"}},{"id":"call_1","type":"function","function":{"name":"get_time","arguments":"{}"}}]},{"role":"tool","content":"晴","tool_call_id":"call_1"},{"role":"tool","content":"12 点","tool_call_id":"call_1"}]}`, "同一条 assistant 消息里，工具调用的 id 不能重复", "messages[1].tool_calls[1].id", ""},
		{"图片内容", `{"model":"m","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"x"}}]}]}`, "暂不支持 image_url", "messages[0].content", "unsupported"},
		{"角色不认识", `{"model":"m","messages":[{"role":"robot","content":"hi"}]}`, `当前是 "robot"`, "messages[0].role", ""},
		{"内容格式不对", `{"model":"m","messages":[{"role":"user","content":42}]}`, "内容必须是字符串", "messages[0].content", ""},
		{"要多个候选", `{` + base + `,"n":3}`, "n 只能是 1", "n", "unsupported"},
		{"要结构化输出", `{` + base + `,"response_format":{"type":"json_schema","json_schema":{"schema":{}}}}`, "暂不支持 json_schema", "response_format", "unsupported"},
		{"两个长度上限同时设置", `{` + base + `,"max_tokens":10,"max_completion_tokens":20}`, "不能同时设置", "max_tokens", ""}, // 字段按名字排序处理，后处理到的 max_tokens 报错
		{"长度是负数", `{` + base + `,"max_tokens":-1}`, "不能是负数", "max_tokens", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := DecodeChatRequest([]byte(tt.body))
			if err == nil {
				t.Fatalf("期望报错，实际解析出了 %+v", req)
			}
			var e *llm.Error
			if !errorsAs(err, &e) {
				t.Fatalf("应返回 *llm.Error，实际 %T: %v", err, err)
			}
			if e.Status != 400 || !strings.Contains(e.Message, tt.want) || e.Param != tt.param || e.Code != tt.code {
				t.Errorf("错误不符合预期:\n实际 status=%d param=%q code=%q %q\n期望 param=%q code=%q 包含 %q",
					e.Status, e.Param, e.Code, e.Message, tt.param, tt.code, tt.want)
			}
		})
	}
}

func errorsAs(err error, target **llm.Error) bool {
	e, ok := err.(*llm.Error)
	if ok {
		*target = e
	}
	return ok
}

func TestEncoder_Completion(t *testing.T) {
	e := &Encoder{ID: "chatcmpl-abc", Model: "m", Created: 1700000000, Fingerprint: "fp_ollama"}

	got, err := json.Marshal(e.Completion(&llm.ChatResponse{
		Content: "你好", FinishReason: llm.FinishStop, Usage: llm.Usage{PromptTokens: 5, CompletionTokens: 2, TotalTokens: 7},
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"id":"chatcmpl-abc","object":"chat.completion","created":1700000000,"model":"m","system_fingerprint":"fp_ollama",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"你好","refusal":null},"logprobs":null,"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":5,"completion_tokens":2,"total_tokens":7}}`
	if string(got) != want {
		t.Errorf("编码结果不符合预期:\n实际 %s\n期望 %s", got, want)
	}
}

func TestEncoder_Event(t *testing.T) {
	tests := []struct {
		name         string
		includeUsage bool
		events       []llm.StreamEvent
		want         []string // 每个 SSE 数据行的 data 内容
	}{
		{
			name: "普通的一次流",
			events: []llm.StreamEvent{
				{Delta: "你"},
				{Delta: "好"},
				{Done: true, FinishReason: llm.FinishStop, Usage: llm.Usage{PromptTokens: 3, CompletionTokens: 2, TotalTokens: 5}},
			},
			want: []string{
				`{"id":"id","object":"chat.completion.chunk","created":7,"model":"m","system_fingerprint":"fp_ollama","choices":[{"index":0,"delta":{"role":"assistant","content":"","refusal":null},"logprobs":null,"finish_reason":null}]}`,
				`{"id":"id","object":"chat.completion.chunk","created":7,"model":"m","system_fingerprint":"fp_ollama","choices":[{"index":0,"delta":{"content":"你","refusal":null},"logprobs":null,"finish_reason":null}]}`,
				`{"id":"id","object":"chat.completion.chunk","created":7,"model":"m","system_fingerprint":"fp_ollama","choices":[{"index":0,"delta":{"content":"好","refusal":null},"logprobs":null,"finish_reason":null}]}`,
				`{"id":"id","object":"chat.completion.chunk","created":7,"model":"m","system_fingerprint":"fp_ollama","choices":[{"index":0,"delta":{"content":"","refusal":null},"logprobs":null,"finish_reason":"stop"}]}`,
			},
		},
		{
			name:         "要求附带用量",
			includeUsage: true,
			events: []llm.StreamEvent{
				{Delta: "好"},
				{Done: true, FinishReason: llm.FinishLength, Usage: llm.Usage{PromptTokens: 3, CompletionTokens: 9, TotalTokens: 12}},
			},
			want: []string{
				`{"id":"id","object":"chat.completion.chunk","created":7,"model":"m","system_fingerprint":"fp_ollama","choices":[{"index":0,"delta":{"role":"assistant","content":"","refusal":null},"logprobs":null,"finish_reason":null}]}`,
				`{"id":"id","object":"chat.completion.chunk","created":7,"model":"m","system_fingerprint":"fp_ollama","choices":[{"index":0,"delta":{"content":"好","refusal":null},"logprobs":null,"finish_reason":null}]}`,
				`{"id":"id","object":"chat.completion.chunk","created":7,"model":"m","system_fingerprint":"fp_ollama","choices":[{"index":0,"delta":{"content":"","refusal":null},"logprobs":null,"finish_reason":"length"}]}`,
				`{"id":"id","object":"chat.completion.chunk","created":7,"model":"m","system_fingerprint":"fp_ollama","choices":[],"usage":{"prompt_tokens":3,"completion_tokens":9,"total_tokens":12}}`,
			},
		},
		{
			name: "上游一个字都没说就结束了",
			events: []llm.StreamEvent{
				{Done: true, FinishReason: llm.FinishStop},
			},
			want: []string{
				`{"id":"id","object":"chat.completion.chunk","created":7,"model":"m","system_fingerprint":"fp_ollama","choices":[{"index":0,"delta":{"role":"assistant","content":"","refusal":null},"logprobs":null,"finish_reason":null}]}`,
				`{"id":"id","object":"chat.completion.chunk","created":7,"model":"m","system_fingerprint":"fp_ollama","choices":[{"index":0,"delta":{"content":"","refusal":null},"logprobs":null,"finish_reason":"stop"}]}`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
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

			lines := strings.Split(strings.TrimSuffix(b.String(), "\n"), "\n")
			var got []string
			for _, line := range lines {
				if line == "" {
					continue
				}
				if !strings.HasPrefix(line, "data: ") {
					t.Fatalf("每一行都应该是 SSE 的数据行，实际 %q", line)
				}
				got = append(got, strings.TrimPrefix(line, "data: "))
			}
			want := append(append([]string{}, tt.want...), "[DONE]")
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("流的内容不符合预期:\n实际:\n%s\n期望:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

func TestErrorBody(t *testing.T) {
	status, body := ErrorBody(llm.NewError(404, llm.TypeInvalidRequest, "model_not_found", "找不到模型"))
	got, _ := json.Marshal(body)
	want := `{"error":{"message":"找不到模型","type":"invalid_request_error","param":null,"code":"model_not_found"}}`
	if status != 404 || string(got) != want {
		t.Errorf("不符合预期: status=%d %s", status, got)
	}

	// 参数名不为空时带上
	_, body = ErrorBody(llm.BadParameter("temperature", "类型不对"))
	got, _ = json.Marshal(body)
	if !strings.Contains(string(got), `"param":"temperature"`) {
		t.Errorf("应带上出问题的参数名: %s", got)
	}

	// 不是 *llm.Error 的错误不透出内部细节
	status, body = ErrorBody(errString("数据库密码是 123456"))
	got, _ = json.Marshal(body)
	if status != 500 || strings.Contains(string(got), "123456") {
		t.Errorf("内部错误不应透出细节: status=%d %s", status, got)
	}
}

type stringError string

func (e stringError) Error() string { return string(e) }

func errString(s string) error { return stringError(s) }
