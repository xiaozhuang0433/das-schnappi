package transform

import (
	"encoding/json"
	"reflect"
	"sync"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

func msg(role llm.Role, content string) llm.Message {
	return llm.Message{Role: role, Content: content}
}

// newTransformer 按配置建立一个转换器。
func newTransformer(t *testing.T, cfg Config) *Transformer {
	t.Helper()
	tf, err := New(cfg)
	if err != nil {
		t.Fatalf("New() 报错: %v", err)
	}
	return tf
}

// run 用指定的模型跑一遍转换，返回命中的规则和改动记录。
func run(t *testing.T, tf *Transformer, model string, messages []llm.Message) (*llm.ChatRequest, []string, []Change) {
	t.Helper()
	req := &llm.ChatRequest{Messages: messages}
	changes := tf.Apply(Context{Model: model}, req)
	var ids []string
	for _, c := range changes {
		ids = append(ids, c.Rule)
	}
	return req, ids, changes
}

// 用一个认不出家族的模型：这时只有对全部模型生效的规则会用到它身上。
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
		{
			name: "只有 system 的请求：多条合并成一条",
			in:   []llm.Message{msg(llm.RoleSystem, "一"), msg(llm.RoleSystem, "二")},
			want: []llm.Message{msg(llm.RoleSystem, "一\n\n二")},
			changes: []string{
				"system-first",
			},
		},
		{
			name: "合并时空的内容不留下多余的空行",
			in:   []llm.Message{msg(llm.RoleSystem, ""), msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令"), msg(llm.RoleSystem, "")},
			want: []llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "你好")},
			changes: []string{
				"system-first",
			},
		},
		{
			name: "认不出家族的模型不合并连续的同角色消息",
			in:   []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二"), msg(llm.RoleAssistant, "好")},
			want: []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二"), msg(llm.RoleAssistant, "好")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, ids, changes := run(t, newTransformer(t, Config{}), "", tt.in)

			if !reflect.DeepEqual(req.Messages, tt.want) {
				t.Errorf("转换结果不符合预期:\n实际 %+v\n期望 %+v", req.Messages, tt.want)
			}
			if !reflect.DeepEqual(ids, tt.changes) {
				t.Errorf("命中的规则 = %v，期望 %v；改动记录 %+v", ids, tt.changes, changes)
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
	// 请求里网关不解释的部分：规则只动 messages，别的一概不碰
	fields := map[string]json.RawMessage{
		"tools":            json.RawMessage(`[{"type":"function"}]`),
		"reasoning_effort": json.RawMessage(`"low"`),
		"stream":           json.RawMessage(`true`),
	}
	req := &llm.ChatRequest{
		Model:    "qwen2.5:7b",
		Messages: []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")},
		Stream:   true,
		Fields:   fields,
	}

	newTransformer(t, Config{}).Apply(Context{ProviderType: "ollama", Model: "qwen2.5:7b"}, req)

	if req.Model != "qwen2.5:7b" || !req.Stream || !reflect.DeepEqual(req.Fields, fields) {
		t.Errorf("转换规则不应改动消息以外的字段，实际 %+v", req)
	}
}

// 带图片这类网关不解释的内容的消息只挪位置，不和别的消息合并：合并只能并文字，并了就会把图片弄丢。
func TestApply_LeavesOpaqueMessagesAlone(t *testing.T) {
	opaque := func(role llm.Role, text string) llm.Message {
		return llm.Message{Role: role, Content: text, Opaque: true, Raw: json.RawMessage(`{"role":"` + string(role) + `","content":[{"type":"text","text":"` + text + `"},{"type":"image_url"}]}`)}
	}
	req := &llm.ChatRequest{Messages: []llm.Message{
		msg(llm.RoleUser, "一"),
		opaque(llm.RoleUser, "二"),
		opaque(llm.RoleUser, "三"),
		msg(llm.RoleUser, "四"),
		msg(llm.RoleAssistant, "好"),
	}}
	copyOf := append([]llm.Message(nil), req.Messages...)

	// 这一家要求角色交替
	changes := newTransformer(t, Config{}).Apply(Context{Model: "mistral-nemo"}, req)

	want := []llm.Message{msg(llm.RoleUser, "一"), opaque(llm.RoleUser, "二"), opaque(llm.RoleUser, "三"), msg(llm.RoleUser, "四"), msg(llm.RoleAssistant, "好")}
	if !reflect.DeepEqual(req.Messages, want) || len(changes) != 0 {
		t.Errorf("带图片的消息前后都不该合并:\n实际 %+v\n改动 %+v", req.Messages, changes)
	}
	for i := range copyOf {
		if !reflect.DeepEqual(req.Messages[i], copyOf[i]) {
			t.Errorf("第 %d 条消息被动过了: %+v", i+1, req.Messages[i])
		}
	}

	// 不带图片的两条相邻消息照常合并
	req = &llm.ChatRequest{Messages: []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二"), opaque(llm.RoleAssistant, "看图"), msg(llm.RoleAssistant, "好")}}
	newTransformer(t, Config{}).Apply(Context{Model: "mistral-nemo"}, req)
	want = []llm.Message{msg(llm.RoleUser, "一\n\n二"), opaque(llm.RoleAssistant, "看图"), msg(llm.RoleAssistant, "好")}
	if !reflect.DeepEqual(req.Messages, want) {
		t.Errorf("不符合预期:\n实际 %+v\n期望 %+v", req.Messages, want)
	}
}

// TestApply_ReusesInputSlice 确认规则不会因为复用调用方的切片而悄悄改到别处的数据：
// 这是「就地修改请求」这个约定下容易出错的地方，所以明确测一下。
func TestApply_ReusesInputSlice(t *testing.T) {
	tests := []struct {
		name  string
		model string
		in    []llm.Message
	}{
		{"system 置顶", "", []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}},
		{"连续同角色合并", "gemma3:4b", []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二"), msg(llm.RoleUser, "三")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// 故意多留几个空位：规则要是往 req.Messages[:0] 里写东西，就会写进调用方的切片
			in := make([]llm.Message, len(tt.in), len(tt.in)+3)
			copy(in, tt.in)
			original := append([]llm.Message(nil), in...)
			req := &llm.ChatRequest{Messages: in}

			changes := newTransformer(t, Config{}).Apply(Context{Model: tt.model}, req)

			if len(changes) == 0 {
				t.Fatalf("这个用例应当命中规则，否则测不出问题")
			}
			if !reflect.DeepEqual(in, original) {
				t.Errorf("规则改动了调用方传入的切片:\n实际 %+v\n期望 %+v", in, original)
			}
		})
	}
}

