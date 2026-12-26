package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// tagsServer 是一个只会应答 /api/tags 的测试服务，记录自己被请求了多少次。
type tagsServer struct {
	url   string
	calls atomic.Int32
	srv   *httptest.Server
}

func newTagsServer(t *testing.T, models ...string) *tagsServer {
	t.Helper()
	body := `{"models":[`
	for i, m := range models {
		if i > 0 {
			body += ","
		}
		body += `{"model":"` + m + `","details":{"family":"test"}}`
	}
	body += `]}`
	ts := &tagsServer{}
	ts.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		ts.calls.Add(1)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ts.srv.Close)
	ts.url = ts.srv.URL
	return ts
}

func (ts *tagsServer) upstream(id string) upstream.Upstream {
	return upstream.Upstream{ID: id, Type: upstream.TypeOllama, BaseURL: ts.url}
}

func newService(t *testing.T, us ...upstream.Upstream) (*Service, *modelIndex) {
	t.Helper()
	m, err := upstream.NewManager(us)
	if err != nil {
		t.Fatalf("上游配置: %v", err)
	}
	s := New(m, nil, nil)
	// 测试里把缓存时间固定住，需要过期时再手动拨时钟
	s.models.ttl = time.Minute
	s.models.now = time.Now
	return s, s.models
}

func wantError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var e *llm.Error
	if !errors.As(err, &e) {
		t.Fatalf("应返回 *llm.Error，实际 %T: %v", err, err)
	}
	if e.Status != status || e.Code != code {
		t.Errorf("status=%d code=%q，期望 status=%d code=%q（%s）", e.Status, e.Code, status, code, e.Message)
	}
}

func TestPrepare_NoUpstream(t *testing.T) {
	s, _ := newService(t)

	_, err := s.Prepare(context.Background(), &llm.ChatRequest{Model: "m"}, "")

	wantError(t, err, http.StatusServiceUnavailable, "no_upstream")
}

func TestPrepare_SingleUpstream(t *testing.T) {
	a := newTagsServer(t, "a-model")
	s, _ := newService(t, a.upstream("a"))
	req := &llm.ChatRequest{
		Model: "随便写个模型名",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: "你好"},
			{Role: llm.RoleSystem, Content: "位置靠后的指令"},
		},
	}

	call, err := s.Prepare(context.Background(), req, "")

	if err != nil {
		t.Fatalf("Prepare() 报错: %v", err)
	}
	if call.Target.Upstream.ID != "a" || call.Target.Model != "随便写个模型名" {
		t.Errorf("只有一个上游时应直接交给它，模型名原样传递，实际 %+v", call.Target)
	}
	// 只有一个上游时不需要查模型列表
	if a.calls.Load() != 0 {
		t.Errorf("只有一个上游时不应去查模型列表，实际查了 %d 次", a.calls.Load())
	}
	if call.provider == nil {
		t.Error("应带上这类上游的对话适配器")
	}
	// 结构转换已经做过：system 被挪到了最前面，并留下了改动记录
	if req.Messages[0].Role != llm.RoleSystem || len(call.Changes) != 1 || call.Changes[0].Rule != "system-first" {
		t.Errorf("转换规则应已应用，实际消息 %+v，改动记录 %+v", req.Messages, call.Changes)
	}
}

func TestPrepare_PicksUpstreamByModel(t *testing.T) {
	a := newTagsServer(t, "a-model", "shared")
	b := newTagsServer(t, "b-model", "shared")
	s, _ := newService(t, a.upstream("a"), b.upstream("b"))
	ctx := context.Background()

	tests := []struct {
		model string
		want  string
	}{
		{"a-model", "a"},
		{"b-model", "b"},
		// 重名的模型归配置里靠前的上游
		{"shared", "a"},
	}
	for _, tt := range tests {
		call, err := s.Prepare(ctx, &llm.ChatRequest{Model: tt.model, Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}, "")
		if err != nil {
			t.Fatalf("模型 %s: %v", tt.model, err)
		}
		if call.Target.Upstream.ID != tt.want || call.Target.Model != tt.model {
			t.Errorf("模型 %s 应交给上游 %s，实际 %+v", tt.model, tt.want, call.Target)
		}
	}

	// 连续几次请求，每个上游的模型列表只查了一次（走了缓存）
	if a.calls.Load() != 1 || b.calls.Load() != 1 {
		t.Errorf("模型列表应各查 1 次，实际 a=%d b=%d", a.calls.Load(), b.calls.Load())
	}

	_, err := s.Prepare(ctx, &llm.ChatRequest{Model: "ghost"}, "")
	wantError(t, err, http.StatusNotFound, "model_not_found")
	var e *llm.Error
	if errors.As(err, &e) && (e.Param != "model" || !strings.Contains(e.Message, "ghost")) {
		t.Errorf("找不到模型时应指出是哪个参数、哪个模型，实际 %+v", e)
	}
}

