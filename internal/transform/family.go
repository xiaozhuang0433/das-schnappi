package transform

import (
	"regexp"
	"strings"
)

// Family 是一个模型家族：怎么从模型名认出它，以及它的对话模板对消息结构有什么要求。
// Source 和 Note 是给使用者看的说明，也是内置规则划定生效范围的依据。
type Family struct {
	// ID 是家族标识，配置和规则里用它引用这个家族。
	ID string
	// Title 是显示名称。
	Title string
	// Pattern 从整理过的模型名里认出这个家族，见 modelKey。
	Pattern *regexp.Regexp
	// Examples 是几个能被认出来的模型名：控制台举例用，测试也拿它们逐个验证。
	Examples []string
	// Source 说明依据是什么：对照了哪些模型的对话模板。
	Source string
	// Note 是这些对话模板对消息结构的要求。
	Note string
}

// families 是内置的模型家族。认不出模型属于哪个家族时，只有对全部模型生效的规则会用到它身上。
// 排在前面的优先：名字里同时带着两个家族的（如 DeepSeek-R1-Distill-Qwen），按排在前面的算。
//
// 每一家的 Note 都是对照对话模板的原文写的（2026-12-24 取自各模型在 Hugging Face 上的仓库）。
// 厂家更新模板后这里可能过时，以模板原文为准。
var families = []Family{
	{
		ID:       "deepseek",
		Title:    "DeepSeek",
		Pattern:  regexp.MustCompile(`(^|[^a-z])deepseek([^a-z]|$)`),
		Examples: []string{"deepseek-r1:7b", "deepseek-coder-v2:16b", "deepseek-ai/DeepSeek-V3"},
		Source:   "DeepSeek-R1、DeepSeek-V3",
		Note:     "对话模板自己会把全部 system 消息合并后放到最前面。",
	},
	{
		ID:       "qwen",
		Title:    "Qwen",
		Pattern:  regexp.MustCompile(`(^|[^a-z])(qwen|qwq|qvq)([^a-z]|$)`),
		Examples: []string{"qwen2.5:7b", "qwen3:8b", "Qwen/Qwen2.5-7B-Instruct", "qwq:32b"},
		Source:   "Qwen2、Qwen2.5、Qwen3、Qwen2.5-VL、QwQ",
		Note:     "只有第一条 system 会成为系统提示：不在第一条的 system 被放到对话中间，最前面另补一条默认的系统提示。连续的同角色消息可以接受。",
	},
	{
		ID:       "llama2",
		Title:    "Llama 2",
		Pattern:  regexp.MustCompile(`(^|[^a-z])llama[-_. ]?2([^a-z]|$)`),
		Examples: []string{"llama2:7b", "Llama-2-7b-chat-hf", "meta-llama/Llama-2-70b-chat"},
		Source:   "Llama 2",
		Note:     "user 和 assistant 必须交替出现，否则模板报错。只认第一条 system，并把它并进第一个 user 轮次；出现在别处的 system 会让模板报错。",
	},
	{
		ID:       "llama3",
		Title:    "Llama 3",
		Pattern:  regexp.MustCompile(`(^|[^a-z])llama[-_. ]?3([^a-z]|$)`),
		Examples: []string{"llama3.2:3b", "llama3.3:70b", "meta-llama/Llama-3.1-8B-Instruct"},
		Source:   "Llama 3.1、Llama 3.2、Llama 3.3",
		Note:     "只认第一条 system，靠后的 system 变成对话中间的 system 轮次。连续的同角色消息可以接受。",
	},
	{
		ID:       "gemma",
		Title:    "Gemma",
		Pattern:  regexp.MustCompile(`(^|[^a-z])gemma([^a-z]|$)`),
		Examples: []string{"gemma2:9b", "gemma3:4b", "google/gemma-3-27b-it"},
		Source:   "Gemma 2、Gemma 3",
		Note:     "user 和 assistant 必须交替出现，否则模板报错。没有 system 这个角色：Gemma 3 把第一条 system 并进第一个 user 轮次，Gemma 2 的模板直接不接受 system。",
	},
	{
		ID:       "mistral",
		Title:    "Mistral",
		Pattern:  regexp.MustCompile(`(^|[^a-z])mi(ni)?stral([^a-z]|$)`),
		Examples: []string{"mistral:7b", "mistral-nemo", "mistralai/Mistral-7B-Instruct-v0.3", "ministral:8b"},
		Source:   "Mistral v0.3、Ministral",
		Note:     "system 之后的 user 和 assistant 必须交替出现，否则模板报错。只认第一条 system，并把它并进最后一个 user 轮次；出现在别处的 system 会让模板报错。",
	},
	{
		ID:       "mixtral",
		Title:    "Mixtral",
		Pattern:  regexp.MustCompile(`(^|[^a-z])mixtral([^a-z]|$)`),
		Examples: []string{"mixtral:8x7b", "mistralai/Mixtral-8x7B-Instruct-v0.1"},
		Source:   "Mixtral-8x7B-Instruct（Hugging Face 上现在的模板）",
		Note:     "模板自己做归一：合并全部 system、合并连续的同角色消息、对话以 assistant 开头时在前面补一条空的 user 消息。",
	},
	{
		ID:       "yi",
		Title:    "Yi",
		Pattern:  regexp.MustCompile(`(^|[^a-z])yi([-_. ]?[0-9])?([^a-z]|$)`),
		Examples: []string{"yi:34b", "01-ai/Yi-1.5-9B-Chat", "Yi-6B-Chat"},
		Source:   "Yi-1.5",
		Note:     "只认第一条 system；出现在别处的 system 被模板直接丢掉，不报错。",
	},
	{
		ID:       "minicpm",
		Title:    "MiniCPM",
		Pattern:  regexp.MustCompile(`(^|[^a-z])minicpm([^a-z]|$)`),
		Examples: []string{"minicpm3:4b", "openbmb/MiniCPM3-4B"},
		Source:   "MiniCPM3",
		Note:     "只认第一条 system，靠后的 system 变成对话中间的 system 轮次。",
	},
	{
		ID:       "internlm",
		Title:    "InternLM",
		Pattern:  regexp.MustCompile(`(^|[^a-z])internlm([^a-z]|$)`),
		Examples: []string{"internlm2.5:7b-chat", "internlm/internlm2_5-7b-chat"},
		Source:   "InternLM2.5",
		Note:     "按消息出现的位置依次渲染，对顺序没有要求。",
	},
	{
		ID:       "glm",
		Title:    "GLM",
		Pattern:  regexp.MustCompile(`(^|[^a-z])(chat)?glm([^a-z]|[0-9])`),
		Examples: []string{"glm4:9b", "THUDM/glm-4-9b-chat", "zai-org/GLM-4.5-Air"},
		Source:   "GLM-4",
		Note:     "按消息出现的位置依次渲染；内容为空的消息被整条跳过。",
	},
	{
		ID:       "phi",
		Title:    "Phi",
		Pattern:  regexp.MustCompile(`(^|[^a-z])phi[-_. ]?[34]([^a-z]|$)`),
		Examples: []string{"phi3.5:3.8b", "phi4:14b", "microsoft/phi-4"},
		Source:   "Phi-3.5、Phi-4",
		Note:     "按消息出现的位置依次渲染，对顺序没有要求。",
	},
}

