package server

import (
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/settings"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// 路由的管理接口，和数据面上它的效果：在控制台里添加一条路由，用它名字来的请求马上按它走。

// addRouteBody 拼出添加路由的请求体：名字，加上每个目标的上游和模型。
func addRouteBody(name string, targets ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `{"name":%q,"targets":[`, name)
	for _, t := range targets {
		fmt.Fprintf(&b, `{"upstream":%q},`, t)
	}
	body := strings.TrimSuffix(b.String(), ",")
	return body + `]}`
}

// twoOllamas 搭两个假 Ollama，作为上游 a 和 b 放进一份运行时配置。
func twoOllamas(t *testing.T) (*chatOllama, *chatOllama, *settings.Service) {
	t.Helper()
	a, b := newFakeOllama(t), newFakeOllama(t)
	sv := settingsWithUpstreams(t,
		upstream.Upstream{ID: "a", Type: upstream.TypeOllama, BaseURL: a.URL},
		upstream.Upstream{ID: "b", Type: upstream.TypeOllama, BaseURL: b.URL})
	return a, b, sv
}

// routeNames 返回路由列表里的名字，按排列的先后。
func routeNames(t *testing.T, h http.Handler) []string {
	t.Helper()
	var list []routeInfo
	decodeJSON(t, get(t, h, routesPath), &list)
	var names []string
	for _, r := range list {
		names = append(names, r.Name)
	}
	return names
}

func listRoutes(t *testing.T, h http.Handler) []routeInfo {
	t.Helper()
	var list []routeInfo
	decodeJSON(t, get(t, h, routesPath), &list)
	return list
}

func TestRoutes_Empty(t *testing.T) {
	h := New(testOptions(newSettings(t, nil))).Handler()

	rec := get(t, h, routesPath)

	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Errorf("没有路由时应返回空数组，实际 %d %s", rec.Code, rec.Body)
	}
}