func TestPrepare_UpstreamsUnreachable(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	dead := upstream.Upstream{ID: "dead", Type: upstream.TypeOllama, BaseURL: closed.URL}

	t.Run("全部问不到", func(t *testing.T) {
		s, _ := newService(t, dead, upstream.Upstream{ID: "dead-too", Type: upstream.TypeOllama, BaseURL: closed.URL})

		_, err := s.Prepare(context.Background(), &llm.ChatRequest{Model: "m"}, "")

		// 应该说清楚是上游连不上，而不是说模型不存在
		wantError(t, err, http.StatusBadGateway, "upstream_unreachable")
	})

	t.Run("一部分问不到，其余上游里没有这个模型", func(t *testing.T) {
		s, _ := newService(t, dead, newTagsServer(t, "b-model").upstream("b"))

		_, err := s.Prepare(context.Background(), &llm.ChatRequest{Model: "ghost"}, "")

		wantError(t, err, http.StatusNotFound, "model_not_found")
	})
}

func TestModelIndex(t *testing.T) {
	a := newTagsServer(t, "a-model")
	_, models := newService(t, a.upstream("a"))
	ctx := context.Background()

	_, _ = models.List(ctx, "a")
	_, _ = models.List(ctx, "a")
	if a.calls.Load() != 1 {
		t.Fatalf("缓存新鲜时不应重复请求上游，实际请求了 %d 次", a.calls.Load())
	}

	// 缓存过期后重新去取
	current := time.Now()
	models.now = func() time.Time { return current }
	current = current.Add(2 * time.Minute)
	_, _ = models.List(ctx, "a")
	if a.calls.Load() != 2 {
		t.Errorf("缓存过期后应重新请求上游，实际请求了 %d 次", a.calls.Load())
	}

	// 上游连不上了：沿用上一次的列表
	a.srv.Close()
	current = current.Add(2 * time.Minute)
	list, err := models.List(ctx, "a")
	if err != nil || len(list) != 1 || list[0].ID != "a-model" {
		t.Errorf("上游不可用时应沿用上一次的模型列表，实际 %v, %v", list, err)
	}

	// 没有这个上游
	if _, err := models.List(ctx, "ghost"); !errors.Is(err, upstream.ErrNotFound) {
		t.Errorf("不存在上游应返回 ErrNotFound，实际 %v", err)
	}
}

func TestModels(t *testing.T) {
	a := newTagsServer(t, "a-model", "shared")
	b := newTagsServer(t, "b-model", "shared")
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	s, _ := newService(t, a.upstream("a"), b.upstream("b"), upstream.Upstream{ID: "dead", Type: upstream.TypeOllama, BaseURL: closed.URL})

	got := s.Models(context.Background())

	want := []string{"a/a-model", "a/shared", "b/b-model"}
	if len(got) != len(want) {
		t.Fatalf("得到 %d 项，期望 %d 项: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if key := got[i].Upstream.ID + "/" + got[i].Model.ID; key != w {
			t.Errorf("第 %d 项 = %s，期望 %s", i+1, key, w)
		}
	}

	// 没有上游时返回空列表而不是 nil
	empty, _ := newService(t)
	if models := empty.Models(context.Background()); models == nil || len(models) != 0 {
		t.Errorf("没有上游时应返回空列表，实际 %#v", models)
	}
}

