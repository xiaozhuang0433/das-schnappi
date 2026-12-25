package transform

import (
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// sample 是一组样本对：某个模型的请求进来，转换之后应该是什么样、命中哪些规则。
// 内置规则和模型家族的知识都靠样本对钉住：改动规则或识别规则时，这里应当最先报错。
type sample struct {
	name   string
	model  string
	family string
	in     []llm.Message
	want   []llm.Message
	rules  []string
}

var samples = []sample{
	// Qwen：只有第一条 system 算系统提示
	{
		name:   "Qwen：system 不在第一位时挪到最前面",
		model:  "qwen2.5:7b",
		family: "qwen",
		in:     []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "你是一个简洁的助手"), msg(llm.RoleUser, "讲个笑话")},
		want:   []llm.Message{msg(llm.RoleSystem, "你是一个简洁的助手"), msg(llm.RoleUser, "你好"), msg(llm.RoleUser, "讲个笑话")},
		rules:  []string{"system-first"},
	},
	{
		name:   "Qwen：多条 system 合并成一条",
		model:  "Qwen/Qwen3-8B",
		family: "qwen",
		in:     []llm.Message{msg(llm.RoleSystem, "用中文回答"), msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "回答要短")},
		want:   []llm.Message{msg(llm.RoleSystem, "用中文回答\n\n回答要短"), msg(llm.RoleUser, "你好")},
		rules:  []string{"system-first"},
	},
	{
		name:   "Qwen：developer 归一后一并置顶",
		model:  "qwq:32b",
		family: "qwen",
		in:     []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleDeveloper, "补充指令")},
		want:   []llm.Message{msg(llm.RoleSystem, "补充指令"), msg(llm.RoleUser, "你好")},
		rules:  []string{"developer-to-system", "system-first"},
	},
	{
		name:   "Qwen：模板接受连续的同角色消息，不合并",
		model:  "qwen2.5:7b",
		family: "qwen",
		in:     []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二"), msg(llm.RoleAssistant, "好")},
		want:   []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二"), msg(llm.RoleAssistant, "好")},
	},

	// Gemma：角色必须交替
	{
		name:   "Gemma：连续的 user 消息合并成一条",
		model:  "gemma3:4b",
		family: "gemma",
		in:     []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二"), msg(llm.RoleAssistant, "好")},
		want:   []llm.Message{msg(llm.RoleUser, "一\n\n二"), msg(llm.RoleAssistant, "好")},
		rules:  []string{"merge-same-role"},
	},
	{
		name:   "Gemma：先置顶 system，再合并连续的同角色消息",
		model:  "google/gemma-2-9b-it",
		family: "gemma",
		in:     []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "二"), msg(llm.RoleAssistant, "好"), msg(llm.RoleAssistant, "更好")},
		want:   []llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "一\n\n二"), msg(llm.RoleAssistant, "好\n\n更好")},
		rules:  []string{"system-first", "merge-same-role"},
	},

	// Mistral：角色必须交替
	{
		name:   "Mistral：三处连续的同角色消息各合并成一条",
		model:  "mistral-nemo",
		family: "mistral",
		in:     []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二"), msg(llm.RoleUser, "三"), msg(llm.RoleAssistant, "好"), msg(llm.RoleAssistant, "更好"), msg(llm.RoleUser, "再问")},
		want:   []llm.Message{msg(llm.RoleUser, "一\n\n二\n\n三"), msg(llm.RoleAssistant, "好\n\n更好"), msg(llm.RoleUser, "再问")},
		rules:  []string{"merge-same-role"},
	},
	{
		name:   "Mistral：合并时空的内容不留下多余的空行",
		model:  "mistral:7b",
		family: "mistral",
		in:     []llm.Message{msg(llm.RoleUser, ""), msg(llm.RoleUser, "二")},
		want:   []llm.Message{msg(llm.RoleUser, "二")},
		rules:  []string{"merge-same-role"},
	},

	{
		name:   "Mistral：工具结果和带工具调用的消息不参与合并，其余的照常合并",
		model:  "mistral-nemo",
		family: "mistral",
		in: []llm.Message{
			msg(llm.RoleUser, "巴黎的天气"), msg(llm.RoleUser, "东京的呢"),
			{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "a", Name: "get_weather", Arguments: `{"city":"Paris"}`}, {ID: "b", Name: "get_weather", Arguments: `{"city":"Tokyo"}`}}},
			{Role: llm.RoleTool, Content: "晴", ToolCallID: "a", Name: "get_weather"},
			{Role: llm.RoleTool, Content: "雨", ToolCallID: "b", Name: "get_weather"},
			msg(llm.RoleAssistant, "巴黎晴，东京雨。"),
			{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c", Name: "get_time", Arguments: "{}"}}},
			{Role: llm.RoleTool, Content: "12 点", ToolCallID: "c", Name: "get_time"},
			msg(llm.RoleUser, "谢谢"),
		},
		want: []llm.Message{
			msg(llm.RoleUser, "巴黎的天气\n\n东京的呢"),
			{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "a", Name: "get_weather", Arguments: `{"city":"Paris"}`}, {ID: "b", Name: "get_weather", Arguments: `{"city":"Tokyo"}`}}},
			{Role: llm.RoleTool, Content: "晴", ToolCallID: "a", Name: "get_weather"},
			{Role: llm.RoleTool, Content: "雨", ToolCallID: "b", Name: "get_weather"},
			msg(llm.RoleAssistant, "巴黎晴，东京雨。"),
			{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "c", Name: "get_time", Arguments: "{}"}}},
			{Role: llm.RoleTool, Content: "12 点", ToolCallID: "c", Name: "get_time"},
			msg(llm.RoleUser, "谢谢"),
		},
		rules: []string{"merge-same-role"},
	},

	// Llama 2：角色必须交替，system 只能是第一条
	{
		name:   "Llama 2：多条 system 合并置顶",
		model:  "llama2:7b",
		family: "llama2",
		in:     []llm.Message{msg(llm.RoleSystem, "一"), msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "二"), msg(llm.RoleUser, "再问")},
		want:   []llm.Message{msg(llm.RoleSystem, "一\n\n二"), msg(llm.RoleUser, "你好\n\n再问")},
		rules:  []string{"system-first", "merge-same-role"},
	},

	// Llama 3：只认第一条 system，但接受连续的同角色消息
	{
		name:   "Llama 3：system 置顶，连续的 user 消息保持原样",
		model:  "llama3.2:3b",
		family: "llama3",
		in:     []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "二")},
		want:   []llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")},
		rules:  []string{"system-first"},
	},

	// 认不出家族的模型：只用对全部模型生效的规则
	{
		name:   "认不出家族：仍然置顶 system",
		model:  "my-finetuned-model",
		family: "",
		in:     []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")},
		want:   []llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "你好")},
		rules:  []string{"system-first"},
	},
	{
		name:   "认不出家族：不合并连续的同角色消息",
		model:  "my-finetuned-model",
		family: "",
		in:     []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")},
		want:   []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")},
	},

	// 已经规范的请求：不管是什么模型都不动
	{
		name:   "Gemma：已经规范的请求不用动",
		model:  "gemma3:4b",
		family: "gemma",
		in:     []llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "你好")},
		want:   []llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "你好")},
	},
}

