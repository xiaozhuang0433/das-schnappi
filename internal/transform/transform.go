// Package transform 是消息体的结构转换：一组按顺序作用于中间格式的规则。
//
// 规则只针对中间格式写一次，不用关心请求来自哪种入口协议、要去哪个上游。
// 每条规则都返回它做了哪些改动，网关把它们记进转换记录，让调用方看得到请求被改过什么。
// 规则各有自己的生效范围：有的对全部模型生效，有的只对某些模型家族生效（见 family.go）；
// 配置可以在内置规则的基础上关闭规则、增减生效的模型。
//
// 规则本身是内置的；配置存在数据库里，在控制台里改完之后调用 Transformer.Reload 立即生效。
package transform

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// Context 是规则判断「对谁生效」时能看到的信息。
type Context struct {
	// ProviderType 是上游类型，如 ollama。
	ProviderType string
	// Model 是这次请求在上游那边使用的模型名。
	Model string
	// Family 是模型所属的家族（见 Families），认不出时为空。留空时由 Transformer 按模型名识别后填上。
	Family string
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
	// ID 是规则的标识，出现在转换记录里，配置里用它引用这条规则。
	ID string
	// Title 是给人看的简称。
	Title string
	// Description 说明规则做什么。
	Description string
	// Why 说明为什么需要它：哪些模型会出什么问题。
	Why string
	// Families 限定规则只对这些家族的模型生效；为空表示对全部模型生效。
	Families []string
	// Apply 就地修改请求，返回做了哪些改动；没有改动时返回 nil。
	Apply func(ctx Context, req *llm.ChatRequest) []Change
}

// Config 是转换规则的配置：在内置规则之上做的覆盖。
type Config struct {
	// Families 把自己的模型归到某个内置的模型家族：家族标识 → 模型名。
	// 模型名里的 * 匹配任意一段字符，不区分大小写。归进去之后，这个家族的规则都会用到它身上。
	Families map[string][]string
	// Rules 按规则标识覆盖内置规则。
	Rules map[string]RuleConfig
}

// RuleConfig 是对一条内置规则的覆盖。
type RuleConfig struct {
	// Disabled 为 true 时这条规则完全不生效。
	Disabled bool
	// Models 列出额外的模型：规则原本的生效范围之外，这些模型也应用这条规则。
	Models []string
	// Except 列出不应用这条规则的模型，优先于规则原本的范围和 Models。
	Except []string
}

// Transformer 是一套拿来用的规则：内置规则加上配置里的覆盖，外加识别模型家族的办法。
//
// 配置存在数据库里，在控制台里改完立即生效：改了之后调用 Reload 换成新的一组，Transformer 本身还是同一个，
// 各条规则的命中次数也接着算。建好之后不要再复制它。
type Transformer struct {
	// current 是当前生效的那一组：规则连同各自的覆盖、归到各家族名下的模型。
	// 重新加载时整个换掉，处理请求的一方拿到的始终是完整的一组。
	current atomic.Pointer[plan]
	// counters 按规则标识记着命中次数，不跟着重新加载走。
	counters map[string]*atomic.Int64
	// mu 只用来保护 counters：重新加载时可能要往里面加一项。
	mu sync.Mutex
}

// plan 是一次加载的结果。
type plan struct {
	// custom 是配置里归到各家族名下的模型，在内置的识别规则之前匹配。
	custom []customFamily
	rules  []*ruleState
}

type customFamily struct {
	id     string
	models []string
}

// ruleState 是一条规则加上配置对它的覆盖。
type ruleState struct {
	Rule
	disabled bool
	// models 是配置里追加的模型，except 是配置里排除的模型。
	models, except []string
	// configured 表示配置里写了这条规则。
	configured bool
	// hits 是这条规则实际改动过的请求数。指向 Transformer.counters 里的那一个，所以重新加载后还在。
	hits *atomic.Int64
}