// 按名字查模型详情：名单和模型列表一致，重名的归配置里靠前的上游，没有的返回 404。
func TestModel(t *testing.T) {
	a := newTagsServer(t, "a-model", "shared", "Qwen/Qwen3-8B")
	b := newTagsServer(t, "b-model", "shared")
	s, _ := newService(t, a.upstream("a"), b.upstream("b"))
	ctx := context.Background()

	tests := []struct {
		model string
		want  string // 提供这个模型的上游
	}{
		{"a-model", "a"},
		{"b-model", "b"},
		{"shared", "a"},
		// 名字里带斜杠的
		{"Qwen/Qwen3-8B", "a"},
	}
	for _, tt := range tests {
		entry, err := s.Model(ctx, tt.model)
		if err != nil {
			t.Fatalf("模型 %s: %v", tt.model, err)
		}
		if entry.Route != "" || entry.Model.ID != tt.model || entry.Upstream.ID != tt.want {
			t.Errorf("模型 %s 应是上游 %s 提供的，实际 %+v", tt.model, tt.want, entry)
		}
	}

	// 查详情和列表对得上：列表里的每一项都查得到，而且是同一项
	for _, listed := range s.Models(ctx) {
		got, err := s.Model(ctx, listed.Model.ID)
		if err != nil || got != listed {
			t.Errorf("列表里的 %s 查详情得到 %+v, %v，期望 %+v", listed.Model.ID, got, err, listed)
		}
	}

	_, err := s.Model(ctx, "ghost")
	wantError(t, err, http.StatusNotFound, "model_not_found")
	var e *llm.Error
	if errors.As(err, &e) && (e.Param != "model" || !strings.Contains(e.Message, "ghost")) {
		t.Errorf("查不到模型时应指出是哪个参数、哪个模型，实际 %+v", e)
	}

	// 只有一个上游时，对话请求里随便写的模型名会交给上游，但详情里查不到：详情和列表一样，只认名单
	single, _ := newService(t, a.upstream("only"))
	if _, err := single.Model(ctx, "随便写个模型名"); err == nil {
		t.Error("名单里没有的模型不应查到详情")
	}
}

// 模型名是路由名时查到的是这条路由，哪怕有上游提供了同名的模型。
func TestModel_RouteWinsOverSameNamedModel(t *testing.T) {
	a := newFakeChat(t, nil, "a-model", "shared")
	s := newRouted(t, nil, []upstream.Upstream{a.upstream("a")},
		routing.Route{Name: "shared", Targets: []routing.Target{target("a", "a-model", 1)}})

	entry, err := s.Model(context.Background(), "shared")
	if err != nil {
		t.Fatalf("Model() 报错: %v", err)
	}
	if entry.Route != "shared" || entry.Model.ID != "shared" || entry.Upstream.ID != "" {
		t.Errorf("和路由重名的模型应查到路由，实际 %+v", entry)
	}
}

func TestTranslateUpstream(t *testing.T) {
	call := &Call{Target: Target{Upstream: upstream.Upstream{ID: "gpu"}, Model: "qwen2.5:7b"}}

	tests := []struct {
		name   string
		err    error
		status int
		code   string
		param  string
		want   string
	}{
		{"连不上", &upstream.Error{Kind: upstream.ErrUnreachable, Message: "连接不上 http://x: connection refused"}, 502, "upstream_unreachable", "", "连不上上游 gpu: 连接不上 http://x: connection refused"},
		{"响应格式不对", &upstream.Error{Kind: upstream.ErrBadResponse, Message: "x"}, 502, "upstream_bad_response", "", "上游 gpu 的响应不是预期的格式"},
		{"上游认为请求不合法", &upstream.Error{Kind: upstream.ErrUpstream, Status: 400, UpstreamMessage: "invalid prompt"}, 400, "", "", "上游拒绝了请求: invalid prompt"},
		{"上游找不到模型", &upstream.Error{Kind: upstream.ErrUpstream, Status: 404, UpstreamMessage: "model 'qwen2.5:7b' not found"}, 404, "model_not_found", "model", "上游 gpu 找不到模型 qwen2.5:7b: model 'qwen2.5:7b' not found"},
		{"上游在应答里报错", &upstream.Error{Kind: upstream.ErrUpstream, UpstreamMessage: "模型加载失败"}, 502, "upstream_error", "", "上游 gpu 在应答里返回了错误: 模型加载失败"},
		{"上游不让访问", &upstream.Error{Kind: upstream.ErrUpstream, Status: 403}, 502, "upstream_forbidden", "", "拒绝"},
		{"上游内部错误", &upstream.Error{Kind: upstream.ErrUpstream, Status: 500, UpstreamMessage: "boom"}, 502, "upstream_error", "", "上游 gpu 出错（HTTP 500）: boom"},
		{"网关内部的错误", errors.New("数据库密码是 123456"), 500, "internal_error", "", "网关内部错误"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := translateUpstream(tt.err, call.Target)

			wantError(t, err, tt.status, tt.code)
			var e *llm.Error
			errors.As(err, &e)
			if e.Param != tt.param || !strings.Contains(e.Message, tt.want) {
				t.Errorf("param=%q 说明=%q，期望 param=%q 包含 %q", e.Param, e.Message, tt.param, tt.want)
			}
			if strings.Contains(e.Message, "123456") {
				t.Error("网关内部的错误不应把细节透给调用方")
			}
		})
	}
}

