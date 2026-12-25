package routing

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func target(upstream, model string, weight int) Target {
	return Target{Upstream: upstream, Model: model, Weight: weight}
}

func wantProblem(t *testing.T, err error, inText string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), inText) {
		t.Errorf("应报错并包含 %q，实际: %v", inText, err)
	}
}

func TestValidateName(t *testing.T) {
	for _, name := range []string{"qwen", "gpt-4o-mini", "Qwen/Qwen3-8B", "ft:gpt-4o-mini:my-org:custom:id", "a.b_c-d", "org/team/model-v1.0"} {
		if err := ValidateName(name); err != nil {
			t.Errorf("%q 应是合法的名字，实际: %v", name, err)
		}
	}
	tests := map[string]string{
		"":                                "不能为空",
		" qwen":                           "只能由",
		"qwen ":                           "只能由",
		"my model":                        "只能由",
		"-qwen":                           "以字母或数字开头",
		"/qwen":                           "以字母或数字开头",
		"qwen/":                           "不能以斜杠结尾",
		"org//model":                      "斜杠不能连着写",
		"a/../b":                          "路径段",
		"a/./b":                           "路径段",
		"./a":                             "以字母或数字开头",
		"模型":                              "只能由",
		"qwen?x":                          "只能由",
		"qwen#x":                          "只能由",
		strings.Repeat("a", MaxNameLen+1): "最长",
	}
	for name, want := range tests {
		err := ValidateName(name)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q 应报错并包含 %q，实际: %v", name, want, err)
		}
	}
	if err := ValidateName(strings.Repeat("a", MaxNameLen)); err != nil {
		t.Errorf("正好 %d 个字符应是合法的，实际: %v", MaxNameLen, err)
	}
}

func TestValidate(t *testing.T) {
	good := Route{Name: "chat", Targets: []Target{target("a", "qwen2.5:7b", 3), target("b", "", 1)}}
	if err := Validate(good); err != nil {
		t.Fatalf("合法的路由不应报错，实际: %v", err)
	}

	bad := map[string]Route{
		"没有目标":   {Name: "chat"},
		"名字不合法":  {Name: "my model", Targets: good.Targets},
		"没选上游":   {Name: "chat", Targets: []Target{target("", "", 1)}},
		"模型名不合法": {Name: "chat", Targets: []Target{target("a", "my model", 1)}},
		"权重为负":   {Name: "chat", Targets: []Target{target("a", "", -1)}},
		"权重太大":   {Name: "chat", Targets: []Target{target("a", "", MaxWeight+1)}},
		"目标重复":   {Name: "chat", Targets: []Target{target("a", "m", 1), target("a", "m", 2)}},
		"全是备用":   {Name: "chat", Targets: []Target{target("a", "", 0), target("b", "", 0)}},
	}
	for name, r := range bad {
		if err := Validate(r); err == nil {
			t.Errorf("%s：应报错", name)
		}
	}
	// 同一个上游上的不同模型、不同上游上的同一个模型，都不算重复
	ok := Route{Name: "chat", Targets: []Target{target("a", "m1", 1), target("a", "m2", 1), target("b", "m1", 1)}}
	if err := Validate(ok); err != nil {
		t.Errorf("不应算重复，实际: %v", err)
	}
	// 空的模型名和写了路由同名，算两个目标（都指向同一个模型）；这条限制留给写的人，这里不拦
	tooMany := Route{Name: "chat"}
	for range MaxTargets + 1 {
		tooMany.Targets = append(tooMany.Targets, target("a", "", 1))
	}
	if err := Validate(tooMany); err == nil || !strings.Contains(err.Error(), "最多") {
		t.Errorf("目标太多时应报错，实际: %v", err)
	}
}