func TestSamples(t *testing.T) {
	tf := newTransformer(t, Config{})
	for _, s := range samples {
		t.Run(s.name, func(t *testing.T) {
			if got := tf.Family(s.model); got != s.family {
				t.Errorf("Family(%q) = %q，期望 %q", s.model, got, s.family)
			}
			req, ids, _ := run(t, tf, s.model, s.in)
			if !reflect.DeepEqual(req.Messages, s.want) {
				t.Errorf("转换结果不符合预期:\n实际 %+v\n期望 %+v", req.Messages, s.want)
			}
			if !reflect.DeepEqual(ids, s.rules) {
				t.Errorf("命中的规则 = %v，期望 %v", ids, s.rules)
			}
		})
	}
}

// 每条内置规则都至少有一组样本：没有样本的规则改坏了也没人知道。
func TestSamples_CoverEveryRule(t *testing.T) {
	for _, r := range BuiltinRules() {
		found := false
		for _, s := range samples {
			if contains(s.rules, r.ID) {
				found = true
			}
		}
		if !found {
			t.Errorf("规则 %s 没有样本", r.ID)
		}
	}
}

// 上面没有单独写样本的家族，各用它的第一个示例模型走一组通用样本：
// system 置顶照常生效；它们不属于要求角色交替的家族，连续的同角色消息保持原样。
func TestSamples_GenericFamilies(t *testing.T) {
	specific := []string{"qwen", "gemma", "mistral", "llama2", "llama3"}
	tf := newTransformer(t, Config{})
	for _, f := range Families() {
		if contains(specific, f.ID) {
			continue
		}
		t.Run(f.Title, func(t *testing.T) {
			model := f.Examples[0]
			if got := tf.Family(model); got != f.ID {
				t.Fatalf("Family(%q) = %q，期望 %q", model, got, f.ID)
			}
			req, ids, _ := run(t, tf, model, []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "二")})
			want := []llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}
			if !reflect.DeepEqual(req.Messages, want) {
				t.Errorf("转换结果不符合预期:\n实际 %+v\n期望 %+v", req.Messages, want)
			}
			if !reflect.DeepEqual(ids, []string{"system-first"}) {
				t.Errorf("命中的规则 = %v，期望 [system-first]", ids)
			}
		})
	}
}

