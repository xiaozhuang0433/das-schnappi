// Package routing 是模型路由：把调用方使用的模型名指到上游那边的模型上。
//
// 一条路由是一个调用方使用的模型名，加上一组目标：哪个上游上的哪个模型、权重多少。
// 一次请求先在有权重的目标里按权重抽一个；它在开工之前就失败了（连不上、返回了错误），再换下一个。
// 权重为 0 的目标只做备用：其它的都失败了才轮到它。
//
// 这里只管路由的数据和挑选的办法。路由存在数据库里（internal/store），在控制台里改（internal/settings），
// 按它转发请求的是 internal/gateway。
package routing

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"
)

// 写法的上限。
const (
	// MaxNameLen 是路由名、上游模型名的最长长度（按字符数算）。
	MaxNameLen = 200
	// MaxTargets 是一条路由最多有几个目标。
	MaxTargets = 20
	// MaxWeight 是权重的上限。权重只拿来做比例，用不着很大的数。
	MaxWeight = 1000
)

// Target 是路由的一个目标：某个上游上的某个模型。
type Target struct {
	// Upstream 是上游的标识。
	Upstream string `json:"upstream"`
	// Model 是在上游那边使用的模型名。留空表示和路由同名。
	Model string `json:"model"`
	// Weight 是权重：有权重的目标按权重分担请求，为 0 的只做备用。
	Weight int `json:"weight"`
}

// Route 是一条路由：调用方用 Name 请求，网关把它交给 Targets 中的一个。
type Route struct {
	Name    string   `json:"name"`
	Targets []Target `json:"targets"`
}

