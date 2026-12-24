package transform

import (
	"reflect"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

func msg(role llm.Role, content string) llm.Message {
	return llm.Message{Role: role, Content: content}
}

// roles 是请求里各条消息的角色序列，用来快速断言顺序。
func roles(req *llm.ChatRequest) []llm.Role {
	got := make([]llm.Role, len(req.Messages))
	for i, m := range req.Messages {
		got[i] = m.Role
	}
	return got
}

func TestApply(t *testing.T) {
	tests := []struct {
		name    string
		in      []llm.Message
		want    []llm.Message
		changes []string // 期望命中的规则，按顺序
	}{
		{
			name: "已经规范的请求不用动",
			in:   []llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "你好")},
			want: []llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "你好")},
		},
		{
			name: "没有 system 的请求不用动",
			in:   []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleAssistant, "你也好")},
			want: []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleAssistant, "你也好")},
		},
		{
			name:    "system 不在最前面：挪到最前面",
			in:      []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "再问一个")},
			want:    []llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "你好"), msg(llm.RoleUser, "再问一个")},
			changes: []string{"system-first"},
		},
		{
			name:    "多条 system 合并成一条，按出现顺序",
			in:      []llm.Message{msg(llm.RoleSystem, "一"), msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "二"), msg(llm.RoleSystem, "三"), msg(llm.RoleAssistant, "好")},
			want:    []llm.Message{msg(llm.RoleSystem, "一\n\n二\n\n三"), msg(llm.RoleUser, "你好"), msg(llm.RoleAssistant, "好")},
			changes: []string{"system-first"},
		},
		{
			name: "developer 先归一成 system，再一起合并",
			in:   []llm.Message{msg(llm.RoleDeveloper, "开发者的指令"), msg(llm.RoleSystem, "原有指令"), msg(llm.RoleUser, "你好")},
			want: []llm.Message{msg(llm.RoleSystem, "开发者的指令\n\n原有指令"), msg(llm.RoleUser, "你好")},
			changes: []string{
				"developer-to-system",
				"system-first",
			},
		},
		{
			name:    "只有一条 developer：归一后已经是最前面，不再合并",
			in:      []llm.Message{msg(llm.RoleDeveloper, "指令"), msg(llm.RoleUser, "你好")},
			want:    []llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "你好")},
			changes: []string{"developer-to-system"},
		},
		{
			name: "位置靠后的 developer 归一后也要挪到最前面",
			in:   []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleDeveloper, "补充指令"), msg(llm.RoleUser, "继续")},
			want: []llm.Message{msg(llm.RoleSystem, "补充指令"), msg(llm.RoleUser, "你好"), msg(llm.RoleUser, "继续")},
			changes: []string{
				"developer-to-system",
				"system-first",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &llm.ChatRequest{Messages: tt.in}

			changes := Apply(Context{}, req)

			if !reflect.DeepEqual(req.Messages, tt.want) {
				t.Errorf("转换结果不符合预期:\n实际 %+v\n期望 %+v", req.Messages, tt.want)
			}
			var got []string
			for _, c := range changes {
				got = append(got, c.Rule)
			}
			if !reflect.DeepEqual(got, tt.changes) {
				t.Errorf("命中的规则 = %v，期望 %v；改动记录 %+v", got, tt.changes, changes)
			}
			for _, c := range changes {
				if c.Detail == "" {
					t.Errorf("规则 %s 的改动记录缺少说明", c.Rule)
				}
			}
		})
	}
}

func TestApply_DoesNotTouchOtherFields(t *testing.T) {
	temp, maxTokens := 0.5, 100
	req := &llm.ChatRequest{
		Model:            "qwen2.5:7b",
		Messages:         []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")},
		Temperature:      &temp,
		MaxTokens:        &maxTokens,
		Stop:             []string{"。"},
		JSONMode:         true,
		Stream:           true,
		FrequencyPenalty: new(float64),
	}

	Apply(Context{ProviderType: "ollama", Model: "qwen2.5:7b"}, req)

	if req.Model != "qwen2.5:7b" || *req.Temperature != 0.5 || *req.MaxTokens != 100 || len(req.Stop) != 1 ||
		!req.JSONMode || !req.Stream || req.FrequencyPenalty == nil || *req.FrequencyPenalty != 0 {
		t.Errorf("转换规则不应改动消息以外的字段，实际 %+v", req)
	}
}

// TestApply_ReusesInputSlice 确认规则不会因为复用调用方的切片而悄悄改到别处的数据：
// 这是「就地修改请求」这个约定下容易出错的地方，所以明确测一下。
func TestApply_ReusesInputSlice(t *testing.T) {
	original := []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}
	req := &llm.ChatRequest{Messages: original}

	Apply(Context{}, req)

	if original[0].Role != llm.RoleUser || original[1].Role != llm.RoleSystem {
		t.Errorf("规则改动了调用方传入的切片，实际 %+v", original)
	}
}