func TestRouteManagement(t *testing.T) {
	a, b, sv := twoOllamas(t)
	h := New(testOptions(sv)).Handler()
	const ask = `{"model":"chat","messages":[{"role":"user","content":"你好"}]}`

	// 添加：没写权重的目标按权重 1 算；写了 0 的是备用
	rec := postJSON(t, h, routesPath,
		`{"name":"chat","targets":[{"upstream":"a","model":"missing"},{"upstream":"b","model":"qwen2.5:7b","weight":0}]}`, nil)
	wantStatus(t, rec, http.StatusOK)
	var added routeInfo
	decodeJSON(t, rec, &added)
	if added.Name != "chat" || added.CreatedAt.IsZero() || added.UpdatedAt.IsZero() || len(added.Targets) != 2 {
		t.Fatalf("添加路由的响应不符合预期: %+v", added)
	}
	if first, second := added.Targets[0], added.Targets[1]; !reflect.DeepEqual(first, routeTarget{Upstream: "a", Model: "missing", Weight: 1, Share: 1}) ||
		!reflect.DeepEqual(second, routeTarget{Upstream: "b", Model: "qwen2.5:7b", Weight: 0, Share: 0}) {
		t.Errorf("目标不符合预期: %+v", added.Targets)
	}

	// 列表里是同一条
	list := listRoutes(t, h)
	if len(list) != 1 || !reflect.DeepEqual(list[0], added) {
		t.Errorf("路由列表 = %+v，期望 %+v", list, added)
	}

	// 立即生效：先交给 a，那边的模型 missing 不存在（a 返回 404），换到备用的 b
	chat := postChat(t, h, ask)
	wantStatus(t, chat, http.StatusOK)
	var res completion
	decodeJSON(t, chat, &res)
	if res.Model != "chat" || res.SystemFingerprint != "fp_ollama" {
		t.Errorf("响应里应写回调用方请求的模型名，实际 %+v", res)
	}
	if chat.Header().Get(upstreamHeader) != "b" || chat.Header().Get(modelHeader) != "qwen2.5:7b" {
		t.Errorf("响应头应说明请求最终交给了谁: %s=%q %s=%q", upstreamHeader, chat.Header().Get(upstreamHeader), modelHeader, chat.Header().Get(modelHeader))
	}
	if a.request()["model"] != "missing" || b.request()["model"] != "qwen2.5:7b" {
		t.Errorf("a 应收到 missing，b 应收到 qwen2.5:7b，实际 a=%v b=%v", a.request()["model"], b.request()["model"])
	}
	if a.chats.Load() != 1 || b.chats.Load() != 1 {
		t.Errorf("两个上游应各收到 1 个请求，实际 a=%d b=%d", a.chats.Load(), b.chats.Load())
	}

	// 流式请求一样：前面的目标在开工之前失败，调用方看不出换过
	stream := postChat(t, h, `{"model":"chat","stream":true,"messages":[{"role":"user","content":"你好"}]}`)
	wantStatus(t, stream, http.StatusOK)
	// 流里的内容和非流式时一样完整：开头的角色分片、两段文本、结束原因、结束标记
	if data := sseData(t, stream); stream.Header().Get(upstreamHeader) != "b" || stream.Header().Get(modelHeader) != "qwen2.5:7b" ||
		len(data) != 5 || !strings.Contains(data[1], "你好") || data[4] != "[DONE]" {
		t.Errorf("流式响应应由 b 应答，内容完整: 响应头 %s=%q %s=%q，数据 %q", upstreamHeader, stream.Header().Get(upstreamHeader), modelHeader, stream.Header().Get(modelHeader), data)
	}

	// 修改目标：只留下 b 上的另一个模型。之后 a 不该再收到请求
	before := a.chats.Load()
	rec = put(t, h, routesPath+"/chat", `{"targets":[{"upstream":"b","model":"llama3.2:3b","weight":1}]}`, nil)
	wantStatus(t, rec, http.StatusOK)
	var updated routeInfo
	decodeJSON(t, rec, &updated)
	if updated.Name != "chat" || !reflect.DeepEqual(updated.Targets, []routeTarget{{Upstream: "b", Model: "llama3.2:3b", Weight: 1, Share: 1}}) ||
		!updated.CreatedAt.Equal(added.CreatedAt) || updated.UpdatedAt.Before(added.UpdatedAt) {
		t.Errorf("修改路由的响应不符合预期: %+v", updated)
	}
	chat = postChat(t, h, ask)
	wantStatus(t, chat, http.StatusOK)
	if b.request()["model"] != "llama3.2:3b" || chat.Header().Get(modelHeader) != "llama3.2:3b" || a.chats.Load() != before {
		t.Errorf("修改之后请求应只交给 b 上的 llama3.2:3b，实际 b 收到 %v，a 又收到了 %d 个", b.request()["model"], a.chats.Load()-before)
	}

	// 删除：之后用这个名字来的请求按没有路由的办法找上游。两个上游都没有叫 chat 的模型
	wantStatus(t, send(t, h, http.MethodDelete, routesPath+"/chat", "", nil), http.StatusOK)
	if names := routeNames(t, h); len(names) != 0 {
		t.Errorf("删除之后不应再有路由，实际 %v", names)
	}
	chat = postChat(t, h, ask)
	var failure chatError
	decodeJSON(t, chat, &failure)
	if chat.Code != http.StatusNotFound || failure.Error.Code == nil || *failure.Error.Code != "model_not_found" {
		t.Errorf("删除路由之后按模型名直接找上游，实际 %d %s", chat.Code, chat.Body)
	}
	wantError(t, send(t, h, http.MethodDelete, routesPath+"/chat", "", nil), http.StatusNotFound, "不存在")
}

