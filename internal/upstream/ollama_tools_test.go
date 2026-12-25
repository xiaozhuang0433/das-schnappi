package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// toolRequest 是一份带工具的对话请求：工具定义，加上一轮「模型调用工具、调用方回结果」的历史。
// 两条工具结果给出的先后故意和调用的先后相反。
func toolRequest(stream bool) *llm.ChatRequest {
	return &llm.ChatRequest{
		Model:  "llama3.2",
		Stream: stream,
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: "巴黎和东京的天气怎么样？"},
			{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
				{ID: "call_a", Name: "get_weather", Arguments: `{"city": "Paris"}`},
				{ID: "call_b", Name: "get_weather", Arguments: `{"city":"Tokyo","unit":"c"}`},
			}},
			{Role: llm.RoleTool, Content: "11 度", ToolCallID: "call_b", Name: "get_weather"},
			{Role: llm.RoleTool, Content: "5 度", ToolCallID: "call_a", Name: "get_weather"},
		},
		Tools: []llm.Tool{
			{
				Name: "get_weather", Description: "查天气",
				Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string","enum":["Paris","Tokyo"]}},"required":["city"]}`),
			},
			{Name: "get_time"},
		},
	}
}

func TestEncodeChatRequest_Tools(t *testing.T) {
	req := toolRequest(false)

	body, err := json.Marshal(encodeChatRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	for _, want := range []string{
		// 工具定义换成上游的写法：说明和参数的 schema 都在 function 里；没给 schema 的补上一个空对象
		`"tools":[{"type":"function","function":{"name":"get_weather","description":"查天气","parameters":{"type":"object","properties":{"city":{"type":"string","enum":["Paris","Tokyo"]}},"required":["city"]}}},` +
			`{"type":"function","function":{"name":"get_time","parameters":{"type":"object","properties":{}}}}]`,
		// 模型发起的调用不带 id；参数原本是装着对象的文本，这里取掉外面那层引号、把对象本身嵌进请求体
		// 工具结果按调用的先后排好，并带上被执行的工具名
		`"messages":[{"role":"user","content":"巴黎和东京的天气怎么样？"},` +
			`{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"city":"Paris"}}},{"function":{"name":"get_weather","arguments":{"city":"Tokyo","unit":"c"}}}]},` +
			`{"role":"tool","content":"5 度","tool_name":"get_weather"},{"role":"tool","content":"11 度","tool_name":"get_weather"}]`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("编码结果里应有 %s\n实际 %s", want, got)
		}
	}

	// 编码不改调用方那一份：结果还是调用方给的先后，调用里的 id 也还在
	if req.Messages[2].ToolCallID != "call_b" || req.Messages[3].ToolCallID != "call_a" ||
		req.Messages[1].ToolCalls[0].ID != "call_a" {
		t.Errorf("编码不应改动原来的消息，实际 %+v", req.Messages)
	}
}

