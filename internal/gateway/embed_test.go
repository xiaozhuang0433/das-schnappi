package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// embedReq 写一个向量请求的简写。
func embedReq(model string, input ...string) *llm.EmbedRequest {
	return &llm.EmbedRequest{Model: model, Input: input}
}

// 按模型名直接找上游：交给它，模型名原样传递；调用方的请求不被修改；向量请求没有消息结构，不留转换记录。
func TestEmbed_SingleUpstream(t *testing.T) {
	f := newFakeChat(t, nil, "embed-model")
	s, _ := newService(t, f.upstream("a"))
	req := embedReq("随便写个模型名", "你好", "再见")

	res, err := s.Embed(context.Background(), req, "REQ-E")

	if err != nil {
		t.Fatalf("Embed() 报错: %v", err)
	}
	if res == nil || res.Target.Upstream.ID != "a" || res.Target.Model != "随便写个模型名" {
		t.Fatalf("应答的目标不符合预期，实际 %+v", res)
	}
	if len(res.Embeddings) != 2 || len(res.Embeddings[1]) != 2 || res.Embeddings[1][0] != 0.1 {
		t.Errorf("向量不符合预期: %+v", res.Embeddings)
	}
	if want := (llm.Usage{PromptTokens: 6, TotalTokens: 6}); res.Usage != want {
		t.Errorf("用量 = %+v，期望 %+v", res.Usage, want)
	}
	if req.Model != "随便写个模型名" {
		t.Errorf("Embed() 不应改动调用方的请求，实际 model = %q", req.Model)
	}
	if got := f.requests(); len(got) != 1 || got[0].Model != "随便写个模型名" {
		t.Errorf("上游应收到的请求不符合预期: %+v", got)
	}
	if records := s.Records(); len(records) != 0 {
		t.Errorf("向量请求不应留转换记录，实际 %+v", records)
	}
}

// 模型名命中路由时交给路由的目标，模型名换成上游那边的。
func TestEmbed_RouteAliasesModel(t *testing.T) {
	f := newFakeChat(t, nil, "real-embed")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{f.upstream("a")},
		routing.Route{Name: "vec", Targets: []routing.Target{target("a", "real-embed", 1)}})

	res, err := s.Embed(context.Background(), embedReq("vec", "你好"), "")

	if err != nil {
		t.Fatalf("Embed() 报错: %v", err)
	}
	if res == nil || res.Target.Upstream.ID != "a" || res.Target.Model != "real-embed" {
		t.Errorf("应答的目标不符合预期，实际 %+v", res)
	}
	if got := f.requests(); len(got) != 1 || got[0].Model != "real-embed" {
		t.Errorf("上游应收到的模型名不符合预期: %+v", got)
	}
}

// 排在前面的目标失败了——连不上、返回了错误、应答的格式不对——就换下一个。
func TestEmbed_Failover(t *testing.T) {
	tests := []struct {
		name  string
		first func(t *testing.T) *fakeChat
	}{
		{"连不上", func(t *testing.T) *fakeChat {
			f := newFakeChat(t, nil, "m")
			f.srv.Close()
			return f
		}},
		{"返回了错误", func(t *testing.T) *fakeChat {
			f := newFakeChat(t, nil, "m")
			f.embed = embedFailWith(http.StatusInternalServerError, "boom")
			return f
		}},
		{"应答的格式不对：维数不是要求的", func(t *testing.T) *fakeChat {
			f := newFakeChat(t, nil, "m")
			f.embed = func(w http.ResponseWriter, inputs []string) { embedReply(w, len(inputs), 3) }
			return f
		}},
		{"应答的格式不对：条数对不上", func(t *testing.T) *fakeChat {
			f := newFakeChat(t, nil, "m")
			f.embed = func(w http.ResponseWriter, inputs []string) { embedReply(w, len(inputs)-1, 4) }
			return f
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := tt.first(t)
			b := newFakeChat(t, nil, "m")
			b.embed = func(w http.ResponseWriter, inputs []string) { embedReply(w, len(inputs), 4) }
			s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
				routing.Route{Name: "vec", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
			var logs strings.Builder
			s.logger = slog.New(slog.NewTextHandler(&logs, nil))
			dims := 4
			req := embedReq("vec", "你好", "再见")
			req.Dimensions = &dims

			res, err := s.Embed(context.Background(), req, "REQ-F")

			if err != nil {
				t.Fatalf("Embed() 报错: %v", err)
			}
			if res == nil || res.Target.Upstream.ID != "b" || len(res.Embeddings) != 2 || len(res.Embeddings[0]) != 4 {
				t.Errorf("应由第二个目标应答，实际 %+v", res)
			}
			if got := b.requests(); len(got) != 1 {
				t.Errorf("第二个目标应收到 1 个请求，实际 %d 个", len(got))
			}
			if !strings.Contains(logs.String(), "目标失败，换下一个") {
				t.Errorf("换目标时应记一条日志，实际:\n%s", logs.String())
			}
		})
	}
}

// 全部目标都失败：按第一个目标的错误返回，说明里带上其余目标失败的原因；
// 返回的结果说明第一个试过的目标（向量是空的）。
func TestEmbed_AllTargetsFail(t *testing.T) {
	a := newFakeChat(t, nil, "m")
	a.embed = embedFailWith(http.StatusNotFound, "model 'vec' not found")
	b := newFakeChat(t, nil, "m")
	b.srv.Close()
	c := newFakeChat(t, nil, "m")
	c.embed = embedFailWith(http.StatusBadRequest, "does not support embed")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b"), c.upstream("c")},
		routing.Route{Name: "vec", Targets: []routing.Target{target("a", "", 1), target("b", "real-b", 1), target("c", "", 0)}})

	res, err := s.Embed(context.Background(), embedReq("vec", "你好"), "")

	// 错误按第一个目标定的：a 找不到模型
	wantError(t, err, http.StatusNotFound, "model_not_found")
	var e *llm.Error
	errors.As(err, &e)
	for _, want := range []string{"上游 a 找不到模型 vec", "其它目标也试过了", "上游 b 上的模型 real-b", "连不上上游 b", "上游 c 上的模型 vec", "does not support embed"} {
		if !strings.Contains(e.Message, want) {
			t.Errorf("说明里应有 %q，实际 %q", want, e.Message)
		}
	}
	if res == nil || res.Target.Upstream.ID != "a" || len(res.Embeddings) != 0 {
		t.Errorf("应返回第一个试过的目标（没有向量），实际 %+v", res)
	}
}