// TestApply_HitsOnlyCountRealChanges：命中次数只统计真正改动过请求的规则，试一试不计入。
func TestApply_HitsOnlyCountRealChanges(t *testing.T) {
	tf := newTransformer(t, Config{})
	apply := func(messages []llm.Message, inspect bool) {
		req := &llm.ChatRequest{Messages: messages}
		if inspect {
			tf.Inspect(Context{Model: "qwen2.5:7b"}, req)
			return
		}
		tf.Apply(Context{Model: "qwen2.5:7b"}, req)
	}

	hits := func() map[string]int64 {
		out := map[string]int64{}
		for _, r := range tf.Rules() {
			out[r.ID] = r.Hits
		}
		return out
	}

	apply([]llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "你好")}, false) // 没有改动
	apply([]llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}, true)  // 试一试，不计
	if got := hits(); !reflect.DeepEqual(got, map[string]int64{"developer-to-system": 0, "system-first": 0, "merge-same-role": 0}) {
		t.Fatalf("没有真实改动时命中次数应都是 0，实际 %v", got)
	}

	apply([]llm.Message{msg(llm.RoleDeveloper, "指令"), msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "补充")}, false)
	if got := hits(); !reflect.DeepEqual(got, map[string]int64{"developer-to-system": 1, "system-first": 1, "merge-same-role": 0}) {
		t.Errorf("改动过请求的两条规则应各计 1 次，实际 %v", got)
	}
}

// TestNew_RejectsUnknownReferences：配置里引用了不存在的规则或家族时，报错要指出是哪一个。
func TestNew_RejectsUnknownReferences(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{
			name: "规则标识写错",
			cfg:  Config{Rules: map[string]RuleConfig{"system-frist": {Disabled: true}}},
			want: `transform.rules: 没有标识为 "system-frist" 的规则，内置的规则有 developer-to-system、system-first、merge-same-role`,
		},
		{
			name: "家族标识写错",
			cfg:  Config{Families: map[string][]string{"qwen3": {"x"}}},
			want: `transform.families: 没有标识为 "qwen3" 的模型家族，内置的家族有 `,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.cfg)
			if err == nil {
				t.Fatalf("期望报错，实际没有")
			}
			if len(err.Error()) < len(tt.want) || err.Error()[:len(tt.want)] != tt.want {
				t.Errorf("错误应以 %q 开头，实际: %v", tt.want, err)
			}
		})
	}
}

