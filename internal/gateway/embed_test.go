package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// embedReq 写一个向量请求的简写：input 是 input 字段的写法，其余的字段放在 fields 里原样带上。
func embedReq(model, input string, fields map[string]json.RawMessage) *llm.EmbedRequest {
	all := map[string]json.RawMessage{"input": []byte(input)}
	maps.Copy(all, fields)
	return &llm.EmbedRequest{Model: model, Fields: all}
}

// vectorsOf 数出一份 OpenAI 格式的向量应答里的向量。
func vectorsOf(t *testing.T, body []byte) [][]float64 {
	t.Helper()
	var reply struct {
		Data []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatalf("应答不是 OpenAI 格式的向量应答: %v（%s）", err, body)
	}
	out := make([][]float64, 0, len(reply.Data))
	for _, d := range reply.Data {
		out = append(out, d.Embedding)
	}
	return out
}

// 按模型名直接找上游：交给它，模型名原样传递；请求里别的字段和上游的应答都是原样；调用方的请求不被修改；
// 向量请求没有消息结构，不留转换记录。
func TestEmbed_SingleUpstream(t *testing.T) {
	f := newFakeChat(t, nil, "embed-model")
	s, _ := newService(t, f.upstream("a"))
	req := embedReq("随便写个模型名", `["你好", "再见"]`, map[string]json.RawMessage{"dimensions": []byte(`4`), "encoding_format": []byte(`"float"`)})

	res, err := s.Embed(context.Background(), req, "REQ-E")

	if err != nil {
		t.Fatalf("Embed() 报错: %v", err)
	}
	if res == nil || res.Target.Upstream.ID != "a" || res.Target.Model != "随便写个模型名" {
		t.Fatalf("应答的目标不符合预期，实际 %+v", res)
	}
	// 应答原样：模型名还是上游写的那个（换回调用方请求的名字是接口那一层的事）
	want := `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.1]},{"object":"embedding","index":1,"embedding":[0.1,0.1]}],"model":"m","usage":{"prompt_tokens":6,"total_tokens":6}}`
	if string(res.Body) != want {
		t.Errorf("应答不符合预期:\n实际 %s\n期望 %s", res.Body, want)
	}
	if req.Model != "随便写个模型名" {
		t.Errorf("Embed() 不应改动调用方的请求，实际 model = %q", req.Model)
	}
	// 请求里网关不解释的字段原样带到
	wantBody := `{"dimensions":4,"encoding_format":"float","input":["你好", "再见"],"model":"随便写个模型名"}`
	if got := f.embeds(); len(got) != 1 || got[0].Model != "随便写个模型名" || got[0].Inputs != 2 || got[0].Body != wantBody {
		t.Errorf("上游应收到的请求不符合预期:\n实际 %+v\n期望 model=随便写个模型名 inputs=2 body=%s", got, wantBody)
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

	res, err := s.Embed(context.Background(), embedReq("vec", `"你好"`, nil), "")

	if err != nil {
		t.Fatalf("Embed() 报错: %v", err)
	}
	if res == nil || res.Target.Upstream.ID != "a" || res.Target.Model != "real-embed" {
		t.Fatalf("应答的目标不符合预期，实际 %+v", res)
	}
	if got := f.embeds(); len(got) != 1 || got[0].Model != "real-embed" {
		t.Errorf("上游应收到的模型名不符合预期: %+v", got)
	}
	// 应答里写的是上游那边的模型名，原样带着
	if !strings.Contains(string(res.Body), `"model":"m"`) {
		t.Errorf("应答不符合预期: %s", res.Body)
	}
}

// 排在前面的目标失败了——连不上、返回了错误、应答的格式不对、应答里是一条错误——就换下一个。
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
		{"应答的格式不对", func(t *testing.T) *fakeChat {
			f := newFakeChat(t, nil, "m")
			f.embed = func(w http.ResponseWriter) { _, _ = w.Write([]byte("<html>登录页</html>")) }
			return f
		}},
		{"应答里是一条错误", func(t *testing.T) *fakeChat {
			f := newFakeChat(t, nil, "m")
			f.embed = func(w http.ResponseWriter) {
				_, _ = w.Write([]byte(`{"error":{"message":"dimensions 2000 exceeds embedding length 1024","type":"api_error"}}`))
			}
			return f
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := tt.first(t)
			b := newFakeChat(t, nil, "m")
			b.embed = func(w http.ResponseWriter) { embedReply(w, 2, 4) }
			s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
				routing.Route{Name: "vec", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
			var logs strings.Builder
			s.logger = slog.New(slog.NewTextHandler(&logs, nil))

			res, err := s.Embed(context.Background(), embedReq("vec", `["你好", "再见"]`, map[string]json.RawMessage{"dimensions": []byte(`4`)}), "REQ-F")

			if err != nil {
				t.Fatalf("Embed() 报错: %v", err)
			}
			if res == nil || res.Target.Upstream.ID != "b" {
				t.Fatalf("应由第二个目标应答，实际 %+v", res)
			}
			// 是 b 的应答：两条四维的向量
			if vectors := vectorsOf(t, res.Body); len(vectors) != 2 || len(vectors[0]) != 4 {
				t.Errorf("应答不符合预期: %s", res.Body)
			}
			if got := b.embeds(); len(got) != 1 || got[0].Body != `{"dimensions":4,"input":["你好", "再见"],"model":"vec"}` {
				t.Errorf("第二个目标应收到的请求不符合预期: %+v", got)
			}
			if !strings.Contains(logs.String(), "目标失败，换下一个") {
				t.Errorf("换目标时应记一条日志，实际:\n%s", logs.String())
			}
		})
	}
}