func TestEncodeChatMessages_ToolResults(t *testing.T) {
	call := func(id, name string) llm.ToolCall { return llm.ToolCall{ID: id, Name: name, Arguments: "{}"} }
	result := func(id, name, content string) llm.Message {
		return llm.Message{Role: llm.RoleTool, Content: content, ToolCallID: id, Name: name}
	}
	tests := []struct {
		name string
		msgs []llm.Message
		want string
	}{
		{
			name: "模型一边说话一边调用工具",
			msgs: []llm.Message{
				{Role: llm.RoleAssistant, Content: "我查一下。", ToolCalls: []llm.ToolCall{call("a", "get_weather")}},
				result("a", "get_weather", "晴"),
			},
			want: `[{"role":"assistant","content":"我查一下。","tool_calls":[{"function":{"name":"get_weather","arguments":{}}}]},` +
				`{"role":"tool","content":"晴","tool_name":"get_weather"}]`,
		},
		{
			name: "两轮工具调用各自对应各自的结果",
			msgs: []llm.Message{
				{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{call("a", "get_weather"), call("b", "get_time")}},
				result("b", "get_time", "12 点"),
				result("a", "get_weather", "晴"),
				{Role: llm.RoleAssistant, Content: "晴，12 点。"},
				{Role: llm.RoleUser, Content: "东京呢？"},
				{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{call("c", "get_weather")}},
				result("c", "get_weather", "雨"),
			},
			want: `[{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{}}},{"function":{"name":"get_time","arguments":{}}}]},` +
				`{"role":"tool","content":"晴","tool_name":"get_weather"},{"role":"tool","content":"12 点","tool_name":"get_time"},` +
				`{"role":"assistant","content":"晴，12 点。"},{"role":"user","content":"东京呢？"},` +
				`{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{}}}]},` +
				`{"role":"tool","content":"雨","tool_name":"get_weather"}]`,
		},
		{
			// 入口协议不放这样的结果进来；适配器自己遇到时也不丢、不乱：对不上的排在最后
			name: "结果对不上这一轮的调用",
			msgs: []llm.Message{
				{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{call("a", "get_weather")}},
				result("x", "", "来历不明的结果"),
				result("a", "get_weather", "晴"),
			},
			want: `[{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{}}}]},` +
				`{"role":"tool","content":"晴","tool_name":"get_weather"},{"role":"tool","content":"来历不明的结果"}]`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := slices.Clone(tt.msgs)

			got, err := json.Marshal(encodeChatMessages(tt.msgs))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("编码结果不符合预期:\n实际 %s\n期望 %s", got, tt.want)
			}
			if !reflect.DeepEqual(tt.msgs, before) {
				t.Errorf("编码不应改动原来的消息，实际 %+v", tt.msgs)
			}
		})
	}
}

// toolCallReply 取自 Ollama 官方文档里带工具的非流式应答：模型只调用工具、一个字没说，参数是一个对象。
const toolCallReply = `{"model":"llama3.2","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_current_weather","arguments":{"format":"celsius","location":"Paris, FR"}}}]},"done_reason":"stop","done":true,"total_duration":885095291,"load_duration":3753500,"prompt_eval_count":122,"prompt_eval_duration":328493000,"eval_count":33,"eval_duration":552222000}`

// toolCallStream 是流式应答的写法：整轮的工具调用放在 done 之前单独的一帧里，之后不再重复；结束那一帧照例带着用量。
var toolCallStream = []string{
	`{"model":"mistral-small3.1","created_at":"2025-07-07T20:43:37.688511Z","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_current_weather","arguments":{"format":"celsius","city":"Paris PA"}}},{"function":{"name":"get_current_weather","arguments":{"format":"celsius","city":"Tokyo"}}}]},"done":false}`,
	`{"model":"mistral-small3.1","created_at":"2025-07-07T20:43:38.688511Z","message":{"role":"assistant","content":""},"done_reason":"stop","done":true,"total_duration":885095291,"load_duration":3753500,"prompt_eval_count":237,"prompt_eval_duration":328493000,"eval_count":21,"eval_duration":552222000}`,
}

func TestOllamaProvider_Chat_ToolCalls_NonStream(t *testing.T) {
	var gotBody []byte
	p, u := newChatProvider(t, func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		io.WriteString(w, toolCallReply)
	})
	emit, events := collect()

	if err := p.Chat(context.Background(), u, toolRequest(false), emit); err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}

	// 工具定义、模型发起的调用、工具结果都按上游的写法发出去了
	for _, want := range []string{`"tools":[`, `"tool_calls":[`, `"tool_name":"get_weather"`} {
		if !strings.Contains(string(gotBody), want) {
			t.Errorf("上游应收到 %s，实际请求体: %s", want, gotBody)
		}
	}
	want := []llm.StreamEvent{{
		// 参数从对象变成 JSON 文本；上游不给标识，留给入口协议去编
		ToolCalls: []llm.ToolCall{{Name: "get_current_weather", Arguments: `{"format":"celsius","location":"Paris, FR"}`}},
		Done:      true, FinishReason: llm.FinishStop,
		Usage: llm.Usage{PromptTokens: 122, CompletionTokens: 33, TotalTokens: 155},
	}}
	if got := events(); !reflect.DeepEqual(got, want) {
		t.Errorf("事件不符合预期:\n实际 %+v\n期望 %+v", got, want)
	}
}