func TestCall_PassesThroughCallerErrors(t *testing.T) {
	// 适配器返回的、已经是给调用方的错误应原样返回
	caller := llm.BadParameter("model", "x")
	if err := (&Call{provider: &fakeChatProvider{err: caller}}).Chat(context.Background(), &llm.ChatRequest{}, nil); !errors.Is(err, caller) {
		t.Errorf("*llm.Error 应原样返回，实际 %v", err)
	}

	// 适配器在调用 emit 时拿到的错误（调用方断开了）也应原样返回，不能被当成上游或网关的错误
	stop := errors.New("调用方已经断开")
	err := (&Call{provider: &fakeChatProvider{}}).Chat(context.Background(), &llm.ChatRequest{}, func([]byte) error {
		return stop
	})
	if !errors.Is(err, stop) {
		t.Errorf("emit 的错误应原样返回，实际 %v", err)
	}
}

// fakeChatProvider 是一个假的对话适配器：有预设的错误就返回它，否则调用一次 emit。
type fakeChatProvider struct{ err error }

func (f *fakeChatProvider) Chat(_ context.Context, _ upstream.Upstream, _ *llm.ChatRequest, emit func([]byte) error) error {
	if f.err != nil {
		return f.err
	}
	return emit([]byte("片段"))
}

// Prepare 记下一条转换记录：发给了谁、认成了哪个家族、转换前后的角色序列、命中了哪些规则。不记消息内容。
func TestPrepare_RecordsTransform(t *testing.T) {
	a := newTagsServer(t, "gemma3:4b")
	s, _ := newService(t, a.upstream("a"))
	req := &llm.ChatRequest{Model: "gemma3:4b", Messages: []llm.Message{
		{Role: llm.RoleUser, Content: "这是不该出现在记录里的内容"},
		{Role: llm.RoleSystem, Content: "指令"},
		{Role: llm.RoleUser, Content: "继续"},
	}}

	call, err := s.Prepare(context.Background(), req, "REQ-1")

	if err != nil {
		t.Fatalf("Prepare() 报错: %v", err)
	}
	if call.Family != "gemma" || call.Before != "user, system, user" || call.After != "system, user" {
		t.Errorf("调用上应带上家族和转换前后的角色序列，实际 family=%q before=%q after=%q", call.Family, call.Before, call.After)
	}

	records := s.Records()
	if len(records) != 1 {
		t.Fatalf("应记下 1 条转换记录，实际 %d", len(records))
	}
	rec := records[0]
	if rec.RequestID != "REQ-1" || rec.Model != "gemma3:4b" || rec.Family != "gemma" || rec.Upstream != "a" ||
		rec.Before != "user, system, user" || rec.After != "system, user" || rec.Time.IsZero() {
		t.Errorf("转换记录不符合预期: %+v", rec)
	}
	// gemma 家族的两条规则都改到了请求：system 置顶之后，剩下的两条 user 合并成一条
	var ids []string
	for _, c := range rec.Changes {
		ids = append(ids, c.Rule)
		if c.Detail == "" {
			t.Errorf("改动记录缺少说明: %+v", c)
		}
	}
	if !reflect.DeepEqual(ids, []string{"system-first", "merge-same-role"}) {
		t.Errorf("转换记录里的改动不符合预期: %+v", rec.Changes)
	}
	for _, c := range rec.Changes {
		if strings.Contains(c.Detail, "不该出现") {
			t.Errorf("转换记录里不应出现消息内容: %q", c.Detail)
		}
	}

	// 没有改动的请求也留一条记录：能看出请求原样发了出去
	if _, err := s.Prepare(context.Background(), &llm.ChatRequest{Model: "gemma3:4b", Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}}}, "REQ-2"); err != nil {
		t.Fatalf("Prepare() 报错: %v", err)
	}
	records = s.Records()
	if len(records) != 2 || records[0].RequestID != "REQ-2" || len(records[0].Changes) != 0 || records[1].RequestID != "REQ-1" {
		t.Errorf("记录应是最新的在前，实际 %+v", records)
	}
}

