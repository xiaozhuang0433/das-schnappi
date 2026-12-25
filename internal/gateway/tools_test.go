package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// toolCallsReply 让假上游按 Ollama 的写法交出一轮工具调用（模型一次要查两个城市）：
// 非流式是一个完整的应答，流式是单独的一帧加上结束帧。
func toolCallsReply(w http.ResponseWriter, stream bool) {
	w.Header().Set("Content-Type", "application/json")
	const calls = `"tool_calls":[{"function":{"name":"get_weather","arguments":{"city":"Paris"}}},{"function":{"name":"get_weather","arguments":{"city":"Tokyo"}}}]`
	if !stream {
		fmt.Fprint(w, `{"message":{"role":"assistant","content":"",`+calls+`},"done_reason":"stop","done":true,"prompt_eval_count":3,"eval_count":2}`)
		return
	}
	fmt.Fprint(w, `{"message":{"role":"assistant","content":"",`+calls+`},"done":false}`+"\n")
	fmt.Fprint(w, `{"message":{"role":"assistant","content":""},"done_reason":"stop","done":true,"prompt_eval_count":3,"eval_count":2}`+"\n")
}

// 模型一次发起了两个工具调用。调用方没有限制时都交给它；说了不许并行时只把第一个交给它。
func TestChat_ParallelToolCalls(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		name     string
		parallel *bool
		want     []string // 交给调用方的工具调用各自的参数
	}{
		{"没有限制", nil, []string{`{"city":"Paris"}`, `{"city":"Tokyo"}`}},
		{"允许并行", &yes, []string{`{"city":"Paris"}`, `{"city":"Tokyo"}`}},
		{"不许并行", &no, []string{`{"city":"Paris"}`}},
	}
	for _, tt := range tests {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/流式=%v", tt.name, stream), func(t *testing.T) {
				f := newFakeChat(t, func(w http.ResponseWriter, _ *http.Request, seen chatSeen) { toolCallsReply(w, seen.Stream) }, "m")
				s, _ := newService(t, f.upstream("a"))
				var logs strings.Builder
				s.logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
				var got []llm.ToolCall

				req := &llm.ChatRequest{
					Model: "m", Stream: stream, ParallelToolCalls: tt.parallel,
					Messages: []llm.Message{{Role: llm.RoleUser, Content: "巴黎和东京的天气"}},
				}
				_, err := s.Chat(context.Background(), req, "", func(_ *Call, ev llm.StreamEvent) error {
					got = append(got, ev.ToolCalls...)
					return nil
				})
				if err != nil {
					t.Fatalf("Chat() 报错: %v", err)
				}

				var args []string
				for _, c := range got {
					args = append(args, c.Arguments)
				}
				if !reflect.DeepEqual(args, tt.want) {
					t.Errorf("交给调用方的工具调用 = %v，期望 %v", args, tt.want)
				}
				// 丢掉调用这件事要留下痕迹；没丢的时候不记
				if logged := strings.Contains(logs.String(), "只保留了第一个"); logged != (tt.parallel == &no) {
					t.Errorf("记日志 = %v，期望 %v；日志:\n%s", logged, tt.parallel == &no, logs.String())
				}
			})
		}
	}
}

// 对话里有工具调用和工具结果时，转换记录照常只记角色的序列。
func TestChat_RecordWithToolMessages(t *testing.T) {
	f := newFakeChat(t, nil, "m")
	s, _ := newService(t, f.upstream("a"))
	req := &llm.ChatRequest{Model: "m", Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "巴黎的天气"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "call_a", Name: "get_weather", Arguments: "{}"}}},
		{Role: llm.RoleTool, Content: "晴", ToolCallID: "call_a", Name: "get_weather"},
	}}

	if _, err := s.Chat(context.Background(), req, "", (&chatOutput{}).emit); err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	records := s.Records()
	if len(records) != 1 || records[0].Before != "user, assistant, tool" || records[0].After != "user, assistant, tool" {
		t.Errorf("转换记录应记下角色的序列，实际 %+v", records)
	}
}