func TestOllamaProvider_Chat_ToolCalls_Stream(t *testing.T) {
	p, u := newChatProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		for _, line := range toolCallStream {
			io.WriteString(w, line+"\n")
		}
	})
	emit, events := collect()

	if err := p.Chat(context.Background(), u, toolRequest(true), emit); err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}

	want := []llm.StreamEvent{
		{ToolCalls: []llm.ToolCall{
			{Name: "get_current_weather", Arguments: `{"format":"celsius","city":"Paris PA"}`},
			{Name: "get_current_weather", Arguments: `{"format":"celsius","city":"Tokyo"}`},
		}},
		{Done: true, FinishReason: llm.FinishStop, Usage: llm.Usage{PromptTokens: 237, CompletionTokens: 21, TotalTokens: 258}},
	}
	if got := events(); !reflect.DeepEqual(got, want) {
		t.Errorf("事件不符合预期:\n实际 %+v\n期望 %+v", got, want)
	}
}

func TestArgumentsObject(t *testing.T) {
	tests := []struct {
		name      string
		arguments string
		want      string
	}{
		{name: "原样嵌进请求体", arguments: `{"city":"Paris"}`, want: `{"city":"Paris"}`},
		{name: "两头的空白不在意", arguments: `  {"city":"Paris"}  `, want: `{"city":"Paris"}`},
		{name: "空的当作没有参数", arguments: `  `, want: `{}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(argumentsObject(tt.arguments)); got != tt.want {
				t.Errorf("argumentsObject() = %s，期望 %s", got, tt.want)
			}
		})
	}
}

func TestArgumentsText(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    string
		wantErr string
	}{
		{name: "对象", raw: `{"city":"Paris"}`, want: `{"city":"Paris"}`},
		// 只去掉空白，字段的先后不动
		{name: "对象里有空白", raw: `{"city": "Paris",  "unit": "c"}`, want: `{"city":"Paris","unit":"c"}`},
		{name: "嵌套的对象", raw: `{ "a": { "b": [ 1, 2 ] }, "c": true, "d": "北京" }`, want: `{"a":{"b":[1,2]},"c":true,"d":"北京"}`},
		{name: "字符串写法：取里面的内容", raw: `"{\"city\":\"Paris\"}"`, want: `{"city":"Paris"}`},
		{name: "字符串写法：内容两头有空白", raw: `" {\"city\": \"Paris\"} "`, want: `{"city":"Paris"}`},
		{name: "字符串写法：内容是空的", raw: `""`, want: `{}`},
		{name: "没给", raw: ``, want: `{}`},
		{name: "null", raw: `null`, want: `{}`},

		{name: "数组", raw: `[1,2]`, wantErr: "arguments 不是一个 JSON 对象"},
		{name: "数字", raw: `42`, wantErr: "arguments 不是一个 JSON 对象"},
		{name: "字符串里不是对象", raw: `"晴天"`, wantErr: "arguments 不是一个 JSON 对象"},
		{name: "字符串里是数组", raw: `"[1,2]"`, wantErr: "arguments 不是一个 JSON 对象"},
		{name: "长的说明被截短", raw: `[` + strings.Repeat("1,", 100) + `1]`, wantErr: "…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := argumentsText(json.RawMessage(tt.raw))

			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("期望报错（包含 %q），实际 %q", tt.wantErr, got)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("argumentsText() = %q, %v，期望 %q", got, err, tt.want)
			}
		})
	}
}

func TestOllamaProvider_Chat_ToolCallArgumentVariants(t *testing.T) {
	tests := []struct {
		name      string
		arguments string
		want      string
	}{
		{"对象", `{"city":"Paris"}`, `{"city":"Paris"}`},
		{"对象里有空白", `{"city": "Paris",  "unit": "c"}`, `{"city":"Paris","unit":"c"}`},
		{"个别版本给的是字符串", `"{\"city\":\"Paris\"}"`, `{"city":"Paris"}`},
		{"没给参数", ``, `{}`},
		{"参数是 null", `null`, `{}`},
	}
	for _, tt := range tests {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/流式=%v", tt.name, stream), func(t *testing.T) {
				// 上游没给 arguments 时这个字段整个不出现
				arguments := `,"arguments":` + tt.arguments
				if tt.arguments == "" {
					arguments = ""
				}
				message := `{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_current_weather"` + arguments + `}}]}`
				p, u := newChatProvider(t, func(w http.ResponseWriter, _ *http.Request) {
					if stream {
						io.WriteString(w, `{"model":"m","message":`+message+`,"done":false}`+"\n")
						io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":""},"done_reason":"stop","done":true}`+"\n")
						return
					}
					io.WriteString(w, `{"model":"m","message":`+message+`,"done_reason":"stop","done":true}`)
				})
				emit, events := collect()

				if err := p.Chat(context.Background(), u, &llm.ChatRequest{Model: "m", Stream: stream}, emit); err != nil {
					t.Fatalf("Chat() 报错: %v", err)
				}
				got := events()
				var calls []llm.ToolCall
				for _, ev := range got {
					calls = append(calls, ev.ToolCalls...)
				}
				if !reflect.DeepEqual(calls, []llm.ToolCall{{Name: "get_current_weather", Arguments: tt.want}}) {
					t.Errorf("工具调用 = %+v，期望参数 %q；事件 %+v", calls, tt.want, got)
				}
			})
		}
	}
}