// 提交的内容有问题时说清楚是哪里：状态码 400，和已有的一条撞了是 409，改、删不存在的路由是 404。有问题的一项都不会被加进去。
func TestRouteManagement_Validation(t *testing.T) {
	_, _, sv := twoOllamas(t)
	h := New(testOptions(sv)).Handler()

	for _, tt := range []struct {
		name, body, inText string
	}{
		{"请求体不是 JSON", `{"name":`, "不是合法的 JSON"},
		{"没有名字", `{"targets":[{"upstream":"a"}]}`, "不能为空"},
		{"名字的写法不合适", `{"name":"has space","targets":[{"upstream":"a"}]}`, "模型名不合适"},
		{"没有目标", `{"name":"chat","targets":[]}`, "至少要有一个目标"},
		{"目标没选上游", `{"name":"chat","targets":[{"model":"m"}]}`, "没有选上游"},
		{"目标重复", `{"name":"chat","targets":[{"upstream":"a"},{"upstream":"a"}]}`, "重复"},
		{"权重全是 0", `{"name":"chat","targets":[{"upstream":"a","weight":0}]}`, "至少要有一个目标的权重大于 0"},
		{"权重超出了范围", `{"name":"chat","targets":[{"upstream":"a","weight":1001}]}`, "0 到 1000"},
		{"指向上游不存在", `{"name":"chat","targets":[{"upstream":"nope"}]}`, `不存在的上游 "nope"`},
		{"不认识的字段", `{"name":"chat","targets":[{"upstream":"a"}],"share":1}`, "不是合法的 JSON"},
	} {
		wantError(t, postJSON(t, h, routesPath, tt.body, nil), http.StatusBadRequest, tt.inText)
	}
	if names := routeNames(t, h); len(names) != 0 {
		t.Errorf("有问题的提交不应被加进去，实际有 %v", names)
	}

	// 重名
	wantStatus(t, postJSON(t, h, routesPath, addRouteBody("chat", "a"), nil), http.StatusOK)
	wantError(t, postJSON(t, h, routesPath, addRouteBody("chat", "b"), nil), http.StatusConflict, "已经存在")

	// 改、删不存在的路由
	wantError(t, put(t, h, routesPath+"/ghost", `{"targets":[{"upstream":"a"}]}`, nil), http.StatusNotFound, "不存在")
	wantError(t, send(t, h, http.MethodDelete, routesPath+"/ghost", "", nil), http.StatusNotFound, "不存在")

	// 名字是路由的标识：修改时请求体里带了名字也不管
	wantStatus(t, put(t, h, routesPath+"/chat", `{"name":"改不了","targets":[{"upstream":"b"}]}`, nil), http.StatusOK)
	if list := listRoutes(t, h); len(list) != 1 || list[0].Name != "chat" || list[0].Targets[0].Upstream != "b" {
		t.Errorf("修改不应改动名字，实际 %+v", list)
	}
}

// 一条路由最多 20 个目标，每个带着最长 200 个字符的模型名：这是请求体最大的时候，也要收得下。
func TestRouteManagement_ManyTargets(t *testing.T) {
	_, _, sv := twoOllamas(t)
	h := New(testOptions(sv)).Handler()

	var body strings.Builder
	body.WriteString(`{"name":"wide","targets":[`)
	for i := 0; i < 20; i++ {
		if i > 0 {
			body.WriteString(",")
		}
		fmt.Fprintf(&body, `{"upstream":"a","model":"%s-%02d","weight":1}`, strings.Repeat("m", 197), i)
	}
	body.WriteString(`]}`)
	if len(body.String()) < 4000 {
		t.Fatalf("这个请求体应该有 4 KB 以上（接近上限时的情况），实际 %d 字节", len(body.String()))
	}

	rec := postJSON(t, h, routesPath, body.String(), nil)

	var got routeInfo
	decodeJSON(t, rec, &got)
	if rec.Code != http.StatusOK || len(got.Targets) != 20 || got.Targets[0].Share != 0.05 {
		t.Errorf("应接受 20 个目标、平分请求，实际 %d %s", rec.Code, rec.Body)
	}
	// 超过 20 个的不收
	tooMany := strings.Replace(body.String(), `"wide"`, `"wide2"`, 1)
	tooMany = strings.TrimSuffix(tooMany, `]}`) + `,{"upstream":"b"}]}`
	wantError(t, postJSON(t, h, routesPath, tooMany, nil), http.StatusBadRequest, "最多 20 个")
}

// 路由名里可以带斜杠（像 Qwen/Qwen3-8B）：添加、修改、删除、查一查、请求都按整个名字来。
// 地址里的斜杠原样写（Qwen/Qwen3-8B）和编码着写（Qwen%2FQwen3-8B，浏览器一类的客户端会这样写）是同一个名字。
func TestRoutes_NameWithSlash(t *testing.T) {
	a, _, sv := twoOllamas(t)
	h := New(testOptions(sv)).Handler()
	const name = "Qwen/Qwen3-8B"

	wantStatus(t, postJSON(t, h, routesPath, addRouteBody(name, "a"), nil), http.StatusOK)
	wantStatus(t, put(t, h, routesPath+"/"+url.PathEscape(name), `{"targets":[{"upstream":"a"}]}`, nil), http.StatusOK)
	if list := listRoutes(t, h); len(list) != 1 || list[0].Name != name {
		t.Fatalf("路由列表 = %+v，期望只有一条 %s", list, name)
	}

	var got routeLookup
	decodeJSON(t, get(t, h, routesPath+"/lookup?model="+url.QueryEscape(name)), &got)
	if got.Via != "route" || got.Route == nil || got.Route.Name != name {
		t.Errorf("查一查应命中路由，实际 %+v", got)
	}

	wantStatus(t, postChat(t, h, `{"model":"`+name+`","messages":[{"role":"user","content":"你好"}]}`), http.StatusOK)
	if a.request()["model"] != name {
		t.Errorf("上游应按路由名收到完整的模型名，实际 %v", a.request()["model"])
	}

	wantStatus(t, send(t, h, http.MethodDelete, routesPath+"/"+name, "", nil), http.StatusOK)
	if names := routeNames(t, h); len(names) != 0 {
		t.Errorf("删除之后不应再有路由，实际 %v", names)
	}
}