// 模型被认成哪个家族，决定只对这个家族生效的规则用不用得上。
func TestPrepare_FamilyScopedRule(t *testing.T) {
	s, _ := newService(t, newTagsServer(t).upstream("a"))
	messages := func() []llm.Message {
		return []llm.Message{{Role: llm.RoleUser, Content: "一"}, {Role: llm.RoleUser, Content: "二"}}
	}

	// Gemma 的模板要求角色交替：连续的 user 消息合并
	req := &llm.ChatRequest{Model: "gemma3:4b", Messages: messages()}
	call, err := s.Prepare(context.Background(), req, "")
	if err != nil {
		t.Fatalf("Prepare() 报错: %v", err)
	}
	if call.Family != "gemma" || len(req.Messages) != 1 || req.Messages[0].Content != "一\n\n二" || len(call.Changes) != 1 || call.Changes[0].Rule != "merge-same-role" {
		t.Errorf("gemma 家族的模型应合并连续的同角色消息，实际 family=%q 消息 %+v 改动 %+v", call.Family, req.Messages, call.Changes)
	}

	// Qwen 的模板接受连续的同角色消息：不动
	req = &llm.ChatRequest{Model: "qwen2.5:7b", Messages: messages()}
	call, err = s.Prepare(context.Background(), req, "")
	if err != nil {
		t.Fatalf("Prepare() 报错: %v", err)
	}
	if call.Family != "qwen" || len(req.Messages) != 2 || len(call.Changes) != 0 {
		t.Errorf("qwen 家族的模型不应合并连续的同角色消息，实际 family=%q 消息 %+v 改动 %+v", call.Family, req.Messages, call.Changes)
	}
}

func TestPreview(t *testing.T) {
	ctx := context.Background()

	t.Run("选得出上游", func(t *testing.T) {
		s, _ := newService(t, newTagsServer(t).upstream("a"))

		got := s.Preview(ctx, &llm.ChatRequest{Model: "gemma3:4b", Messages: []llm.Message{{Role: llm.RoleUser, Content: "一"}, {Role: llm.RoleUser, Content: "二"}}})

		if got.Model != "gemma3:4b" || got.Family != "gemma" || got.Upstream != "a" || got.Before != "user, user" || got.After != "user" {
			t.Errorf("试一试的结果不符合预期: %+v", got)
		}
		if len(got.Messages) != 1 || got.Messages[0].Content != "一\n\n二" || len(got.Changes) != 1 || got.Changes[0].Rule != "merge-same-role" {
			t.Errorf("应带上转换之后的消息和改动: %+v %+v", got.Messages, got.Changes)
		}
	})

	t.Run("没有配置上游也能试", func(t *testing.T) {
		s, _ := newService(t)

		got := s.Preview(ctx, &llm.ChatRequest{Model: "qwen2.5:7b", Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}, {Role: llm.RoleSystem, Content: "指令"}, {Role: llm.RoleUser, Content: "继续"}}})

		if got.Upstream != "" || got.Model != "qwen2.5:7b" || got.Family != "qwen" || got.After != "system, user, user" || len(got.Changes) != 1 {
			t.Errorf("没有上游时应按调用方给的模型名照常转换，实际 %+v", got)
		}
	})

	t.Run("不留记录、不计命中", func(t *testing.T) {
		s, _ := newService(t, newTagsServer(t).upstream("a"))
		hits := func() (total int64) {
			for _, r := range s.transform.Rules() {
				total += r.Hits
			}
			return total
		}

		s.Preview(ctx, &llm.ChatRequest{Model: "qwen2.5:7b", Messages: []llm.Message{{Role: llm.RoleUser, Content: "你好"}, {Role: llm.RoleSystem, Content: "指令"}}})

		if len(s.Records()) != 0 || hits() != 0 {
			t.Errorf("试一试不应留下转换记录或计入命中次数，实际记录 %d 条，命中 %d 次", len(s.Records()), hits())
		}
	})
}