// 这样的工具调用没法交给调用方执行：按应答格式不对处理，一个事件都不交出去。
func TestOllamaProvider_Chat_BadToolCalls(t *testing.T) {
	tests := []struct {
		name      string
		toolCalls string
		want      string
	}{
		{"没有工具名", `"tool_calls":[{"function":{"arguments":{"city":"Paris"}}}]`, "没有工具名"},
		{"参数不是 JSON 对象", `"tool_calls":[{"function":{"name":"get_current_weather","arguments":"晴天"}}]`, "arguments 不是一个 JSON 对象"},
		{"参数是数组", `"tool_calls":[{"function":{"name":"get_current_weather","arguments":[1,2]}}]`, "arguments 不是一个 JSON 对象"},
		{"第二个调用坏了", `"tool_calls":[{"function":{"name":"f","arguments":{}}},{"function":{"name":"","arguments":{}}}]`, "第 2 个工具调用没有工具名"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			message := `{"role":"assistant","content":"",` + tt.toolCalls + `}`
			p, u := newChatProvider(t, func(w http.ResponseWriter, _ *http.Request) {
				// 流式：这一帧之前先给了一段文字
				io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":"我查一下"},"done":false}`+"\n")
				io.WriteString(w, `{"model":"m","message":`+message+`,"done":false}`+"\n")
			})
			emit, events := collect()

			err := p.Chat(context.Background(), u, &llm.ChatRequest{Model: "m", Stream: true}, emit)

			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, ErrBadResponse) {
				t.Fatalf("应返回属于 ErrBadResponse 的 *Error，实际 %#v", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("说明应包含 %q，实际: %v", tt.want, err)
			}
			// 出错之前那段文字已经交出去了，坏掉的那一帧没有
			if got := events(); len(got) != 1 || got[0].Delta != "我查一下" {
				t.Errorf("出错前交出的事件 = %+v", got)
			}
		})
	}
}