// New 按配置建立转换器。配置里引用了不存在的规则或家族时返回错误，并指出是哪一个。
func New(cfg Config) (*Transformer, error) {
	t := &Transformer{counters: make(map[string]*atomic.Int64, len(builtinRules))}
	if err := t.Reload(cfg); err != nil {
		return nil, err
	}
	return t, nil
}

// Reload 换成另一份配置（在控制台里改了之后）。新配置有问题时什么都不改，返回错误。
// 换完立即生效：之后的请求按新的一组规则转换。各条规则的命中次数保留。
func (t *Transformer) Reload(cfg Config) error {
	next, err := t.build(cfg)
	if err != nil {
		return err
	}
	t.current.Store(next)
	return nil
}

// build 按配置搭出一组规则和家族识别规则。
func (t *Transformer) build(cfg Config) (*plan, error) {
	next := &plan{}

	familyIDs := make([]string, 0, len(families))
	knownFamily := make(map[string]bool, len(families))
	for _, f := range families {
		familyIDs = append(familyIDs, f.ID)
		knownFamily[f.ID] = true
	}
	for _, id := range slices.Sorted(maps.Keys(cfg.Families)) {
		if !knownFamily[id] {
			return nil, fmt.Errorf("transform.families: 没有标识为 %q 的模型家族，内置的家族有 %s", id, strings.Join(familyIDs, "、"))
		}
		if models := cleanList(cfg.Families[id]); len(models) > 0 {
			next.custom = append(next.custom, customFamily{id: id, models: models})
		}
	}

	ruleIDs := make([]string, 0, len(builtinRules))
	knownRule := make(map[string]bool, len(builtinRules))
	for _, r := range builtinRules {
		ruleIDs = append(ruleIDs, r.ID)
		knownRule[r.ID] = true
	}
	for id := range cfg.Rules {
		if !knownRule[id] {
			return nil, fmt.Errorf("transform.rules: 没有标识为 %q 的规则，内置的规则有 %s", id, strings.Join(ruleIDs, "、"))
		}
	}
	for _, r := range builtinRules {
		state := &ruleState{Rule: r, hits: t.counter(r.ID)}
		if rc, ok := cfg.Rules[r.ID]; ok {
			state.disabled = rc.Disabled
			state.models, state.except = cleanList(rc.Models), cleanList(rc.Except)
			// 和默认完全一样的覆盖不算「改写过」
			state.configured = state.disabled || len(state.models) > 0 || len(state.except) > 0
		}
		next.rules = append(next.rules, state)
	}
	return next, nil
}

// counter 返回一条规则的命中计数器，没有就建一个。
func (t *Transformer) counter(ruleID string) *atomic.Int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	counter, ok := t.counters[ruleID]
	if !ok {
		counter = &atomic.Int64{}
		t.counters[ruleID] = counter
	}
	return counter
}

// Family 返回模型所属的家族标识，认不出时返回空串。配置里归进去的模型优先于内置的识别规则。
func (t *Transformer) Family(model string) string {
	name := strings.ToLower(strings.TrimSpace(model))
	if name == "" {
		return ""
	}
	for _, f := range t.current.Load().custom {
		for _, pattern := range f.models {
			if glob(pattern, name) {
				return f.id
			}
		}
	}
	return builtinFamily(model)
}

// Apply 依次应用对这个请求生效的规则（会就地修改 req），返回改动记录；没有改动时返回 nil。
// 实际改动过请求的规则，命中次数加一。
func (t *Transformer) Apply(ctx Context, req *llm.ChatRequest) []Change {
	return t.apply(ctx, req, true)
}

// Inspect 和 Apply 做同样的转换，但不计命中次数：给控制台「试一试」这类不是真实调用的场合用。
func (t *Transformer) Inspect(ctx Context, req *llm.ChatRequest) []Change {
	return t.apply(ctx, req, false)
}

