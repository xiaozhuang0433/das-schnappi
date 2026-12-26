package openai

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// toolBody 是一份带工具的对话请求：工具定义、网关不认识的参数、历史里的工具调用和结果。
const toolBody = `{
	"model": "m",
	"messages": [
		{"role": "user", "content": [{"type": "text", "text": "巴黎的"}, {"type": "text", "text": "天气"}]},
		{"role": "assistant", "content": null, "reasoning_content": "想一想", "tool_calls": [
			{"id": "call_a", "type": "function", "function": {"name": "get_weather", "arguments": "{\"city\": \"Paris\"}"}}
		]},
		{"role": "tool", "tool_call_id": "call_a", "content": "晴"},
		{"role": "user", "content": [{"type": "text", "text": "看看这张图"}, {"type": "image_url", "image_url": {"url": "data:image/png;base64,…"}}]}
	],
	"tools": [{"type": "function", "function": {"name": "get_weather"}}],
	"tool_choice": "required",
	"reasoning_effort": "low",
	"some_future_param": {"x": [1, 2]},
	"stream": true
}`

func TestDecodeChatRequest(t *testing.T) {
	req, err := DecodeChatRequest([]byte(toolBody))
	if err != nil {
		t.Fatalf("DecodeChatRequest() 报错: %v", err)
	}

	if req.Model != "m" || !req.Stream {
		t.Errorf("model = %q，stream = %v", req.Model, req.Stream)
	}
	// 网关只看它要看的几样；工具定义、tool_choice、思考的档位、不认识的参数一概原样留着
	for _, key := range []string{"stream", "tools", "tool_choice", "reasoning_effort", "some_future_param"} {
		if _, ok := req.Fields[key]; !ok {
			t.Errorf("字段 %s 应原样留在 Fields 里", key)
		}
	}
	if string(req.Fields["tool_choice"]) != `"required"` || string(req.Fields["some_future_param"]) != `{"x": [1, 2]}` {
		t.Errorf("Fields 里的值应原样保留: %s %s", req.Fields["tool_choice"], req.Fields["some_future_param"])
	}

	want := []llm.Message{
		// 内容块里的文字拼成一段
		{Role: llm.RoleUser, Content: "巴黎的天气"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "call_a", Name: "get_weather", Arguments: `{"city": "Paris"}`}}},
		{Role: llm.RoleTool, Content: "晴", ToolCallID: "call_a", Name: "get_weather"},
		// 带图片的消息：文字照取，标记成网关不解释的
		{Role: llm.RoleUser, Content: "看看这张图", Opaque: true},
	}
	for i, w := range want {
		got := req.Messages[i]
		got.Raw = nil
		if !reflect.DeepEqual(got, w) {
			t.Errorf("第 %d 条消息 = %+v，期望 %+v", i+1, got, w)
		}
	}
	// messages 已经一条一条解出来了，不再整个留在 Fields 里
	if _, ok := req.Fields["messages"]; ok {
		t.Error("Fields 里不应再有 messages")
	}
	// 每条消息的原样写法都在
	if len(req.Messages) != 4 || !strings.Contains(compactJSON(t, req.Messages[1].Raw), `"reasoning_content":"想一想"`) ||
		!strings.Contains(compactJSON(t, req.Messages[3].Raw), `"image_url"`) {
		t.Errorf("消息的原样写法应留在 Raw 里: %+v", req.Messages)
	}
}