// 查一查：说清楚一个模型名会交给谁。
func TestRouteLookup(t *testing.T) {
	_, _, sv := twoOllamas(t)
	h := New(testOptions(sv)).Handler()
	wantStatus(t, postJSON(t, h, routesPath,
		`{"name":"chat","targets":[{"upstream":"a","model":"qwen2.5:7b","weight":3},{"upstream":"b","model":"qwen2.5:7b","weight":1}]}`, nil), http.StatusOK)

	// 命中路由：给出路由和每个目标的比例
	rec := get(t, h, routesPath+"/lookup?model=chat")
	var routed routeLookup
	decodeJSON(t, rec, &routed)
	if rec.Code != http.StatusOK || routed.Model != "chat" || routed.Via != "route" || routed.Error != "" || routed.Upstream != "" ||
		routed.Route == nil || routed.Route.Name != "chat" {
		t.Fatalf("不符合预期: %d %s", rec.Code, rec.Body)
	}
	if targets := routed.Route.Targets; len(targets) != 2 || targets[0].Share != 0.75 || targets[1].Share != 0.25 ||
		targets[0].Upstream != "a" || targets[1].Weight != 1 {
		t.Errorf("目标的比例不符合预期: %+v", targets)
	}
	// 查一查不查数据库，不带创建和修改的时间
	if strings.Contains(rec.Body.String(), "At") {
		t.Errorf("查一查的响应里不应带时间: %s", rec.Body)
	}

	// 没有命中路由：按模型名直接找上游。两个上游都有这个模型，归靠前的 a
	rec = get(t, h, routesPath+"/lookup?model=llama3.2:3b")
	var direct routeLookup
	decodeJSON(t, rec, &direct)
	if direct.Model != "llama3.2:3b" || direct.Via != "upstream" || direct.Upstream != "a" || direct.Route != nil || direct.Error != "" {
		t.Errorf("应直接找上游 a，实际 %s", rec.Body)
	}

	// 哪里都去不了：照样回 200，说明原因
	rec = get(t, h, routesPath+"/lookup?model=ghost")
	var lost routeLookup
	decodeJSON(t, rec, &lost)
	if rec.Code != http.StatusOK || lost.Via != "" || lost.Model != "ghost" || !strings.Contains(lost.Error, "模型不存在") || lost.Route != nil || lost.Upstream != "" {
		t.Errorf("找不到模型时应说明原因，实际 %d %s", rec.Code, rec.Body)
	}

	wantError(t, get(t, h, routesPath+"/lookup"), http.StatusBadRequest, "model")
	wantError(t, get(t, h, routesPath+"/lookup?model="), http.StatusBadRequest, "model")
}

// 还有路由指向一个上游时不能删它：删掉之后这些路由就成了悬空的。删掉路由之后就能删了。
func TestUpstream_InUseByRoute(t *testing.T) {
	_, _, sv := twoOllamas(t)
	h := New(testOptions(sv)).Handler()
	wantStatus(t, postJSON(t, h, routesPath, addRouteBody("chat", "a"), nil), http.StatusOK)
	wantStatus(t, postJSON(t, h, routesPath, addRouteBody("chat-again", "a", "b"), nil), http.StatusOK)

	wantError(t, send(t, h, http.MethodDelete, upstreamsPath+"/a", "", nil), http.StatusConflict, "上游 a 还被 2 条路由使用（chat、chat-again）")
	// 上游还在，改它的地址也照常可以
	if ids := upstreamIDs(t, h, nil); !reflect.DeepEqual(ids, []string{"a", "b"}) {
		t.Errorf("上游不应被删掉，实际 %v", ids)
	}
	wantStatus(t, put(t, h, upstreamsPath+"/a", upstreamBody("a", "改个名字", "http://127.0.0.1:11434"), nil), http.StatusOK)

	// b 只被一条路由用着：删掉那条路由之后就能删了
	wantStatus(t, send(t, h, http.MethodDelete, routesPath+"/chat-again", "", nil), http.StatusOK)
	wantStatus(t, send(t, h, http.MethodDelete, upstreamsPath+"/b", "", nil), http.StatusOK)
	if ids := upstreamIDs(t, h, nil); !reflect.DeepEqual(ids, []string{"a"}) {
		t.Errorf("删掉之后应只剩上游 a，实际 %v", ids)
	}
}