// 配置可以在内置规则的基础上关闭规则、增减生效的模型、把自己的模型归到某个家族。
func TestConfig(t *testing.T) {
	type step struct {
		model string
		in    []llm.Message
		want  []llm.Message
		rules []string
	}
	tests := []struct {
		name  string
		cfg   Config
		steps []step
	}{
		{
			name: "关闭一条规则",
			cfg:  Config{Rules: map[string]RuleConfig{"system-first": {Disabled: true}}},
			steps: []step{
				// 规则关掉之后，Qwen 的请求原样放过去
				{"qwen2.5:7b", []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}, []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}, nil},
			},
		},
		{
			name: "把规则追加给自己的模型",
			cfg:  Config{Rules: map[string]RuleConfig{"merge-same-role": {Models: []string{"acme-chat*", " my-chat "}}}},
			steps: []step{
				{"acme-chat-v2", []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, []llm.Message{msg(llm.RoleUser, "一\n\n二")}, []string{"merge-same-role"}},
				{"ACME-CHAT", []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, []llm.Message{msg(llm.RoleUser, "一\n\n二")}, []string{"merge-same-role"}},
				{"my-chat", []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, []llm.Message{msg(llm.RoleUser, "一\n\n二")}, []string{"merge-same-role"}},
				// 别的模型不受影响
				{"other-chat", []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, nil},
			},
		},
		{
			name: "把某个模型从规则里排除",
			cfg:  Config{Rules: map[string]RuleConfig{"system-first": {Except: []string{"qwen*"}}}},
			steps: []step{
				{"qwen2.5:7b", []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}, []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}, nil},
				{"Qwen/Qwen3-8B", []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}, []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}, nil},
				{"llama3.2:3b", []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}, []llm.Message{msg(llm.RoleSystem, "指令"), msg(llm.RoleUser, "你好")}, []string{"system-first"}},
			},
		},
		{
			name: "排除优先于追加",
			cfg:  Config{Rules: map[string]RuleConfig{"merge-same-role": {Models: []string{"acme-*"}, Except: []string{"acme-chat-v1"}}}},
			steps: []step{
				{"acme-chat-v1", []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, nil},
				{"acme-chat-v2", []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, []llm.Message{msg(llm.RoleUser, "一\n\n二")}, []string{"merge-same-role"}},
			},
		},
		{
			name: "把自己的模型归到某个家族",
			cfg:  Config{Families: map[string][]string{"gemma": {"ACME-Chat*", "acme/assistant-v2"}}},
			steps: []step{
				// 归进 gemma 之后，gemma 的规则都用到它身上
				{"acme-chat-v2", []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, []llm.Message{msg(llm.RoleUser, "一\n\n二")}, []string{"merge-same-role"}},
				{"ACME/Assistant-V2", []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, []llm.Message{msg(llm.RoleUser, "一\n\n二")}, []string{"merge-same-role"}},
				{"acme-other", []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, nil},
			},
		},
		{
			name: "配置归进去的模型优先于内置的识别规则",
			cfg:  Config{Families: map[string][]string{"qwen": {"acme-gemma-v1"}}},
			steps: []step{
				// 名字看着像 gemma，配置说它是 qwen：不合并连续的同角色消息
				{"acme-gemma-v1", []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}, nil},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tf := newTransformer(t, tt.cfg)
			for i, s := range tt.steps {
				req, ids, _ := run(t, tf, s.model, s.in)
				if !reflect.DeepEqual(req.Messages, s.want) {
					t.Errorf("第 %d 步（模型 %s）的转换结果不符合预期:\n实际 %+v\n期望 %+v", i+1, s.model, req.Messages, s.want)
				}
				if !reflect.DeepEqual(ids, s.rules) {
					t.Errorf("第 %d 步（模型 %s）命中的规则 = %v，期望 %v", i+1, s.model, ids, s.rules)
				}
			}
		})
	}
}