// namePattern 限定路由名和模型名的写法。名字会出现在接口地址里，只放心的字符才收；
// 斜杠是允许的（像 Qwen/Qwen3-8B 这样的名字），但另有几条限制，见 ValidateName。
var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]*$`)

// ValidateName 检查路由名、模型名的写法，不满足时返回给使用者看的说明。
func ValidateName(name string) error {
	switch {
	case name == "":
		return errors.New("不能为空")
	case utf8.RuneCountInString(name) > MaxNameLen:
		return fmt.Errorf("最长 %d 个字符", MaxNameLen)
	case !namePattern.MatchString(name):
		return errors.New("只能由字母、数字、. _ : / - 组成，以字母或数字开头")
	case strings.HasSuffix(name, "/"):
		return errors.New("不能以斜杠结尾")
	case strings.Contains(name, "//"):
		return errors.New("斜杠不能连着写")
	}
	// 名字会原样出现在接口地址里：. 和 .. 这种路径段会被当成相对路径吃掉
	for _, segment := range strings.Split(name, "/") {
		if segment == "." || segment == ".." {
			return errors.New("不能含有 . 或 .. 这样的路径段")
		}
	}
	return nil
}

// Normalize 把一条路由里的空白整理掉：名字、上游标识、模型名两头的空白都不算数。空的模型名保持为空。
func Normalize(r Route) Route {
	r.Name = strings.TrimSpace(r.Name)
	targets := make([]Target, 0, len(r.Targets))
	for _, t := range r.Targets {
		targets = append(targets, Target{
			Upstream: strings.TrimSpace(t.Upstream),
			Model:    strings.TrimSpace(t.Model),
			Weight:   t.Weight,
		})
	}
	r.Targets = targets
	return r
}

// Validate 检查一条路由的写法：名字、目标的个数和每一项的取值。不满足时返回给使用者看的说明。
// 目标指向上游存不存在这里不管（要对照当前的上游），见 CheckUpstreams。
func Validate(r Route) error {
	if err := ValidateName(r.Name); err != nil {
		return fmt.Errorf("模型名不合适: %w", err)
	}
	if len(r.Targets) == 0 {
		return errors.New("至少要有一个目标")
	}
	if len(r.Targets) > MaxTargets {
		return fmt.Errorf("目标最多 %d 个", MaxTargets)
	}
	seen := make(map[Target]bool, len(r.Targets))
	for i, t := range r.Targets {
		if t.Upstream == "" {
			return fmt.Errorf("第 %d 个目标没有选上游", i+1)
		}
		if t.Model != "" {
			if err := ValidateName(t.Model); err != nil {
				return fmt.Errorf("第 %d 个目标的模型名不合适: %w", i+1, err)
			}
		}
		if t.Weight < 0 || t.Weight > MaxWeight {
			return fmt.Errorf("第 %d 个目标的权重应在 0 到 %d 之间", i+1, MaxWeight)
		}
		key := Target{Upstream: t.Upstream, Model: t.Model}
		if seen[key] {
			return fmt.Errorf("第 %d 个目标和前面的重复：同一个上游上的同一个模型只能出现一次", i+1)
		}
		seen[key] = true
	}
	if activeWeight(r.Targets) == 0 {
		return errors.New("至少要有一个目标的权重大于 0：权重为 0 的只做备用，全是 0 的话这条路由就没有正常分担请求的目标了")
	}
	return nil
}

// activeWeight 是有权重的目标加起来的权重。
func activeWeight(targets []Target) int {
	total := 0
	for _, t := range targets {
		if t.Weight > 0 {
			total += t.Weight
		}
	}
	return total
}

// CheckUpstreams 检查这组路由的每个目标指的都是有的上游：exists 用来判断一个上游在不在。
// 有指向不存在的上游时返回错误，并指出是哪条路由、哪个上游。
func CheckUpstreams(routes []Route, exists func(id string) bool) error {
	for _, r := range routes {
		for _, t := range r.Targets {
			if !exists(t.Upstream) {
				return fmt.Errorf("路由 %q 指向了不存在的上游 %q", r.Name, t.Upstream)
			}
		}
	}
	return nil
}

// Shares 返回每个目标被第一个选中的比例（0 到 1），和 targets 一一对应。
// 比例只在有权重的目标之间分；权重为 0 的只做备用，比例是 0。
func Shares(targets []Target) []float64 {
	total := activeWeight(targets)
	out := make([]float64, len(targets))
	if total == 0 {
		return out
	}
	for i, t := range targets {
		if t.Weight > 0 {
			out[i] = float64(t.Weight) / float64(total)
		}
	}
	return out
}

// Order 返回一次请求依次尝试各个目标的顺序：先在有权重的目标里按权重抽，抽过的不再抽，
// 按抽中的先后排列；权重为 0 的备用目标排在最后，保持原来的先后。
//
// pick 返回一个 0 到 n-1 的随机数，用来抽签；传 nil 时每次都抽到 0，也就是按原来的先后。
func Order(targets []Target, pick func(n int) int) []Target {
	pool := make([]Target, 0, len(targets))
	total := 0
	for _, t := range targets {
		if t.Weight > 0 {
			pool = append(pool, t)
			total += t.Weight
		}
	}
	out := make([]Target, 0, len(targets))
	for len(pool) > 0 {
		draw := 0
		if pick != nil {
			draw = pick(total)
		}
		chosen := len(pool) - 1
		sum := 0
		for i, t := range pool {
			sum += t.Weight
			if draw < sum {
				chosen = i
				break
			}
		}
		out = append(out, pool[chosen])
		total -= pool[chosen].Weight
		pool = slices.Delete(pool, chosen, chosen+1)
	}
	for _, t := range targets {
		if t.Weight <= 0 {
			out = append(out, t)
		}
	}
	return out
}

// snapshot 是某一刻的全部路由，换的时候整份换掉。
type snapshot struct {
	// routes 按添加的先后排列。
	routes []Route
	byName map[string]Route
}

// Table 是全部路由。路由存在数据库里，在控制台里改完立即生效：改了之后调用 Replace 换成新的一组，
// Table 本身还是同一个，正在处理请求的那几个仍然读到完整的一组。
type Table struct {
	current atomic.Pointer[snapshot]
}

// New 校验路由并建立路由表。routes 为 nil 时得到一张空表（构造它不会出错）。
func New(routes []Route) (*Table, error) {
	t := &Table{}
	if err := t.Replace(routes); err != nil {
		return nil, err
	}
	return t, nil
}

// Replace 换成另一组路由（在控制台里增删改之后）。新的一组有问题时什么都不改，返回错误。
func (t *Table) Replace(routes []Route) error {
	next := &snapshot{routes: slices.Clone(routes), byName: make(map[string]Route, len(routes))}
	for i, r := range routes {
		if err := Validate(r); err != nil {
			return fmt.Errorf("路由 %q 不合法: %w", r.Name, err)
		}
		if _, dup := next.byName[r.Name]; dup {
			return fmt.Errorf("路由 %q 重复", r.Name)
		}
		// 自己留一份：调用方之后改它手里那个切片，不会改到表里的
		next.routes[i] = cloneRoute(r)
		next.byName[r.Name] = next.routes[i]
	}
	t.current.Store(next)
	return nil
}

// List 返回全部路由，按添加的先后。没有路由时是空列表。
func (t *Table) List() []Route {
	s := t.current.Load()
	if s == nil || len(s.routes) == 0 {
		return []Route{}
	}
	out := make([]Route, 0, len(s.routes))
	for _, r := range s.routes {
		out = append(out, cloneRoute(r))
	}
	return out
}

// Lookup 按模型名找路由。要和路由名一字不差：模型名是区分大小写的。
func (t *Table) Lookup(name string) (Route, bool) {
	s := t.current.Load()
	if s == nil {
		return Route{}, false
	}
	r, ok := s.byName[name]
	if !ok {
		return Route{}, false
	}
	return cloneRoute(r), true
}

// cloneRoute 复制一条路由，连同它的目标：交给外面的那一份改了也不会动到表里的。
func cloneRoute(r Route) Route {
	r.Targets = slices.Clone(r.Targets)
	return r
}

// Count 返回路由的条数。
func (t *Table) Count() int {
	s := t.current.Load()
	if s == nil {
		return 0
	}
	return len(s.routes)
}

// Using 返回目标里有这个上游的路由名，按添加的先后。删除上游之前用它检查还有没有路由在用。
func (t *Table) Using(upstream string) []string {
	var names []string
	for _, r := range t.List() {
		if slices.ContainsFunc(r.Targets, func(target Target) bool { return target.Upstream == upstream }) {
			names = append(names, r.Name)
		}
	}
	return names
}