func TestNormalize(t *testing.T) {
	got := Normalize(Route{Name: " chat ", Targets: []Target{{Upstream: " a ", Model: "  ", Weight: 2}}})
	want := Route{Name: "chat", Targets: []Target{{Upstream: "a", Model: "", Weight: 2}}}
	if got.Name != want.Name || len(got.Targets) != 1 || got.Targets[0] != want.Targets[0] {
		t.Errorf("Normalize() = %+v，期望 %+v", got, want)
	}
	// 没有目标时得到空列表，不是 nil
	if got := Normalize(Route{Name: "x"}); got.Targets == nil {
		t.Error("没有目标时 Targets 应是空列表")
	}
}

func TestCheckUpstreams(t *testing.T) {
	routes := []Route{
		{Name: "a", Targets: []Target{target("gpu", "", 1)}},
		{Name: "b", Targets: []Target{target("gpu", "", 1), target("cloud", "x", 0)}},
	}
	exists := func(id string) bool { return id == "gpu" || id == "cloud" }
	if err := CheckUpstreams(routes, exists); err != nil {
		t.Fatalf("都存在时不应报错，实际: %v", err)
	}
	err := CheckUpstreams(routes, func(id string) bool { return id == "gpu" })
	wantProblem(t, err, `路由 "b" 指向了不存在的上游 "cloud"`)
}

func TestOrder(t *testing.T) {
	targets := []Target{target("a", "", 1), target("b", "", 1), target("backup", "", 0)}

	t.Run("不抽签时按原来的先后，备用排最后", func(t *testing.T) {
		got := Order(targets, nil)
		want := []string{"a", "b", "backup"}
		for i, tg := range got {
			if tg.Upstream != want[i] {
				t.Fatalf("顺序 = %v，期望 %v", got, want)
			}
		}
	})
	t.Run("按抽到的数选", func(t *testing.T) {
		draws := []int{1, 0, 0} // 总权重 2：抽到 1 落在 b；剩下 a；最后是备用
		n := 0
		got := Order(targets, func(int) int { d := draws[n]; n++; return d })
		want := []string{"b", "a", "backup"}
		for i, tg := range got {
			if tg.Upstream != want[i] {
				t.Errorf("顺序 = %v，期望 %v", got, want)
			}
		}
	})
	t.Run("抽到最大值时算最后一个有权重的", func(t *testing.T) {
		// pick(3) 返回 2：落在累计权重的最后一格，也就是权重为 2 的那个
		got := Order([]Target{target("a", "", 1), target("b", "", 2)}, func(n int) int { return n - 1 })
		if got[0].Upstream != "b" || got[1].Upstream != "a" {
			t.Errorf("顺序 = %v，期望 [b a]", got)
		}
	})
	t.Run("只有一个目标", func(t *testing.T) {
		got := Order([]Target{target("a", "m", 5)}, rand.IntN)
		if len(got) != 1 || got[0].Model != "m" {
			t.Errorf("应原样返回这一个目标，实际 %v", got)
		}
	})
}

// 权重是比例：多次请求下来，各目标第一次被选中的次数应当接近它的占比。
func TestOrder_Distribution(t *testing.T) {
	targets := []Target{target("a", "", 3), target("b", "", 1), target("backup", "", 0)}
	counts := map[string]int{}
	const rounds = 20000
	for range rounds {
		counts[Order(targets, rand.IntN)[0].Upstream]++
	}
	share := float64(counts["a"]) / rounds
	if share < 0.74 || share > 0.76 {
		t.Errorf("权重 3:1 时 a 第一次被选中的比例应接近 75%%，实际 %.1f%%", share*100)
	}
	if counts["backup"] != 0 {
		t.Errorf("备用目标不应第一个被选中，实际 %d 次", counts["backup"])
	}
}

func TestShares(t *testing.T) {
	got := Shares([]Target{target("a", "", 3), target("b", "", 1), target("c", "", 0)})
	want := []float64{0.75, 0.25, 0}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Shares() = %v，期望 %v", got, want)
		}
	}
	if got := Shares(nil); got == nil || len(got) != 0 {
		t.Errorf("没有目标时应返回空列表，实际 %#v", got)
	}
}