func TestRecords(t *testing.T) {
	t.Run("最新的在前", func(t *testing.T) {
		r := NewRecords(10)
		r.Add(Record{RequestID: "a"})
		r.Add(Record{RequestID: "b"})
		got := r.List()
		if len(got) != 2 || got[0].RequestID != "b" || got[1].RequestID != "a" {
			t.Errorf("记录顺序不符合预期: %+v", got)
		}
	})

	t.Run("记下失败的原因", func(t *testing.T) {
		// 经路由转发时一次请求有好几个目标，各发往不同的上游：按请求 ID 和上游找到那一条
		r := NewRecords(10)
		r.Add(Record{RequestID: "REQ", Upstream: "a"})
		r.Add(Record{RequestID: "REQ", Upstream: "b"})

		r.Fail("REQ", "a", "连不上")

		got := r.List()
		if len(got) != 2 || got[0].Upstream != "b" || got[0].Error != "" || got[1].Upstream != "a" || got[1].Error != "连不上" {
			t.Errorf("只应在那一条上记下原因，实际 %+v", got)
		}
	})

	t.Run("找不到对应的记录时什么都不做", func(t *testing.T) {
		r := NewRecords(10)
		r.Add(Record{RequestID: "REQ", Upstream: "a"})

		r.Fail("别的请求", "a", "连不上")
		r.Fail("REQ", "c", "连不上")

		if got := r.List(); got[0].Error != "" {
			t.Errorf("不应改动记录，实际 %+v", got)
		}
	})

	t.Run("满了挤掉最旧的", func(t *testing.T) {
		r := NewRecords(2)
		for _, id := range []string{"a", "b", "c"} {
			r.Add(Record{RequestID: id})
		}
		got := r.List()
		if len(got) != 2 || got[0].RequestID != "c" || got[1].RequestID != "b" {
			t.Errorf("应只留最近的两条，实际 %+v", got)
		}
	})

	t.Run("没有给时间时用当前时间", func(t *testing.T) {
		r := NewRecords(1)
		before := time.Now()
		r.Add(Record{RequestID: "a"})
		at := r.List()[0].Time
		if at.Before(before) || at.After(time.Now()) {
			t.Errorf("时间应在添加前后之间，实际 %v", at)
		}
	})

	t.Run("返回的是副本", func(t *testing.T) {
		r := NewRecords(2)
		r.Add(Record{RequestID: "a"})
		got := r.List()
		got[0].RequestID = "改了"
		if again := r.List(); again[0].RequestID != "a" {
			t.Errorf("改返回值不应影响记录本身，实际 %+v", again)
		}
	})

	t.Run("容量不合法时至少留一条", func(t *testing.T) {
		r := NewRecords(0)
		r.Add(Record{RequestID: "a"})
		if got := r.List(); len(got) != 1 {
			t.Errorf("应保留 1 条，实际 %d", len(got))
		}
	})

	t.Run("并发读写", func(t *testing.T) {
		r := NewRecords(8)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 100; j++ {
					r.Add(Record{Changes: []Change{{Rule: "r", Detail: "d"}}})
					for _, rec := range r.List() {
						if len(rec.Changes) != 1 {
							t.Errorf("记录不完整: %+v", rec)
						}
					}
				}
			}()
		}
		wg.Wait()
		if got := r.List(); len(got) != 8 {
			t.Errorf("应保留 8 条，实际 %d", len(got))
		}
	})
}