func (t *Transformer) apply(ctx Context, req *llm.ChatRequest, count bool) []Change {
	// 只取一次：处理到一半正好有人改了配置的话，这一个请求仍然按同一组规则转换完
	current := t.current.Load()
	if ctx.Family == "" {
		ctx.Family = t.Family(ctx.Model)
	}
	var changes []Change
	for _, r := range current.rules {
		if !r.appliesTo(ctx) {
			continue
		}
		made := r.Apply(ctx, req)
		if len(made) == 0 {
			continue
		}
		if count {
			r.hits.Add(1)
		}
		changes = append(changes, made...)
	}
	return changes
}

// appliesTo 判断这条规则对这次请求生不生效：没被关闭，不在排除的模型里，
// 并且要么规则对全部模型生效或者模型属于规则的家族，要么模型被配置追加进了生效范围。
func (r *ruleState) appliesTo(ctx Context) bool {
	if r.disabled {
		return false
	}
	for _, pattern := range r.except {
		if matchModel(pattern, ctx.Model) {
			return false
		}
	}
	if len(r.Families) == 0 || slices.Contains(r.Families, ctx.Family) {
		return true
	}
	for _, pattern := range r.models {
		if matchModel(pattern, ctx.Model) {
			return true
		}
	}
	return false
}

// RuleInfo 是一条规则对外的说明和当前状态，供管理接口和控制台使用。
type RuleInfo struct {
	ID          string
	Title       string
	Description string
	Why         string
	// Families 是规则限定生效的模型家族；为空表示对全部模型生效。
	Families []string
	// Enabled 为 false 表示配置里关闭了这条规则。
	Enabled bool
	// Configured 表示配置里写了这条规则。
	Configured bool
	// Models 与 Except 是配置里追加和排除的模型。
	Models []string
	Except []string
	// Hits 是启动以来这条规则实际改动过的请求数，不包括控制台的「试一试」。
	Hits int64
}

// Rules 返回全部内置规则的说明和当前状态，按应用的先后排列。
func (t *Transformer) Rules() []RuleInfo {
	current := t.current.Load()
	out := make([]RuleInfo, 0, len(current.rules))
	for _, r := range current.rules {
		out = append(out, RuleInfo{
			ID: r.ID, Title: r.Title, Description: r.Description, Why: r.Why,
			Families:   r.Families,
			Enabled:    !r.disabled,
			Configured: r.configured,
			Models:     r.models,
			Except:     r.except,
			Hits:       r.hits.Load(),
		})
	}
	return out
}

// FamilyInfo 是一个模型家族的说明，连同它的模型会用上哪些规则。
type FamilyInfo struct {
	Family
	// Custom 是配置里归到这个家族名下的模型。
	Custom []string
	// Rules 是这个家族的模型会应用的规则标识，按应用的先后排列。
	Rules []string
}

// Families 返回全部内置的模型家族，连同各自会用上的规则。认不出家族的模型只用得上其中对全部模型生效的规则。
func (t *Transformer) Families() []FamilyInfo {
	current := t.current.Load()
	out := make([]FamilyInfo, 0, len(families))
	for _, f := range families {
		info := FamilyInfo{Family: f}
		for _, r := range current.rules {
			if r.appliesTo(Context{Family: f.ID}) {
				info.Rules = append(info.Rules, r.ID)
			}
		}
		for _, c := range current.custom {
			if c.id == f.ID {
				info.Custom = c.models
			}
		}
		out = append(out, info)
	}
	return out
}

// Roles 把消息的角色序列拼成一行，如 "system, user, assistant"，用在转换记录里。
// 只记角色不记内容：转换记录是排查结构问题用的，不该把对话内容留在内存里。
func Roles(messages []llm.Message) string {
	roles := make([]string, 0, len(messages))
	for _, m := range messages {
		roles = append(roles, string(m.Role))
	}
	return strings.Join(roles, ", ")
}

// cleanList 去掉配置列表里空白的项目。
func cleanList(items []string) []string {
	var out []string
	for _, item := range items {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}