// 模型列表先列路由（归属是网关自己），再列各上游的模型；和路由重名的模型只列路由那一条，请求它时走的也是路由。
func TestModels_WithRoutes(t *testing.T) {
	a, b, sv := twoOllamas(t)
	h := New(testOptions(sv)).Handler()
	wantStatus(t, postJSON(t, h, routesPath, addRouteBody("chat", "a"), nil), http.StatusOK)
	wantStatus(t, postJSON(t, h, routesPath, `{"name":"qwen2.5:7b","targets":[{"upstream":"b","model":"llama3.2:3b"}]}`, nil), http.StatusOK)

	rec := get(t, h, modelsPath)
	var got struct {
		Data []struct {
			ID      string `json:"id"`
			Created int64  `json:"created"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	decodeJSON(t, rec, &got)
	want := []struct{ id, owner string }{{"chat", gatewayOwner}, {"qwen2.5:7b", gatewayOwner}, {"llama3.2:3b", "a"}}
	if rec.Code != http.StatusOK || len(got.Data) != len(want) {
		t.Fatalf("不符合预期: %d %s", rec.Code, rec.Body)
	}
	for i, w := range want {
		// 路由不属于哪个上游，也没有创建时间
		if got.Data[i].ID != w.id || got.Data[i].OwnedBy != w.owner || (w.owner == gatewayOwner && got.Data[i].Created != 0) {
			t.Errorf("第 %d 项 = %+v，期望 %s / %s", i+1, got.Data[i], w.id, w.owner)
		}
	}

	// 请求一个和上游模型重名的路由：交给路由的目标，不是上游里那个同名的模型
	chat := postChat(t, h, `{"model":"qwen2.5:7b","messages":[{"role":"user","content":"你好"}]}`)
	if chat.Header().Get(upstreamHeader) != "b" || chat.Header().Get(modelHeader) != "llama3.2:3b" || b.request()["model"] != "llama3.2:3b" {
		t.Errorf("请求应按路由交给 b 上的 llama3.2:3b，实际响应头 %s=%q %s=%q", upstreamHeader, chat.Header().Get(upstreamHeader), modelHeader, chat.Header().Get(modelHeader))
	}
	if a.chats.Load() != 0 {
		t.Errorf("上游 a 不应收到请求，实际收到 %d 个", a.chats.Load())
	}
}

// 一条路由的目标全都失败：把第一个目标的错误返回给调用方，说明里带上其余目标为什么失败。
// 流式请求的失败发生在开工之前，所以也是正常的错误状态码，不是一条断掉的流。
func TestChatCompletions_AllRouteTargetsFail(t *testing.T) {
	a, b, sv := twoOllamas(t)
	h := New(testOptions(sv)).Handler()
	wantStatus(t, postJSON(t, h, routesPath,
		`{"name":"chat","targets":[{"upstream":"a","model":"missing"},{"upstream":"b","model":"missing","weight":1}]}`, nil), http.StatusOK)

	for _, stream := range []bool{false, true} {
		rec := postChat(t, h, fmt.Sprintf(`{"model":"chat","stream":%v,"messages":[{"role":"user","content":"你好"}]}`, stream))
		var failure chatError
		decodeJSON(t, rec, &failure)
		// 两个目标权重相同，先试哪个是随机的：以响应头里说的为准
		first, other := "a", "b"
		if rec.Header().Get(upstreamHeader) == "b" {
			first, other = "b", "a"
		}
		if rec.Code != http.StatusNotFound || failure.Error.Code == nil || *failure.Error.Code != "model_not_found" ||
			!strings.Contains(failure.Error.Message, "上游 "+first+" 找不到模型 missing") || !strings.Contains(failure.Error.Message, "上游 "+other+" 上的模型 missing") {
			t.Errorf("流式=%v：应按第一个目标的错误应答，并说明其余目标也失败了，实际 %d %s", stream, rec.Code, rec.Body)
		}
		// 失败的请求也说明交给了谁：第一个试过的目标
		if rec.Header().Get(upstreamHeader) != first || rec.Header().Get(modelHeader) != "missing" {
			t.Errorf("流式=%v：响应头 %s=%q %s=%q", stream, upstreamHeader, rec.Header().Get(upstreamHeader), modelHeader, rec.Header().Get(modelHeader))
		}
	}
	if a.chats.Load() != 2 || b.chats.Load() != 2 {
		t.Errorf("每个请求两个目标都该各试一次，实际 a=%d b=%d", a.chats.Load(), b.chats.Load())
	}
}

// 试一试：模型名命中路由时，按排在第一位的那个目标转换，并说明命中的路由和它有几个目标。
func TestRulesPreview_Routed(t *testing.T) {
	_, _, sv := twoOllamas(t)
	h := New(testOptions(sv)).Handler()
	wantStatus(t, postJSON(t, h, routesPath,
		`{"name":"chat","targets":[{"upstream":"a","model":"gemma3:4b"},{"upstream":"a","model":"qwen2.5:7b","weight":0}]}`, nil), http.StatusOK)
	const messages = `{"messages":[{"role":"user","content":"一"},{"role":"user","content":"二"}]}`

	var preview rulesPreview
	decodeJSON(t, postPreview(t, h, `{"model":"chat",`+messages[1:]), &preview)
	if preview.Model != "gemma3:4b" || preview.Family != "gemma" || preview.Upstream != "a" || preview.Route != "chat" || preview.RouteTargets != 2 {
		t.Errorf("应按第一个目标（gemma）转换并说明命中的路由，实际 %+v", preview)
	}
	if preview.After != "user" || len(preview.Messages) != 1 || preview.Messages[0].Content != "一\n\n二" {
		t.Errorf("gemma 的模板要求角色交替，连续的 user 应合并，实际 %+v", preview.Messages)
	}

	// 没有命中路由时不带路由信息
	var direct rulesPreview
	decodeJSON(t, postPreview(t, h, `{"model":"llama3.2:3b",`+messages[1:]), &direct)
	if direct.Route != "" || direct.RouteTargets != 0 || direct.Upstream != "a" || direct.Model != "llama3.2:3b" {
		t.Errorf("没有命中路由时不应带路由信息，实际 %+v", direct)
	}
}

// 经路由转发并换过目标的请求，转换记录里每个试过的目标各有一条：带着请求的模型名、路由名，失败的那条带着原因。
func TestRulesRecords_Routed(t *testing.T) {
	_, _, sv := twoOllamas(t)
	h := New(testOptions(sv)).Handler()
	wantStatus(t, postJSON(t, h, routesPath,
		`{"name":"chat","targets":[{"upstream":"a","model":"missing"},{"upstream":"b","model":"qwen2.5:7b","weight":0}]}`, nil), http.StatusOK)

	chat := postChat(t, h, `{"model":"chat","messages":[{"role":"user","content":"你好"}]}`)

	wantStatus(t, chat, http.StatusOK)
	rec := get(t, h, rulesRecordsPath)
	var got struct {
		Records []rulesRecord `json:"records"`
	}
	decodeJSON(t, rec, &got)
	if len(got.Records) != 2 {
		t.Fatalf("应只有 2 条记录（每个试过的目标一条），实际 %d: %s", len(got.Records), rec.Body)
	}
	ok, failed := got.Records[0], got.Records[1]
	if ok.RequestID != chat.Header().Get("X-Request-Id") || ok.RequestedModel != "chat" || ok.Model != "qwen2.5:7b" ||
		ok.Route != "chat" || ok.Upstream != "b" || ok.Error != "" {
		t.Errorf("应答的那条记录不符合预期: %+v", ok)
	}
	if failed.RequestID != ok.RequestID || failed.RequestedModel != "chat" || failed.Model != "missing" || failed.Route != "chat" ||
		failed.Upstream != "a" || !strings.Contains(failed.Error, "找不到模型") {
		t.Errorf("失败的那条记录应带上原因: %+v", failed)
	}
	if strings.Contains(rec.Body.String(), "你好") {
		t.Errorf("转换记录里不应出现消息内容: %s", rec.Body)
	}
}