func TestTable(t *testing.T) {
	empty, err := New(nil)
	if err != nil {
		t.Fatalf("New(nil) 报错: %v", err)
	}
	if empty.Count() != 0 || empty.List() == nil || len(empty.List()) != 0 {
		t.Errorf("应是一张空表，实际条数 %d", empty.Count())
	}
	if _, ok := empty.Lookup("chat"); ok {
		t.Error("空表里不应找得到路由")
	}

	first := Route{Name: "chat", Targets: []Target{target("a", "qwen2.5:7b", 3), target("b", "", 0)}}
	second := Route{Name: "org/vision", Targets: []Target{target("a", "", 1)}}
	table, err := New([]Route{first, second})
	if err != nil {
		t.Fatalf("New() 报错: %v", err)
	}

	got, ok := table.Lookup("chat")
	if !ok || len(got.Targets) != 2 || got.Targets[0] != first.Targets[0] || got.Targets[1].Weight != 0 {
		t.Errorf("Lookup() = %+v（找到: %v）", got, ok)
	}
	if got.Targets[1].Model != "" {
		t.Errorf("空着的模型名应保持为空（表示和路由同名），实际 %q", got.Targets[1].Model)
	}
	// 名字要一字不差
	for _, name := range []string{"Chat", "cha", "chat/", " org/vision"} {
		if _, ok := table.Lookup(name); ok {
			t.Errorf("%q 不应匹配到路由", name)
		}
	}
	if _, ok := table.Lookup("org/vision"); !ok {
		t.Error("带斜杠的名字应能找到")
	}
	list := table.List()
	if len(list) != 2 || list[0].Name != "chat" || list[1].Name != "org/vision" || table.Count() != 2 {
		t.Errorf("List() 应按添加的先后返回两条，实际 %+v", list)
	}
	// 改了取出来的那一份（连目标一起改），不影响表里的
	list[0].Targets[0].Weight = 99
	again, _ := table.Lookup("chat")
	if again.Targets[0].Weight != 3 {
		t.Error("List() 返回的应是副本，改它不应影响路由表")
	}
	again.Targets[1].Upstream = "changed"
	if once, _ := table.Lookup("chat"); once.Targets[1].Upstream != "b" {
		t.Error("Lookup() 返回的也应是副本，改它不应影响路由表")
	}
	// 传进去的那一份之后被改了，也不影响
	first.Targets[0].Weight = 42
	if got, _ := table.Lookup("chat"); got.Targets[0].Weight != 3 {
		t.Error("New() 应留下自己的一份，调用方之后改它手里的切片不应影响路由表")
	}

	if got := table.Using("a"); len(got) != 2 {
		t.Errorf("两条路由都用到了上游 a，实际 %v", got)
	}
	if got := table.Using("b"); len(got) != 1 || got[0] != "chat" {
		t.Errorf("只有 chat 用到了上游 b，实际 %v", got)
	}
	if got := table.Using("nobody"); got != nil {
		t.Errorf("没有路由用到这个上游时应返回 nil，实际 %v", got)
	}

	// 换成有问题的一组：什么都不改
	err = table.Replace([]Route{Route{Name: "new", Targets: []Target{target("a", "", 1)}}, Route{Name: "new", Targets: []Target{target("a", "", 1)}}})
	wantProblem(t, err, "重复")
	err = table.Replace([]Route{{Name: "broken"}})
	wantProblem(t, err, "至少要有一个目标")
	if table.Count() != 2 {
		t.Errorf("出错之后应保持原来的路由，实际 %d 条", table.Count())
	}

	// 换成新的一组
	if err := table.Replace([]Route{{Name: "new", Targets: []Target{target("a", "", 1)}}}); err != nil {
		t.Fatalf("Replace() 报错: %v", err)
	}
	if _, ok := table.Lookup("chat"); ok || table.Count() != 1 {
		t.Error("换过之后旧的路由应不在了")
	}
	// 清空
	if err := table.Replace(nil); err != nil || table.Count() != 0 {
		t.Errorf("Replace(nil) 应清空路由表，实际条数 %d（%v）", table.Count(), err)
	}
}