// 上游给的向量的条数、维数合不合预期，网关不检查：原样交回，也不因此换目标。
func TestEmbed_RelaysReplyAsIs(t *testing.T) {
	a := newFakeChat(t, nil, "m")
	a.embed = func(w http.ResponseWriter) { embedReply(w, 1, 3) }
	b := newFakeChat(t, nil, "m")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "vec", Targets: []routing.Target{target("a", "", 1), target("b", "", 0)}})

	res, err := s.Embed(context.Background(), embedReq("vec", `["你好", "再见"]`, nil), "")

	if err != nil {
		t.Fatalf("Embed() 报错: %v", err)
	}
	// 要了两条，上游只给了一条三维的：照原样交回
	if res == nil || res.Target.Upstream.ID != "a" {
		t.Fatalf("应由上游 a 应答，实际 %+v", res)
	}
	if vectors := vectorsOf(t, res.Body); len(vectors) != 1 || len(vectors[0]) != 3 {
		t.Errorf("应答应原样交回，实际 %s", res.Body)
	}
	if len(b.embeds()) != 0 {
		t.Errorf("不应换目标，实际上游 b 收到 %d 个请求", len(b.embeds()))
	}
}

// 全部目标都失败：按第一个目标的错误返回，说明里带上其余目标失败的原因；
// 返回的结果说明第一个试过的目标（应答是空的）。
func TestEmbed_AllTargetsFail(t *testing.T) {
	a := newFakeChat(t, nil, "m")
	a.embed = embedFailWith(http.StatusNotFound, "model 'vec' not found")
	b := newFakeChat(t, nil, "m")
	b.srv.Close()
	c := newFakeChat(t, nil, "m")
	c.embed = embedFailWith(http.StatusBadRequest, "does not support embed")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b"), c.upstream("c")},
		routing.Route{Name: "vec", Targets: []routing.Target{target("a", "", 1), target("b", "real-b", 1), target("c", "", 0)}})

	res, err := s.Embed(context.Background(), embedReq("vec", `"你好"`, nil), "")

	// 错误按第一个目标定的：a 找不到模型
	wantError(t, err, http.StatusNotFound, "model_not_found")
	var e *llm.Error
	if !errors.As(err, &e) {
		t.Fatalf("应返回 *llm.Error，实际 %T: %v", err, err)
	}
	for _, want := range []string{"上游 a 找不到模型 vec", "其它目标也试过了", "上游 b 上的模型 real-b", "连不上上游 b", "上游 c 上的模型 vec", "does not support embed"} {
		if !strings.Contains(e.Message, want) {
			t.Errorf("说明里应有 %q，实际 %q", want, e.Message)
		}
	}
	if res == nil || res.Target.Upstream.ID != "a" || len(res.Body) != 0 {
		t.Errorf("应返回第一个试过的目标（没有应答），实际 %+v", res)
	}
}

func TestEmbed_NoUpstream(t *testing.T) {
	s, _ := newService(t)

	res, err := s.Embed(context.Background(), embedReq("m", `"你好"`, nil), "")

	wantError(t, err, http.StatusServiceUnavailable, "no_upstream")
	if res != nil {
		t.Errorf("选不出去处时结果应为 nil，实际 %+v", res)
	}
}

func TestEmbed_ModelNotFound(t *testing.T) {
	a := newFakeChat(t, nil, "a-model")
	b := newFakeChat(t, nil, "b-model")
	s, _ := newService(t, a.upstream("a"), b.upstream("b"))

	res, err := s.Embed(context.Background(), embedReq("nope", `"你好"`, nil), "")

	wantError(t, err, http.StatusNotFound, "model_not_found")
	if res != nil {
		t.Errorf("选不出去处时结果应为 nil，实际 %+v", res)
	}
	if len(a.embeds()) != 0 || len(b.embeds()) != 0 {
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

	_, err := s.Embed(context.Background(), embedReq("m", `"你好"`, nil), "")

	wantError(t, err, http.StatusInternalServerError, "unsupported_upstream")
	var e *llm.Error
	if errors.As(err, &e) && !strings.Contains(e.Message, "不支持向量") {
		t.Errorf("说明应指出这个上游不支持向量，实际 %q", e.Message)
	}
	if len(asked) != 1 || asked[0].ID != "a" {
		t.Errorf("应按这个目标去找适配器，实际 %+v", asked)
	}
	if len(f.embeds()) != 0 {
		t.Error("请求不应发出去")
	}
}

// 调用方断开了：换了目标也没用，不再试别的目标。
func TestEmbed_CallerGoneDoesNotFailover(t *testing.T) {
	release := make(chan struct{})
	a := newFakeChat(t, nil, "m")
	a.embed = func(http.ResponseWriter) { <-release }
	// 上游的处理器一直等到放行才返回；测试结束（包括 Embed 提前返回）后放行，假服务才关得掉
	t.Cleanup(func() { close(release) })
	b := newFakeChat(t, nil, "m")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "vec", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel)

	res, err := s.Embed(ctx, embedReq("vec", `"你好"`, nil), "")

	wantError(t, err, http.StatusBadGateway, "upstream_unreachable")
	if res == nil || res.Target.Upstream.ID != "a" {
		t.Errorf("应返回出错的那个目标，实际 %+v", res)
	}
	if len(b.embeds()) != 0 {
		t.Errorf("调用方断开之后不应再试别的目标，实际上游 b 收到 %d 个请求", len(b.embeds()))
	}
}