// 规则对外要有完整的说明，并如实反映配置。
func TestRules(t *testing.T) {
	t.Run("默认状态", func(t *testing.T) {
		rules := newTransformer(t, Config{}).Rules()
		if len(rules) != 3 {
			t.Fatalf("应有 3 条内置规则，实际 %d", len(rules))
		}
		var ids []string
		for _, r := range rules {
			ids = append(ids, r.ID)
			if r.Title == "" || r.Description == "" || r.Why == "" {
				t.Errorf("规则 %s 缺少说明: %+v", r.ID, r)
			}
			if !r.Enabled || r.Configured || r.Hits != 0 || r.Models != nil || r.Except != nil {
				t.Errorf("没有配置时规则 %s 应是启用、未被改写、没命中过，实际 %+v", r.ID, r)
			}
		}
		if want := []string{"developer-to-system", "system-first", "merge-same-role"}; !reflect.DeepEqual(ids, want) {
			t.Errorf("规则的顺序 = %v，期望 %v", ids, want)
		}
		if rules[0].Families != nil || rules[1].Families != nil {
			t.Errorf("前两条规则应对全部模型生效，实际 %v / %v", rules[0].Families, rules[1].Families)
		}
		if want := []string{"llama2", "gemma", "mistral"}; !reflect.DeepEqual(rules[2].Families, want) {
			t.Errorf("连续同角色合并的生效范围 = %v，期望 %v", rules[2].Families, want)
		}
	})

	t.Run("反映配置", func(t *testing.T) {
		tf := newTransformer(t, Config{Rules: map[string]RuleConfig{
			"merge-same-role": {Models: []string{"acme-*", " "}, Except: []string{"acme-v1"}},
			"system-first":    {Disabled: true},
		}})
		var merge, systemFirst RuleInfo
		for _, r := range tf.Rules() {
			switch r.ID {
			case "merge-same-role":
				merge = r
			case "system-first":
				systemFirst = r
			}
		}
		if !merge.Enabled || !merge.Configured || !reflect.DeepEqual(merge.Models, []string{"acme-*"}) || !reflect.DeepEqual(merge.Except, []string{"acme-v1"}) {
			t.Errorf("应带上配置里的追加和排除，实际 %+v", merge)
		}
		if systemFirst.Enabled || !systemFirst.Configured {
			t.Errorf("被关闭的规则应显示为未启用、已被改写，实际 %+v", systemFirst)
		}
	})
}

// 每个家族都有说明和示例，规则引用的家族都存在，家族名下的规则和规则的生效范围对得上。
func TestFamilies(t *testing.T) {
	tf := newTransformer(t, Config{Families: map[string][]string{"gemma": {"acme-chat*"}}})
	infos := tf.Families()

	if len(infos) != len(Families()) {
		t.Fatalf("应返回 %d 个家族，实际 %d", len(Families()), len(infos))
	}
	referenced := map[string]bool{}
	for _, r := range BuiltinRules() {
		for _, id := range r.Families {
			referenced[id] = true
		}
	}
	seen := map[string]bool{}
	for _, f := range infos {
		seen[f.ID] = true
		if f.ID == "" || f.Title == "" || f.Source == "" || f.Note == "" || f.Pattern == nil || len(f.Examples) == 0 {
			t.Errorf("家族 %+v 的说明不完整", f.Family)
		}
		for _, r := range tf.Rules() {
			want := len(r.Families) == 0 || contains(r.Families, f.ID)
			if got := contains(f.Rules, r.ID); got != want {
				t.Errorf("家族 %s 用不用得上规则 %s = %v，期望 %v", f.ID, r.ID, got, want)
			}
		}
		// qwen 是这次需求的由来：system 置顶必须用到它身上
		if f.ID == "qwen" && !contains(f.Rules, "system-first") {
			t.Errorf("qwen 家族应会用上 system-first，实际 %v", f.Rules)
		}
	}
	if f := infos[indexOf(infos, "gemma")]; !reflect.DeepEqual(f.Custom, []string{"acme-chat*"}) {
		t.Errorf("应带上配置里归到这个家族的模型，实际 %v", f.Custom)
	}
	if f := infos[indexOf(infos, "qwen")]; f.Custom != nil {
		t.Errorf("没有配置归入的家族不应有 Custom，实际 %v", f.Custom)
	}
	for id := range referenced {
		if !seen[id] {
			t.Errorf("规则引用了不存在的家族 %q", id)
		}
	}
}

// Rules 把消息的角色序列拼成一行；没有消息时是空串。
func TestRoles(t *testing.T) {
	tests := []struct {
		in   []llm.Message
		want string
	}{
		{nil, ""},
		{[]llm.Message{msg(llm.RoleSystem, "a"), msg(llm.RoleUser, "b")}, "system, user"},
	}
	for _, tt := range tests {
		if got := Roles(tt.in); got != tt.want {
			t.Errorf("Roles(%v) = %q，期望 %q", tt.in, got, tt.want)
		}
	}
}

func contains(list []string, item string) bool {
	for _, s := range list {
		if s == item {
			return true
		}
	}
	return false
}

func indexOf(list []FamilyInfo, id string) int {
	for i, f := range list {
		if f.ID == id {
			return i
		}
	}
	return -1
}

