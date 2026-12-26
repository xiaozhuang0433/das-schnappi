package transform

import (
	"slices"
	"strconv"
	"strings"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// 内置规则的标识。
const (
	RuleDeveloperToSystem = "developer-to-system"
	RuleSystemFirst       = "system-first"
	RuleMergeSameRole     = "merge-same-role"
)

// builtinRules 是全部内置规则，按应用的先后排列：后一条规则看到的是前一条改完的样子。
var builtinRules = []Rule{
	// 先把 developer 归一成 system，下一条规则才能把它们合并到一起
	DeveloperRole,
	SystemFirst,
	MergeSameRole,
}

// BuiltinRules 返回内置的规则，按应用的先后排列。返回的切片只读，不要修改。
func BuiltinRules() []Rule {
	return builtinRules
}

// DeveloperRole 把 OpenAI 的 developer 角色归一成 system。
var DeveloperRole = Rule{
	ID:          RuleDeveloperToSystem,
	Title:       "developer 归一为 system",
	Description: "把 OpenAI 的 developer 角色改成 system。",
	Why: "developer 是 OpenAI 给新模型定的角色，含义和 system 一样，都是给模型的指令。" +
		"多数上游不认识它：Ollama 的接口只定义了 system、user、assistant、tool 四种角色，" +
		"各家模型的对话模板遇到它，要么当成一个不存在的角色原样输出，要么直接丢掉。",
	Apply: func(_ Context, req *llm.ChatRequest) []Change {
		n := 0
		for i := range req.Messages {
			if req.Messages[i].Role == llm.RoleDeveloper {
				req.Messages[i].Role = llm.RoleSystem
				n++
			}
		}
		if n == 0 {
			return nil
		}
		return []Change{{Rule: RuleDeveloperToSystem, Detail: strconv.Itoa(n) + " 条 developer 消息改成了 system"}}
	},
}

// SystemFirst 把全部 system 消息合并成一条，放在对话的最前面。
//
// 多数模型的对话模板只把第一条 system 当作系统提示，位置靠后的会被放进对话中间、悄悄丢掉，
// 或者让模板直接报错；有多条 system 时同样只有第一条算数。合并之后内容一条不少，只是位置变了。
var SystemFirst = Rule{
	ID:          RuleSystemFirst,
	Title:       "system 置顶",
	Description: "把全部 system 消息合并成一条，放在对话的最前面。",
	Why: "多数模型的对话模板只把第一条 system 当作系统提示。位置靠后的 system 会被放进对话中间（Qwen、Llama 3）、" +
		"被悄悄丢掉（Yi），或者让模板直接报错（Llama 2、Gemma、Mistral）；有多条 system 时同样只有第一条算数。",
	Apply: func(_ Context, req *llm.ChatRequest) []Change {
		var system []llm.Message
		var rest []llm.Message
		for _, m := range req.Messages {
			if m.Role == llm.RoleSystem {
				system = append(system, m)
			} else {
				rest = append(rest, m)
			}
		}
		// 没有 system，或者只有一条并且已经在最前面：不用动
		if len(system) == 0 || (len(system) == 1 && req.Messages[0].Role == llm.RoleSystem) {
			return nil
		}
		// 有网关不解释的内容（图片这类）时合并不了：只把位置挪到最前面，各条原样保留
		for _, m := range system {
			if m.Opaque {
				req.Messages = append(slices.Clone(system), rest...)
				return []Change{{Rule: RuleSystemFirst, Detail: strconv.Itoa(len(system)) + " 条 system 消息挪到了对话最前面"}}
			}
		}
		// 以排在最前的那条为底：它别的字段照旧，只把内容并进来
		merged := system[0]
		merged.Content = ""
		for _, m := range system {
			merged.Content = joinContent(merged.Content, m.Content)
		}
		req.Messages = append([]llm.Message{merged}, rest...)

		return []Change{{Rule: RuleSystemFirst, Detail: strconv.Itoa(len(system)) + " 条 system 消息合并成 1 条，放在对话最前面"}}
	},
}

// MergeSameRole 把相邻的同角色消息合并成一条。
//
// 有的家族（Llama 2、Gemma、Mistral）的对话模板要求 user 和 assistant 严格交替，
// 连续两条同角色的消息会让模板报错。合并之后角色交替，内容一条不少。
// 对模板接受连续同角色消息的模型（Qwen、Llama 3 等）不做这项合并：它们本来就按原样处理，不必改动请求。
//
// 有几类消息不参与合并，原样保留：工具结果（role 为 tool）和带工具调用的消息——模型发起的每一次调用和它的结果
// 是一一对应的，并成一条就对不上了，一轮里有好几个工具结果时它们仍然连续排着；带图片这类网关不解释的内容的消息——
// 合并只能并文字，并了就会把别的内容弄丢；网关不认识的角色——不知道并了之后上游怎么理解。
var MergeSameRole = Rule{
	ID:          RuleMergeSameRole,
	Title:       "连续同角色消息合并",
	Description: "把相邻的同角色消息合并成一条，内容之间空一行。工具结果、带工具调用的消息和带图片这类内容的消息不参与合并。",
	Why: "Llama 2、Gemma、Mistral 的对话模板要求 user 和 assistant 严格交替，连续两条同角色的消息会让模板报错。合并之后角色交替，内容一条不少。" +
		"工具调用和它的结果一一对应，合并就对不上了；带图片的消息合并只能并文字。所以这类消息原样保留。",
	Families: []string{"llama2", "gemma", "mistral"},
	Apply: func(_ Context, req *llm.ChatRequest) []Change {
		// 另起一个切片：不改动调用方传进来的那个
		merged := make([]llm.Message, 0, len(req.Messages))
		counts := make([]int, 0, len(req.Messages)) // counts[i]：merged[i] 由原来的几条合并而来
		for _, m := range req.Messages {
			if n := len(merged); n > 0 && mergeable(merged[n-1]) && mergeable(m) && merged[n-1].Role == m.Role {
				merged[n-1].Content = joinContent(merged[n-1].Content, m.Content)
				counts[n-1]++
				continue
			}
			merged = append(merged, m)
			counts = append(counts, 1)
		}

		var groups []string
		for i, n := range counts {
			if n > 1 {
				groups = append(groups, string(merged[i].Role)+" "+strconv.Itoa(n)+" 条 → 1 条")
			}
		}
		if len(groups) == 0 {
			return nil
		}
		req.Messages = merged
		return []Change{{Rule: RuleMergeSameRole, Detail: "合并了 " + strconv.Itoa(len(groups)) + " 处连续的同角色消息：" + strings.Join(groups, "，")}}
	},
}

// mergeable 判断一条消息能不能和相邻的同角色消息合并。只有网关认识的四种角色的纯文字消息能合并：
// 工具结果、带工具调用的消息、带网关不解释的内容的消息，以及别的角色的消息都不合并。
func mergeable(m llm.Message) bool {
	known := m.Role == llm.RoleSystem || m.Role == llm.RoleDeveloper || m.Role == llm.RoleUser || m.Role == llm.RoleAssistant
	return known && len(m.ToolCalls) == 0 && !m.Opaque
}

// joinContent 把两条消息的内容接在一起，中间空一行；有空的时候不留下多余的空行。
func joinContent(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n\n" + b
}