func TestEmbed_NoUpstream(t *testing.T) {
	s, _ := newService(t)

	res, err := s.Embed(context.Background(), embedReq("m", "你好"), "")

	wantError(t, err, http.StatusServiceUnavailable, "no_upstream")
	if res != nil {
		t.Errorf("选不出去处时结果应为 nil，实际 %+v", res)
	}
}

func TestEmbed_ModelNotFound(t *testing.T) {
	a := newFakeChat(t, nil, "a-model")
	b := newFakeChat(t, nil, "b-model")
	s, _ := newService(t, a.upstream("a"), b.upstream("b"))

	res, err := s.Embed(context.Background(), embedReq("nope", "你好"), "")

	wantError(t, err, http.StatusNotFound, "model_not_found")
	if res != nil {
		t.Errorf("选不出去处时结果应为 nil，实际 %+v", res)
	}
	if len(a.requests()) != 0 || len(b.requests()) != 0 {
		t.Error("选不出去处时不应有上游收到请求")
	}
}

// 这类上游不支持向量：说明是哪个上游、哪种类型，请求没有发出去。
func TestEmbed_UnsupportedUpstreamType(t *testing.T) {
	original := embedProviderFor
	t.Cleanup(func() { embedProviderFor = original })
	var asked []upstream.Upstream
	embedProviderFor = func(u upstream.Upstream) (upstream.EmbedProvider, bool) {
		asked = append(asked, u)
		return nil, false
	}
	f := newFakeChat(t, nil, "m")
	s, _ := newService(t, f.upstream("a"))

	_, err := s.Embed(context.Background(), embedReq("m", "你好"), "")

	wantError(t, err, http.StatusInternalServerError, "unsupported_upstream")
	var e *llm.Error
	if errors.As(err, &e) && !strings.Contains(e.Message, "不支持向量") {
		t.Errorf("说明应指出这个上游不支持向量，实际 %q", e.Message)
	}
	if len(asked) != 1 || asked[0].ID != "a" {
		t.Errorf("应按这个目标去找适配器，实际 %+v", asked)
	}
	if len(f.requests()) != 0 {
		t.Error("请求不应发出去")
	}
}

// 调用方断开了：换了目标也没用，不再试别的目标。
func TestEmbed_CallerGoneDoesNotFailover(t *testing.T) {
	release := make(chan struct{})
	a := newFakeChat(t, nil, "m")
	a.embed = func(http.ResponseWriter, []string) { <-release }
	// 上游的处理器一直等到放行才返回；测试结束（包括 Embed 提前返回）后放行，假服务才关得掉
	t.Cleanup(func() { close(release) })
	b := newFakeChat(t, nil, "m")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "vec", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel)

	res, err := s.Embed(ctx, embedReq("vec", "你好"), "")

	wantError(t, err, http.StatusBadGateway, "upstream_unreachable")
	if res == nil || res.Target.Upstream.ID != "a" {
		t.Errorf("应返回出错的那个目标，实际 %+v", res)
	}
	if len(b.requests()) != 0 {
		t.Errorf("调用方断开之后不应再试别的目标，实际上游 b 收到 %d 个请求", len(b.requests()))
	}
}