// Rules 与 Families 是给管理接口用的：原样给出全部内置规则和模型家族的说明与状态。
func TestRulesAndFamilies(t *testing.T) {
	s, _ := newService(t)

	if rules := s.Rules(); len(rules) != len(transform.BuiltinRules()) {
		t.Errorf("应返回全部内置规则，实际 %d 条", len(rules))
	}

	families := s.Families()
	if len(families) != len(transform.Families()) {
		t.Errorf("应返回全部内置的模型家族，实际 %d 个", len(families))
	}
	for _, f := range families {
		if f.ID == "gemma" && !reflect.DeepEqual(f.Rules, []string{"developer-to-system", "system-first", "merge-same-role"}) {
			t.Errorf("gemma 家族会用上的规则 = %v", f.Rules)
		}
	}
}

// 上游在控制台里被改了地址或者被删掉之后，原来缓存的模型列表不能再拿来用。
func TestModelIndex_FollowsUpstreamChanges(t *testing.T) {
	old := newTagsServer(t, "old-model")
	replacement := newTagsServer(t, "new-model")
	s, models := newService(t, old.upstream("a"))
	ctx := context.Background()

	if list, _ := models.List(ctx, "a"); len(list) != 1 || list[0].ID != "old-model" {
		t.Fatalf("应先取到原来的模型列表，实际 %+v", list)
	}

	// 改地址：缓存还新鲜，但上游已经不是原来那个了，要重新去取
	if err := s.upstreams.Replace([]upstream.Upstream{replacement.upstream("a")}); err != nil {
		t.Fatalf("Replace() 报错: %v", err)
	}
	if list, _ := models.List(ctx, "a"); len(list) != 1 || list[0].ID != "new-model" {
		t.Errorf("改了地址之后应取到新地址下的模型，实际 %+v", list)
	}
	if replacement.calls.Load() != 1 {
		t.Errorf("应当只向新地址取一次，实际 %d 次", replacement.calls.Load())
	}
	if list, _ := models.List(ctx, "a"); replacement.calls.Load() != 1 || len(list) != 1 {
		t.Errorf("没再改动时应当沿用缓存，实际请求了 %d 次", replacement.calls.Load())
	}

	// 只改显示名称：地址没变，缓存照旧可用
	renamed := replacement.upstream("a")
	renamed.Name = "改个名字"
	if err := s.upstreams.Replace([]upstream.Upstream{renamed}); err != nil {
		t.Fatalf("Replace() 报错: %v", err)
	}
	if _, err := models.List(ctx, "a"); err != nil || replacement.calls.Load() != 1 {
		t.Errorf("只改名字不应重新取模型列表，实际请求了 %d 次（%v）", replacement.calls.Load(), err)
	}

	// 删掉：找不到了
	if err := s.upstreams.Replace(nil); err != nil {
		t.Fatalf("Replace() 报错: %v", err)
	}
	if _, err := models.List(ctx, "a"); !errors.Is(err, upstream.ErrNotFound) {
		t.Errorf("上游删掉之后应返回 ErrNotFound，实际: %v", err)
	}
	if entries := len(s.models.entries); entries != 0 {
		t.Errorf("删掉的上游，它的缓存也应清掉，实际还剩 %d 项", entries)
	}
}

// 上游改了地址但新地址连不上：不能拿旧地址下的模型列表充数。
func TestModelIndex_DoesNotReuseStaleListAfterAddressChange(t *testing.T) {
	old := newTagsServer(t, "old-model")
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	dead := upstream.Upstream{ID: "a", Type: upstream.TypeOllama, BaseURL: closed.URL}
	s, models := newService(t, old.upstream("a"))
	ctx := context.Background()

	if _, err := models.List(ctx, "a"); err != nil {
		t.Fatalf("先取一次: %v", err)
	}
	if err := s.upstreams.Replace([]upstream.Upstream{dead}); err != nil {
		t.Fatalf("Replace() 报错: %v", err)
	}
	if list, err := models.List(ctx, "a"); err == nil {
		t.Errorf("新地址连不上时应报错，实际拿到了 %+v", list)
	}
}
