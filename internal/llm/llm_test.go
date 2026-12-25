package llm

import (
	"encoding/json"
	"reflect"
	"testing"
)

// Clone 之后的副本和原来那份互不影响：消息里的工具调用也是新的一份。
func TestClone_CopiesToolCalls(t *testing.T) {
	parallel := false
	req := &ChatRequest{
		Model: "m",
		Messages: []Message{
			{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "call_a", Name: "get_weather", Arguments: `{"city":"Paris"}`}}},
			{Role: RoleTool, Content: "11 度", ToolCallID: "call_a", Name: "get_weather"},
		},
		Tools:             []Tool{{Name: "get_weather", Parameters: json.RawMessage(`{"type":"object"}`)}},
		ParallelToolCalls: &parallel,
	}

	clone := req.Clone()

	if !reflect.DeepEqual(clone, req) {
		t.Fatalf("副本应和原来那份内容相同:\n实际 %+v\n期望 %+v", clone, req)
	}

	// 改副本：截掉消息、改工具调用、改工具列表，都不能动到原来那份
	clone.Messages[0].ToolCalls = clone.Messages[0].ToolCalls[:0]
	clone.Messages = clone.Messages[:1]
	clone.Tools = nil
	if len(req.Messages) != 2 ||
		!reflect.DeepEqual(req.Messages[0].ToolCalls, []ToolCall{{ID: "call_a", Name: "get_weather", Arguments: `{"city":"Paris"}`}}) ||
		req.Messages[1].Content != "11 度" || len(req.Tools) != 1 {
		t.Errorf("改副本动到了原来那份: %+v", req)
	}

	// 工具定义和采样参数不会被改，副本里照旧
	if len(clone.Tools) != 0 || clone.ParallelToolCalls == nil || *clone.ParallelToolCalls {
		t.Errorf("副本应保留 parallel_tool_calls 的取值: %+v", clone)
	}
}