// 并发调用不出问题：转换器在多个请求之间共享。
func TestTransformer_Concurrent(t *testing.T) {
	tf := newTransformer(t, Config{})
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				req := &llm.ChatRequest{Messages: []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleDeveloper, "指令"), msg(llm.RoleUser, "二")}}
				tf.Apply(Context{Model: "gemma3:4b"}, req)
				tf.Rules()
				tf.Families()
			}
		}()
	}
	wg.Wait()

	for _, r := range tf.Rules() {
		if want := int64(32 * 50); r.Hits != want {
			t.Errorf("规则 %s 的命中次数 = %d，期望 %d", r.ID, r.Hits, want)
		}
	}
}

// 在控制台里改了覆盖之后马上生效；命中次数接着算；新配置有问题时什么都不改。
func TestReload(t *testing.T) {
	tf := newTransformer(t, Config{})
	ctx := Context{Model: "qwen2.5:7b"}
	req := &llm.ChatRequest{Messages: []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}}
	if changes := tf.Apply(ctx, req); len(changes) != 1 {
		t.Fatalf("默认配置下应命中 system-first，实际 %+v", changes)
	}

	// 关掉 system-first
	if err := tf.Reload(Config{Rules: map[string]RuleConfig{"system-first": {Disabled: true}}}); err != nil {
		t.Fatalf("Reload() 报错: %v", err)
	}
	req = &llm.ChatRequest{Messages: []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}}
	if changes := tf.Apply(ctx, req); len(changes) != 0 || req.Messages[0].Role != llm.RoleUser {
		t.Errorf("关掉之后不应再改动请求，实际消息 %+v，改动 %+v", req.Messages, changes)
	}
	rules := tf.Rules()
	if rules[1].Enabled || !rules[1].Configured {
		t.Errorf("状态应显示为已关闭、配置里写过: %+v", rules[1])
	}

	// 把一个模型归到 gemma，并把一个模型追加进合并规则
	cfg := Config{
		Families: map[string][]string{"gemma": {"acme-*"}},
		Rules:    map[string]RuleConfig{"merge-same-role": {Models: []string{"team-*"}}},
	}
	if err := tf.Reload(cfg); err != nil {
		t.Fatalf("Reload() 报错: %v", err)
	}
	if got := tf.Family("ACME-chat"); got != "gemma" {
		t.Errorf("归到 gemma 的模型应认作 gemma，实际 %q", got)
	}
	for _, model := range []string{"acme-chat", "team-bot"} {
		req := &llm.ChatRequest{Messages: []llm.Message{msg(llm.RoleUser, "一"), msg(llm.RoleUser, "二")}}
		if changes := tf.Apply(Context{Model: model}, req); len(changes) != 1 || changes[0].Rule != "merge-same-role" {
			t.Errorf("模型 %s 应命中合并规则，实际 %+v", model, changes)
		}
	}

	// 命中次数：system-first 1 次，merge-same-role 2 次，跨了两次重新加载
	hits := map[string]int64{}
	for _, r := range tf.Rules() {
		hits[r.ID] = r.Hits
	}
	if !reflect.DeepEqual(hits, map[string]int64{"developer-to-system": 0, "system-first": 1, "merge-same-role": 2}) {
		t.Errorf("命中次数应跨重新加载保留: %v", hits)
	}

	// 新配置有问题时保持原样
	if err := tf.Reload(Config{Rules: map[string]RuleConfig{"no-such-rule": {}}}); err == nil {
		t.Fatal("引用了不存在的规则应报错")
	}
	if got := tf.Family("acme-chat"); got != "gemma" {
		t.Errorf("出错之后应保持原来的配置，实际家族 %q", got)
	}
	for _, r := range tf.Rules() {
		if r.ID == "system-first" && !r.Enabled {
			t.Errorf("出错之后不应改回去：system-first 之前被重新启用了吗？现在应保持启用，实际 %+v", r)
		}
	}
}

// 重新加载和处理请求同时进行：每个请求都按同一组规则转换完，不读到改了一半的状态。
func TestReload_ConcurrentWithApply(t *testing.T) {
	tf := newTransformer(t, Config{})
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if err := tf.Reload(Config{Rules: map[string]RuleConfig{"system-first": {Disabled: i%2 == 0}}}); err != nil {
					t.Errorf("Reload() 报错: %v", err)
					return
				}
			}
		}()
	}
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				req := &llm.ChatRequest{Messages: []llm.Message{msg(llm.RoleUser, "你好"), msg(llm.RoleSystem, "指令")}}
				tf.Apply(Context{Model: "qwen2.5:7b"}, req)
				// 不论开关状态如何，第一条要么是 user（没转换），要么是 system（转换了），不能是别的
				if req.Messages[0].Role != llm.RoleUser && req.Messages[0].Role != llm.RoleSystem {
					t.Errorf("消息被改坏了: %+v", req.Messages)
					return
				}
			}
		}()
	}
	wg.Wait()
}
