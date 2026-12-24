// Package transform 是消息体的结构转换：一组按顺序作用于中间格式的规则。
//
// 规则只针对中间格式写一次，不用关心请求来自哪种入口协议、要去哪个上游。
// 每条规则都返回它做了哪些改动，网关把它们记进转换记录，让调用方看得到请求被改过什么。
package transform

import (
	"fmt"
	"strings"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// Context 是规则判断「对谁生效」时能看到的信息。
type Context struct {
	// ProviderType 是上游类型，如 ollama。
	ProviderType string
	// Model 是这次请求在上游那边使用的模型名。
	Model string
}

// Change 记录一条规则做的一处改动，用于转换记录。
type Change struct {
	// Rule 是规则的标识。
	Rule string
	// Detail 是人能看懂的说明。
	Detail string
}

// Rule 是一条转换规则。
type Rule struct {
	// ID 是规则的标识，出现在转换记录里。
	ID string
	// Apply 就地修改请求，返回做了哪些改动；没有改动时返回 nil。
	Apply func(ctx Context, req *llm.ChatRequest) []Change
}

// Builtins 是全部内置规则，按应用的先后排列。
var Builtins = []Rule{
	// 先把 developer 归一成 system，下一条规则才能把它们合并到一起
	DeveloperRole,
	SystemFirst,
}

// Apply 依次应用全部内置规则，返回总的改动记录；一条都没生效时返回 nil。
func Apply(ctx Context, req *llm.ChatRequest) []Change {
	var changes []Change
	for _, rule := range Builtins {
		changes = append(changes, rule.Apply(ctx, req)...)
	}
	return changes
}

// DeveloperRole 把 OpenAI 的 developer 角色归一成 system：多数上游不认识 developer，
// 两种角色在语义上都是「给模型的指令」。
var DeveloperRole = Rule{
	ID: "developer-to-system",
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
		return []Change{{Rule: "developer-to-system", Detail: fmt.Sprintf("%d 条 developer 消息改成了 system", n)}}
	},
}

// SystemFirst 把全部 system 消息合并成一条，放在对话的最前面。
//
// 很多模型的对话模板只认最前面的那一条 system：位置靠后的会被悄悄丢掉，
// 调用方完全不知道自己的指令没生效。合并之后内容一条不少，只是位置变了。
var SystemFirst = Rule{
	ID: "system-first",
	Apply: func(_ Context, req *llm.ChatRequest) []Change {
		var contents []string
		var rest []llm.Message
		for _, m := range req.Messages {
			if m.Role == llm.RoleSystem {
				contents = append(contents, m.Content)
			} else {
				rest = append(rest, m)
			}
		}
		// 没有 system，或者只有一条并且已经在最前面：不用动
		if len(contents) == 0 || (len(contents) == 1 && req.Messages[0].Role == llm.RoleSystem) {
			return nil
		}
		req.Messages = append([]llm.Message{{Role: llm.RoleSystem, Content: strings.Join(contents, "\n\n")}}, rest...)

		detail := fmt.Sprintf("%d 条 system 消息合并成 1 条，放在对话最前面", len(contents))
		return []Change{{Rule: "system-first", Detail: detail}}
	},
}