func TestDecodeChatRequest_Rejects(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		want  string // 错误说明里应包含的内容
		param string
		code  string
	}{
		{"不是 JSON", `{model: m}`, "不是合法的 JSON", "", "invalid_json"},
		{"请求体是空的", ``, "不是合法的 JSON", "", "invalid_json"},
		{"不是对象", `["m"]`, "必须是一个 JSON 对象", "", "invalid_json"},
		{"是 null", `null`, "必须是一个 JSON 对象", "", "invalid_json"},
		{"缺 model", `{"messages":[{"role":"user","content":"hi"}]}`, "必须提供 model", "model", ""},
		{"model 是空的", `{"model":"","messages":[{"role":"user","content":"hi"}]}`, "必须提供 model", "model", ""},
		{"model 的类型不对", `{"model":7,"messages":[{"role":"user","content":"hi"}]}`, "类型不对", "model", ""},
		{"缺 messages", `{"model":"m"}`, "必须提供 messages", "messages", ""},
		{"messages 是空的", `{"model":"m","messages":[]}`, "必须提供 messages", "messages", ""},
		{"messages 不是数组", `{"model":"m","messages":{"role":"user"}}`, "消息组成的数组", "messages", ""},
		{"消息不是对象", `{"model":"m","messages":["hi"]}`, "消息必须是 JSON 对象", "messages[0]", ""},
		{"消息没有 role", `{"model":"m","messages":[{"role":"user","content":"hi"},{"content":"hi"}]}`, "消息必须有 role", "messages[1].role", ""},
		{"content 是数字", `{"model":"m","messages":[{"role":"user","content":42}]}`, "content 必须是字符串", "messages[0].content", ""},
		{"stream 的类型不对", `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":"yes"}`, "参数 stream 的类型不对", "stream", ""},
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

// 网关不拦截工具历史：调用和结果对不上，交给上游去判断。
func TestDecodeChatRequest_DoesNotJudgeToolHistory(t *testing.T) {
	req, err := DecodeChatRequest([]byte(`{"model":"m","messages":[{"role":"user","content":"hi"},{"role":"tool","content":"没有对应的调用","tool_call_id":"call_9"}]}`))
	if err != nil {
		t.Fatalf("工具历史对不上时也应交给上游判断，实际报错: %v", err)
	}
	if req.Messages[1].ToolCallID != "call_9" || req.Messages[1].Name != "" {
		t.Errorf("工具结果 = %+v", req.Messages[1])
	}
}

// 规则没动过：messages 原样交出去，一个字节都不差；顶层只换了 model。
func TestEncodeChatRequest_Untouched(t *testing.T) {
	req, err := DecodeChatRequest([]byte(toolBody))
	if err != nil {
		t.Fatal(err)
	}

	got := EncodeChatRequest(req, "upstream-model")
	var out map[string]json.RawMessage
	if err := json.Unmarshal(got, &out); err != nil {
		t.Fatalf("编码结果不是 JSON: %v", err)
	}
	if string(out["model"]) != `"upstream-model"` {
		t.Errorf("model = %s，期望 upstream-model", out["model"])
	}
	// 网关不解释的字段，值的写法和调用方给的一样
	for _, key := range []string{"stream", "tools", "tool_choice", "reasoning_effort", "some_future_param"} {
		if string(out[key]) != string(req.Fields[key]) {
			t.Errorf("字段 %s = %s，期望 %s", key, out[key], req.Fields[key])
		}
	}
	var messages []json.RawMessage
	if err := json.Unmarshal(out["messages"], &messages); err != nil || len(messages) != 4 {
		t.Fatalf("messages = %s（%v）", out["messages"], err)
	}
	for i := range messages {
		// 消息里原有的缩进、换行、字段的先后、网关不认识的字段，都原样
		if string(messages[i]) != string(req.Messages[i].Raw) {
			t.Errorf("第 %d 条消息应原样交出去:\n实际 %s\n期望 %s", i+1, messages[i], req.Messages[i].Raw)
		}
	}
}

// 「原样」是一个字节都不改：编码器会改写的那些写法（<、>、& 的转义，值里的空白，很大的数）都要照抄。
func TestEncodeChatRequest_Verbatim(t *testing.T) {
	// n 超出了 float64 能精确表示的范围：解析成数再写回去就变了
	body := `{"model": "m", "messages": [{"role": "user", "content": "a < b && c > d", "weight": [1, 2], "n": 12345678901234567890}], "some_future_param": {"x": [1, 2], "y": "<>&\u2028"}, "stream": false}`
	req, err := DecodeChatRequest([]byte(body))
	if err != nil {
		t.Fatal(err)
	}

	got := string(EncodeChatRequest(req, "upstream"))

	want := `{"messages":[{"role": "user", "content": "a < b && c > d", "weight": [1, 2], "n": 12345678901234567890}],"model":"upstream","some_future_param":{"x": [1, 2], "y": "<>&\u2028"},"stream":false}`
	if got != want {
		t.Errorf("不符合预期:\n实际 %s\n期望 %s", got, want)
	}
}

// 不是从请求里解出来的请求（没有原样可依）：流式与否以中间格式为准。
func TestEncodeChatRequest_StreamFlag(t *testing.T) {
	req := &llm.ChatRequest{Model: "m", Stream: true, Fields: map[string]json.RawMessage{"stream": []byte(`false`)}}

	if got, want := string(EncodeChatRequest(req, "m")), `{"messages":[],"model":"m","stream":true}`; got != want {
		t.Errorf("不符合预期:\n实际 %s\n期望 %s", got, want)
	}
}

// 规则动了消息：只改被改的那个字段，这条消息里别的字段照旧。
func TestEncodeChatRequest_AfterRules(t *testing.T) {
	req, err := DecodeChatRequest([]byte(`{"model":"m","messages":[
		{"role":"developer","content":"指令","name":"dev-1","weight": [1, 2]},
		{"role":"system","content":"原有指令"},
		{"role":"user","content":"一"},
		{"role":"user","content":[{"type":"text","text":"二"}]},
		{"role":"user","content":"三"},
		{"role":"system"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	// 原来没有 content 的那条：有了内容要把字段补上
	last := req.Messages[5]
	last.Content = "<补上的>"
	// developer-to-system：只改角色
	req.Messages[0].Role = llm.RoleSystem
	// system-first：两条 system 合并成一条，内容并进排在最前的那条（就是刚改过角色的那条）
	req.Messages[0].Content = "指令\n\n原有指令"
	req.Messages = append(req.Messages[:1], req.Messages[2:]...)
	// merge-same-role：三条 user 合并成一条
	req.Messages[1].Content = "一\n\n二\n\n三"
	req.Messages = append(req.Messages[:2], last)

	got := string(EncodeChatRequest(req, "m"))

	// 字段的先后、没被改的字段都是原样
	// 成员之间的空白不留（只有值里面的原样）
	want := `{"messages":[{"role":"system","content":"指令\n\n原有指令","name":"dev-1","weight":[1, 2]},{"role":"user","content":"一\n\n二\n\n三"},{"role":"system","content":"<补上的>"}],"model":"m"}`
	if got != want {
		t.Errorf("不符合预期:\n实际 %s\n期望 %s", got, want)
	}
}

// 不是从请求里解出来的消息（没有原样可依）：按字段拼。
func TestEncodeChatRequest_BuiltMessage(t *testing.T) {
	req := &llm.ChatRequest{Model: "m", Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "你好"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "call_1", Name: "get_weather", Arguments: "{}"}}},
		{Role: llm.RoleTool, Content: "晴", ToolCallID: "call_1"},
	}}

	got := string(EncodeChatRequest(req, "m"))
	want := `{"messages":[{"content":"你好","role":"user"},{"role":"assistant","tool_calls":[{"function":{"arguments":"{}","name":"get_weather"},"id":"call_1","type":"function"}]},{"content":"晴","role":"tool","tool_call_id":"call_1"}],"model":"m"}`
	if got != want {
		t.Errorf("编码结果不符合预期:\n实际 %s\n期望 %s", got, want)
	}
}

func TestDecodeRelayRequest(t *testing.T) {
	// 向量：input 的各种写法都不解释
	for _, input := range []string{`"你好"`, `["你好","再见"]`, `[1212,318]`, `[[1212],[318]]`} {
		req, err := DecodeRelayRequest([]byte(`{"model":"embed:1b","input":`+input+`,"encoding_format":"base64","dimensions":256}`), llm.EndpointEmbeddings)
		if err != nil {
			t.Fatalf("input 为 %s 时不应报错: %v", input, err)
		}
		if req.Endpoint != llm.EndpointEmbeddings || req.Model != "embed:1b" || string(req.Fields["dimensions"]) != "256" ||
			string(req.Fields["encoding_format"]) != `"base64"` {
			t.Errorf("解析结果不符合预期: %+v", req)
		}
	}
	// 向量不是流式的：stream 原样带着，网关不看它，写成什么也不报错
	req, err := DecodeRelayRequest([]byte(`{"model":"embed:1b","input":"你好","stream":"yes"}`), llm.EndpointEmbeddings)
	if err != nil || req.Stream || string(req.Fields["stream"]) != `"yes"` {
		t.Errorf("向量请求不应解释 stream，实际 %+v, %v", req, err)
	}

	// 文本补全：看 stream，要求有 prompt；prompt 怎么写不解释
	for _, prompt := range []string{`"你好"`, `["a","b"]`, `[1212,318]`, `""`} {
		req, err := DecodeRelayRequest([]byte(`{"model":"m","prompt":`+prompt+`,"stream":true,"max_tokens":8}`), llm.EndpointCompletions)
		if err != nil {
			t.Fatalf("prompt 为 %s 时不应报错: %v", prompt, err)
		}
		if req.Endpoint != llm.EndpointCompletions || req.Model != "m" || !req.Stream || string(req.Fields["max_tokens"]) != "8" {
			t.Errorf("解析结果不符合预期: %+v", req)
		}
	}
	// 没写 stream 就是非流式
	req, err = DecodeRelayRequest([]byte(`{"model":"m","prompt":"你好"}`), llm.EndpointCompletions)
	if err != nil || req.Stream {
		t.Errorf("没写 stream 应是非流式，实际 %+v, %v", req, err)
	}

	// Responses：看 stream，要求有 input；input 是一段文字还是一串条目、instructions、tools 这些都不解释
	for _, input := range []string{`"你好"`, `[]`, `[{"type":"message","role":"user","content":"你好"}]`,
		`[{"type":"function_call_output","call_id":"call_a","output":"11 度"}]`} {
		body := `{"model":"m","input":` + input + `,"instructions":"请简短回答","stream":true,"tools":[{"type":"function","name":"f"}],"reasoning":{"effort":"low"}}`
		req, err := DecodeRelayRequest([]byte(body), llm.EndpointResponses)
		if err != nil {
			t.Fatalf("input 为 %s 时不应报错: %v", input, err)
		}
		if req.Endpoint != llm.EndpointResponses || req.Model != "m" || !req.Stream || string(req.Fields["instructions"]) != `"请简短回答"` ||
			len(req.Fields["tools"]) == 0 || string(req.Fields["reasoning"]) != `{"effort":"low"}` {
			t.Errorf("解析结果不符合预期: %+v", req)
		}
	}
	req, err = DecodeRelayRequest([]byte(`{"model":"m","input":"你好"}`), llm.EndpointResponses)
	if err != nil || req.Stream {
		t.Errorf("没写 stream 应是非流式，实际 %+v, %v", req, err)
	}

	// 重排：要求有 query 和 documents（至少一条）；top_n、return_documents 这些不解释。不是流式的接口，不看 stream
	for _, documents := range []string{`["巴黎是法国的首都","今天下雨了"]`, `[{"text":"巴黎是法国的首都"}]`} {
		req, err := DecodeRelayRequest([]byte(`{"model":"reranker","query":"什么是首都","documents":`+documents+`,"top_n":1,"return_documents":true,"stream":true}`), llm.EndpointRerank)
		if err != nil {
			t.Fatalf("documents 为 %s 时不应报错: %v", documents, err)
		}
		if req.Endpoint != llm.EndpointRerank || req.Model != "reranker" || req.Stream || string(req.Fields["top_n"]) != "1" ||
			string(req.Fields["return_documents"]) != "true" {
			t.Errorf("解析结果不符合预期: %+v", req)
		}
	}

	// 语音合成：要求有 input；voice、response_format、speed、stream_format 这些不解释。不看 stream（应答本来就是一段一段交的）
	req, err = DecodeRelayRequest([]byte(`{"model":"tts","input":"你好","voice":"alloy","response_format":"wav","speed": 1.0,"stream_format":"audio","stream":true}`), llm.EndpointSpeech)
	if err != nil {
		t.Fatalf("语音合成的请求不应报错: %v", err)
	}
	if req.Endpoint != llm.EndpointSpeech || req.Model != "tts" || req.Stream || req.Upload != nil ||
		string(req.Fields["voice"]) != `"alloy"` || string(req.Fields["speed"]) != "1.0" || string(req.Fields["stream"]) != "true" {
		t.Errorf("解析结果不符合预期: %+v", req)
	}

	tests := []struct {
		name     string
		endpoint llm.Endpoint
		body     string
		want     string
		param    string
	}{
		{"向量：不是 JSON", llm.EndpointEmbeddings, `{model: m}`, "不是合法的 JSON", ""},
		{"向量：不是对象", llm.EndpointEmbeddings, `["m"]`, "必须是一个 JSON 对象", ""},
		{"向量：缺 model", llm.EndpointEmbeddings, `{"input":"你好"}`, "必须提供 model", "model"},
		{"向量：model 不是字符串", llm.EndpointEmbeddings, `{"model":1,"input":"你好"}`, "参数 model 的类型不对", "model"},
		{"向量：缺 input", llm.EndpointEmbeddings, `{"model":"embed:1b"}`, "必须提供 input", "input"},
		{"向量：input 是 null", llm.EndpointEmbeddings, `{"model":"embed:1b","input":null}`, "必须提供 input", "input"},
		{"向量：input 是空数组", llm.EndpointEmbeddings, `{"model":"embed:1b","input":[]}`, "input 不能是空数组", "input"},

		{"补全：不是 JSON", llm.EndpointCompletions, `{model: m}`, "不是合法的 JSON", ""},
		{"补全：不是对象", llm.EndpointCompletions, `["m"]`, "必须是一个 JSON 对象", ""},
		{"补全：缺 model", llm.EndpointCompletions, `{"prompt":"你好"}`, "必须提供 model", "model"},
		{"补全：缺 prompt", llm.EndpointCompletions, `{"model":"m"}`, "必须提供 prompt", "prompt"},
		{"补全：prompt 是 null", llm.EndpointCompletions, `{"model":"m","prompt":null}`, "必须提供 prompt", "prompt"},
		{"补全：stream 的类型不对", llm.EndpointCompletions, `{"model":"m","prompt":"你好","stream":"yes"}`, "参数 stream 的类型不对", "stream"},

		{"Responses：不是 JSON", llm.EndpointResponses, `{model: m}`, "不是合法的 JSON", ""},
		{"Responses：不是对象", llm.EndpointResponses, `["m"]`, "必须是一个 JSON 对象", ""},
		{"Responses：缺 model", llm.EndpointResponses, `{"input":"你好"}`, "必须提供 model", "model"},
		{"Responses：缺 input", llm.EndpointResponses, `{"model":"m","instructions":"x"}`, "必须提供 input", "input"},
		{"Responses：input 是 null", llm.EndpointResponses, `{"model":"m","input":null}`, "必须提供 input", "input"},
		{"Responses：stream 的类型不对", llm.EndpointResponses, `{"model":"m","input":"你好","stream":1}`, "参数 stream 的类型不对", "stream"},

		{"重排：不是 JSON", llm.EndpointRerank, `{model: m}`, "不是合法的 JSON", ""},
		{"重排：缺 model", llm.EndpointRerank, `{"query":"q","documents":["a"]}`, "必须提供 model", "model"},
		{"重排：缺 query", llm.EndpointRerank, `{"model":"m","documents":["a"]}`, "必须提供 query", "query"},
		{"重排：query 不是字符串", llm.EndpointRerank, `{"model":"m","query":["q"],"documents":["a"]}`, "参数 query 的类型不对", "query"},
		{"重排：缺 documents", llm.EndpointRerank, `{"model":"m","query":"q"}`, "必须提供 documents，至少一条", "documents"},
		{"重排：documents 是空数组", llm.EndpointRerank, `{"model":"m","query":"q","documents":[]}`, "必须提供 documents，至少一条", "documents"},
		{"重排：documents 不是数组", llm.EndpointRerank, `{"model":"m","query":"q","documents":"a"}`, "必须提供 documents，至少一条", "documents"},

		{"语音合成：不是 JSON", llm.EndpointSpeech, `{model: m}`, "不是合法的 JSON", ""},
		{"语音合成：缺 model", llm.EndpointSpeech, `{"input":"你好"}`, "必须提供 model", "model"},
		{"语音合成：缺 input", llm.EndpointSpeech, `{"model":"m"}`, "必须提供 input", "input"},
		{"语音合成：input 是 null", llm.EndpointSpeech, `{"model":"m","input":null}`, "必须提供 input", "input"},
		{"语音合成：input 不是字符串", llm.EndpointSpeech, `{"model":"m","input":["你好"]}`, "参数 input 的类型不对", "input"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := DecodeRelayRequest([]byte(tt.body), tt.endpoint)
			if err == nil {
				t.Fatalf("期望报错，实际解析出了 %+v", req)
			}
			var e *llm.Error
			if !errorsAs(err, &e) || e.Status != 400 || !strings.Contains(e.Message, tt.want) || e.Param != tt.param {
				t.Errorf("错误不符合预期: %v", err)
			}
		})
	}
}

func TestRewriteModel(t *testing.T) {
	// 应答里嵌着的数值、数组原样保留，只动 model
	body := []byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"你好 <b> & c"},"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":0.5,"total_tokens":8}}`)

	// 只有 model 换了：字段的先后、空白都是原来的样子
	got := RewriteModel(body, "alias")
	want := `{"id":"chatcmpl-1","object":"chat.completion","model":"alias","choices":[{"index":0,"message":{"role":"assistant","content":"你好 <b> & c"},"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":0.5,"total_tokens":8}}`
	if string(got) != want {
		t.Errorf("不符合预期:\n实际 %s\n期望 %s", got, want)
	}

	// 流里的一行：data: 这个前缀和换行照旧
	line := []byte("data: {\"id\": \"chatcmpl-1\",  \"model\":  \"upstream-model\" , \"choices\": []}\n")
	if got, want := string(RewriteModel(line, "alias")), "data: {\"id\":\"chatcmpl-1\",\"model\":\"alias\",\"choices\":[]}\n"; got != want {
		t.Errorf("不符合预期:\n实际 %q\n期望 %q", got, want)
	}

	// 本来就是这个名字：一个字节都不动
	if got := RewriteModel(body, "upstream-model"); string(got) != string(body) {
		t.Errorf("模型名一样时不应改动，实际 %s", got)
	}
	// 没有 model 这个字段、不是 JSON 对象、JSON 没写完：都原样返回
	for _, same := range [][]byte{nil, []byte(`[DONE]`), []byte(`{"broken`), []byte(`"x"`),
		[]byte(`data: {"id":"chatcmpl-1","choices":[]}` + "\n"), []byte(`data: {"error":{"message":"x < y"}}` + "\n")} {
		if got := RewriteModel(same, "alias"); string(got) != string(same) {
			t.Errorf("%q 应原样返回，实际 %s", same, got)
		}
	}
}

func TestRewriteResponseModel(t *testing.T) {
	// 非流式的应答：模型名在顶层，和对话的应答一样换
	body := []byte(`{"id":"resp-1","object":"response","status":"completed","model":"upstream-model","output":[{"id":"msg-1","type":"message","content":[{"type":"output_text","text":"你好 <b> & c"}]}],"error":null,"usage":{"input_tokens":8,"output_tokens":0.5,"total_tokens":8}}`)
	want := `{"id":"resp-1","object":"response","status":"completed","model":"alias","output":[{"id":"msg-1","type":"message","content":[{"type":"output_text","text":"你好 <b> & c"}]}],"error":null,"usage":{"input_tokens":8,"output_tokens":0.5,"total_tokens":8}}`
	if got := string(RewriteResponseModel(body, "alias")); got != want {
		t.Errorf("非流式:\n实际 %s\n期望 %s", got, want)
	}

	// 流里的事件：模型名在 response 对象里面。event: 这一行、换行都照旧，response 里别的成员原样
	event := []byte("event: response.created\ndata: {\"type\": \"response.created\", \"sequence_number\": 0, \"response\": {\"id\": \"resp-1\", \"model\": \"upstream-model\", \"status\": \"in_progress\", \"error\": null}}\n")
	want = "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp-1\",\"model\":\"alias\",\"status\":\"in_progress\",\"error\":null}}\n"
	if got := string(RewriteResponseModel(event, "alias")); got != want {
		t.Errorf("流里的事件:\n实际 %q\n期望 %q", got, want)
	}

	// 没有 response 对象的事件（一段一段的文字）、event: 这一行本身：原样返回，不去动它
	for _, same := range [][]byte{
		[]byte("event: response.output_text.delta\n"),
		[]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"model: x\"}\n"),
		[]byte("\n"),
		nil, []byte(`data: [DONE]`), []byte(`{"broken`), []byte(`"x"`),
		// response 里的模型名本来就是这个名字
		[]byte(`{"type":"response.created","response":{"id":"resp-1","model":"alias"}}`),
	} {
		if got := RewriteResponseModel(same, "alias"); string(got) != string(same) {
			t.Errorf("%q 应原样返回，实际 %s", same, got)
		}
	}
	// 顶层没有 model、response 里才有：只换 response 里的
	got := string(RewriteResponseModel([]byte(`{"type":"response.completed","response":{"model":"upstream-model"}}`), "alias"))
	if want := `{"type":"response.completed","response":{"model":"alias"}}`; got != want {
		t.Errorf("不符合预期:\n实际 %s\n期望 %s", got, want)
	}
}

// Anthropic 的 Messages 也是「顶层一处、嵌套一处」的写法：流式时模型名在 message_start 事件的 message 对象里。
func TestRewriteNestedModel(t *testing.T) {
	body := []byte(`{"id":"msg-1","type":"message","role":"assistant","model":"upstream-model","content":[{"type":"text","text":"你好 <b> & c"}],"stop_reason":"end_turn"}`)
	want := `{"id":"msg-1","type":"message","role":"assistant","model":"alias","content":[{"type":"text","text":"你好 <b> & c"}],"stop_reason":"end_turn"}`
	if got := string(RewriteNestedModel(body, "message", "alias")); got != want {
		t.Errorf("非流式:\n实际 %s\n期望 %s", got, want)
	}

	event := []byte("event: message_start\ndata: {\"type\": \"message_start\", \"message\": {\"id\": \"msg-1\", \"model\": \"upstream-model\", \"content\": []}}\n")
	want = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg-1\",\"model\":\"alias\",\"content\":[]}}\n"
	if got := string(RewriteNestedModel(event, "message", "alias")); got != want {
		t.Errorf("流里的事件:\n实际 %q\n期望 %q", got, want)
	}

	// 没有 message 对象的事件、event: 这一行本身：原样返回，不去动它
	for _, same := range [][]byte{
		[]byte("event: content_block_delta\n"),
		[]byte(`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"model: x"}}`),
		[]byte(`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens": 3}}`),
		[]byte("\n"), nil, []byte(`{"broken`), []byte(`"x"`),
		// message 里的模型名本来就是这个名字
		[]byte(`{"type":"message_start","message":{"id":"msg-1","model":"alias"}}`),
	} {
		if got := RewriteNestedModel(same, "message", "alias"); string(got) != string(same) {
			t.Errorf("%q 应原样返回，实际 %s", same, got)
		}
	}
	// 顶层没有 model、message 里才有：只换 message 里的
	got := string(RewriteNestedModel([]byte(`{"type":"message_start","message":{"model":"upstream-model"}}`), "message", "alias"))
	if want := `{"type":"message_start","message":{"model":"alias"}}`; got != want {
		t.Errorf("不符合预期:\n实际 %s\n期望 %s", got, want)
	}
	// 两处都有时两处都换
	got = string(RewriteNestedModel([]byte(`{"type":"x","model":"upstream-model","message":{"model":"upstream-model"}}`), "message", "alias"))
	if want := `{"type":"x","model":"alias","message":{"model":"alias"}}`; got != want {
		t.Errorf("不符合预期:\n实际 %s\n期望 %s", got, want)
	}
}

func TestWriteResponsesStreamError(t *testing.T) {
	var b strings.Builder
	if err := WriteResponsesStreamError(&b, llm.NewError(502, llm.TypeUpstream, "upstream_error", "上游的流里是一个错误事件: 模型加载失败")); err != nil {
		t.Fatal(err)
	}
	want := "event: error\n" + `data: {"type":"error","code":"upstream_error","message":"上游的流里是一个错误事件: 模型加载失败","param":null}` + "\n\n"
	if b.String() != want {
		t.Errorf("不符合预期:\n实际 %q\n期望 %q", b.String(), want)
	}

	// 不是给调用方的错误：不把内部细节透出去
	b.Reset()
	_ = WriteResponsesStreamError(&b, errors.New("数据库密码是 123456"))
	if strings.Contains(b.String(), "123456") || !strings.Contains(b.String(), `"code":"internal_error"`) {
		t.Errorf("不符合预期: %q", b.String())
	}
}

func TestWriteStreamError(t *testing.T) {
	var b strings.Builder
	if err := WriteStreamError(&b, llm.NewError(502, llm.TypeUpstream, "upstream_bad_response", "断了")); err != nil {
		t.Fatal(err)
	}
	want := `data: {"error":{"message":"断了","type":"upstream_error","param":null,"code":"upstream_bad_response"}}` + "\n\n"
	if b.String() != want {
		t.Errorf("不符合预期:\n实际 %q\n期望 %q", b.String(), want)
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
	_, body = ErrorBody(llm.BadParameter("model", "必须提供 model"))
	got, _ = json.Marshal(body)
	if !strings.Contains(string(got), `"param":"model"`) {
		t.Errorf("应带上出问题的参数名: %s", got)
	}

	// 不是 *llm.Error 的错误不透出内部细节
	status, body = ErrorBody(errString("数据库密码是 123456"))
	got, _ = json.Marshal(body)
	if status != 500 || strings.Contains(string(got), "123456") {
		t.Errorf("内部错误不应透出细节: status=%d %s", status, got)
	}
}

func TestNewModelList(t *testing.T) {
	got, _ := json.Marshal(NewModelList([]Model{{ID: "a", OwnedBy: "u"}}))
	if want := `{"object":"list","data":[{"id":"a","object":"model","created":0,"owned_by":"u"}]}`; string(got) != want {
		t.Errorf("不符合预期: %s", got)
	}
	if got, _ := json.Marshal(NewModelList(nil)); string(got) != `{"object":"list","data":[]}` {
		t.Errorf("没有模型时 data 应是空数组: %s", got)
	}
}

// compactJSON 只去掉 JSON 里无关紧要的空白，字段的先后不动，用来比较两段写法是不是同一个值。
func compactJSON(t *testing.T, raw []byte) string {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		t.Fatalf("不是合法 JSON: %v（%s）", err, raw)
	}
	return out.String()
}

func errorsAs(err error, target **llm.Error) bool {
	e, ok := err.(*llm.Error)
	if ok {
		*target = e
	}
	return ok
}

type stringError string

func (e stringError) Error() string { return string(e) }

func errString(s string) error { return stringError(s) }