// Families 返回内置的模型家族，按识别时的先后排列。返回的切片只读，不要修改。
func Families() []Family {
	return families
}

// modelKey 把模型名整理成用来识别家族的样子：小写，去掉 Ollama 的标签部分（qwen2.5:7b → qwen2.5）。
func modelKey(model string) string {
	name, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(model)), ":")
	return name
}

// builtinFamily 按内置的识别规则认出模型所属的家族；认不出时返回空串。
func builtinFamily(model string) string {
	key := modelKey(model)
	if key == "" {
		return ""
	}
	for _, f := range families {
		if f.Pattern.MatchString(key) {
			return f.ID
		}
	}
	return ""
}

// matchModel 判断模型名是否匹配配置里写的模式：不支持通配时是整个名称相等，* 匹配任意一段字符。不区分大小写。
func matchModel(pattern, model string) bool {
	return glob(pattern, strings.TrimSpace(model))
}

// glob 是只认 * 的通配匹配，不区分大小写。先把两边都转成小写再按字节比较：
// 相同的字符串字节也相同，所以对中文同样成立。
// 做法是遇到 * 时记下位置，后面配不上就回到这个位置、让 * 多吃一个字符再试。
func glob(pattern, name string) bool {
	pattern, name = strings.ToLower(pattern), strings.ToLower(name)
	px, nx := 0, 0           // 当前比较到的位置
	star, backtrack := -1, 0 // 最近一个 * 的位置，以及它下一轮要从哪里开始吃
	for nx < len(name) {
		switch {
		case px < len(pattern) && pattern[px] == '*':
			star, px = px, px+1
			backtrack = nx
		case px < len(pattern) && pattern[px] == name[nx]:
			px, nx = px+1, nx+1
		case star >= 0:
			backtrack++
			px, nx = star+1, backtrack
		default:
			return false
		}
	}
	for px < len(pattern) && pattern[px] == '*' {
		px++
	}
	return px == len(pattern)
}
