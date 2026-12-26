package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/openai"
	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// ---- 重排 ----
//
// 现在没有任何一类上游有重排接口（Ollama 就没有），所以「支持重排的上游」用假的适配器代替，Ollama 那一侧走真的适配器。

// rerankReply 是一个支持重排的上游给的应答（Cohere、vLLM 那一派的写法），带着一个网关不认识的字段 some_future_field。
const rerankReply = `{"id":"rerank-fake","model":"real-reranker","results":[{"index":0,"relevance_score":0.97},{"index":1,"relevance_score":0.12}],"usage":{"prompt_tokens":12,"total_tokens":12},"some_future_field":1}`

// rerankReq 写一个重排请求的简写。
func rerankReq(model string) *llm.RelayRequest {
	return &llm.RelayRequest{Endpoint: llm.EndpointRerank, Model: model, Fields: map[string]json.RawMessage{
		"query":     []byte(`"什么是首都"`),
		"documents": []byte(`["巴黎是法国的首都","今天下雨了"]`),
		"top_n":     []byte(`1`),
	}}
}

// rerankProvider 是一个支持重排的假适配器：记下发给它的请求，回 rerankReply（设了 err 时只报错）。
type rerankProvider struct {
	seen []string
	err  error
}

func (p *rerankProvider) Supports(endpoint llm.Endpoint) bool {
	return endpoint == llm.EndpointRerank
}

func (p *rerankProvider) Relay(_ context.Context, _ upstream.Upstream, req *llm.RelayRequest, emit func([]byte) error) error {
	p.seen = append(p.seen, string(openai.EncodeRelayRequest(req, req.Model)))
	if p.err != nil {
		return p.err
	}
	return emit([]byte(rerankReply))
}

// useReranker 让 id 是这几个的上游由 p 应答重排，其余的上游照旧按类型去找适配器（Ollama 走真的那一个）。
func useReranker(t *testing.T, p *rerankProvider, ids ...string) {
	t.Helper()
	original := relayProviderFor
	t.Cleanup(func() { relayProviderFor = original })
	relayProviderFor = func(u upstream.Upstream) (upstream.RelayProvider, bool) {
		if slices.Contains(ids, u.ID) {
			return p, true
		}
		return original(u)
	}
}

// ollamaUpstream 起一个假的 Ollama，记下一共收到多少个请求。
func ollamaUpstream(t *testing.T, id string) (upstream.Upstream, *atomic.Int32) {
	t.Helper()
	calls := new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "不应收到请求", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return upstream.Upstream{ID: id, Type: upstream.TypeOllama, BaseURL: srv.URL}, calls
}

// 上游支持重排：请求原样带到（只换了模型名），应答原样交回，不留转换记录。
func TestRelay_Rerank_SupportedUpstream(t *testing.T) {
	p := &rerankProvider{}
	a, calls := ollamaUpstream(t, "a")
	useReranker(t, p, "a")
	s := newRouted(t, nil, []upstream.Upstream{a})

	call, body, err := relayOnce(context.Background(), s, rerankReq("随便写个模型名"), "REQ-RANK")

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if call == nil || call.Target.Upstream.ID != "a" || call.Target.Model != "随便写个模型名" {
		t.Fatalf("应答的目标不符合预期，实际 %+v", call)
	}
	if body != rerankReply {
		t.Errorf("应答应原样交回\n实际 %s\n期望 %s", body, rerankReply)
	}
	want := `{"documents":["巴黎是法国的首都","今天下雨了"],"model":"随便写个模型名","query":"什么是首都","top_n":1}`
	if len(p.seen) != 1 || p.seen[0] != want {
		t.Errorf("上游应收到的请求不符合预期: %v", p.seen)
	}
	if records := s.Records(); len(records) != 0 {
		t.Errorf("原样转发的请求不应留转换记录，实际 %+v", records)
	}
	if calls.Load() != 0 {
		t.Errorf("请求应由假的适配器应答，Ollama 的适配器不应被用到，实际上游 a 收到 %d 个请求", calls.Load())
	}
}

// 模型名命中路由时交给路由的目标，模型名换成上游那边的。
func TestRelay_Rerank_RouteAliasesModel(t *testing.T) {
	p := &rerankProvider{}
	b, _ := ollamaUpstream(t, "b")
	useReranker(t, p, "b")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{b},
		routing.Route{Name: "rank", Targets: []routing.Target{target("b", "real-reranker", 1)}})

	call, body, err := relayOnce(context.Background(), s, rerankReq("rank"), "")

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if call == nil || call.Target.Upstream.ID != "b" || call.Target.Model != "real-reranker" {
		t.Fatalf("应答的目标不符合预期，实际 %+v", call)
	}
	if !strings.Contains(p.seen[0], `"model":"real-reranker"`) || strings.Contains(p.seen[0], `"model":"rank"`) {
		t.Errorf("上游应收到的模型名是目标那边的，实际 %s", p.seen[0])
	}
	// 应答里写的是上游那边的模型名，原样带着（换回调用方请求的名字是接口那一层的事）
	if body != rerankReply {
		t.Errorf("应答应原样交回，实际 %s", body)
	}
}

// Ollama 没有重排接口：不发请求，回 501，说明是哪个上游、哪种类型、哪个接口。
func TestRelay_Rerank_OllamaIsUnsupported(t *testing.T) {
	a, calls := ollamaUpstream(t, "a")
	s := newRouted(t, nil, []upstream.Upstream{a})

	call, _, err := relayOnce(context.Background(), s, rerankReq("m"), "")

	wantError(t, err, http.StatusNotImplemented, "unsupported_upstream")
	var e *llm.Error
	if errors.As(err, &e) && (e.Message != "上游 a 的类型 ollama 不支持重排接口" || e.Type != llm.TypeServer) {
		t.Errorf("说明应指出哪个上游、哪种类型不支持哪个接口，实际 %+v", e)
	}
	if call != nil {
		t.Errorf("请求没有发出去，Call 应为 nil，实际 %+v", call)
	}
	if calls.Load() != 0 {
		t.Errorf("Ollama 没有这个接口，不应发请求，实际上游 a 收到 %d 个", calls.Load())
	}
}

// 路由里排在前面的是 Ollama（不支持重排），换到支持的那个。
func TestRelay_Rerank_FailoverToSupported(t *testing.T) {
	a, callsA := ollamaUpstream(t, "a")
	b, callsB := ollamaUpstream(t, "b")
	p := &rerankProvider{}
	useReranker(t, p, "b")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a, b},
		routing.Route{Name: "rank", Targets: []routing.Target{target("a", "", 1), target("b", "real-reranker", 0)}})
	var logs strings.Builder
	s.logger = slog.New(slog.NewTextHandler(&logs, nil))

	call, body, err := relayOnce(context.Background(), s, rerankReq("rank"), "REQ-RANK")

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if call == nil || call.Target.Upstream.ID != "b" || call.Target.Model != "real-reranker" {
		t.Fatalf("应由支持重排的第二个目标应答，实际 %+v", call)
	}
	if body != rerankReply || len(p.seen) != 1 {
		t.Errorf("应答和上游收到的请求不符合预期: %s %v", body, p.seen)
	}
	if callsA.Load() != 0 || callsB.Load() != 0 {
		t.Errorf("两个上游都不应收到请求（a 没有这个接口，b 是假的适配器），实际 a %d 个、b %d 个", callsA.Load(), callsB.Load())
	}
	if !strings.Contains(logs.String(), "目标失败，换下一个") || !strings.Contains(logs.String(), "不支持重排接口") {
		t.Errorf("换目标时应记一条带原因的日志，实际:\n%s", logs.String())
	}
}

// 路由里的目标都不支持：501，按第一个目标的错误返回，说明里带上其余目标的原因。
func TestRelay_Rerank_AllTargetsUnsupported(t *testing.T) {
	a, _ := ollamaUpstream(t, "a")
	b, _ := ollamaUpstream(t, "b")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a, b},
		routing.Route{Name: "rank", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})

	call, _, err := relayOnce(context.Background(), s, rerankReq("rank"), "")

	wantError(t, err, http.StatusNotImplemented, "unsupported_upstream")
	var e *llm.Error
	if !errors.As(err, &e) {
		t.Fatalf("应返回 *llm.Error，实际 %T: %v", err, err)
	}
	for _, want := range []string{"上游 a 的类型 ollama 不支持重排接口", "其它目标也试过了", "上游 b 上的模型 rank: 上游 b 的类型 ollama 不支持重排接口"} {
		if !strings.Contains(e.Message, want) {
			t.Errorf("说明里应有 %q，实际 %q", want, e.Message)
		}
	}
	if call != nil {
		t.Errorf("请求没有发出去，Call 应为 nil，实际 %+v", call)
	}
}

// 上游有重排接口、但这次调用失败了：和别的接口一样，按上游的错误回答，不换成「不支持」。
func TestRelay_Rerank_SupportedButFailing(t *testing.T) {
	p := &rerankProvider{err: &upstream.Error{Kind: upstream.ErrUpstream, Status: http.StatusBadGateway, UpstreamMessage: "boom"}}
	a, _ := ollamaUpstream(t, "a")
	useReranker(t, p, "a")
	s := newRouted(t, nil, []upstream.Upstream{a})

	_, _, err := relayOnce(context.Background(), s, rerankReq("m"), "")

	wantError(t, err, http.StatusBadGateway, "upstream_error")
	var e *llm.Error
	if errors.As(err, &e) && e.Message != "上游 a 出错（HTTP 502）: boom" {
		t.Errorf("说明应带上上游的原因，实际 %q", e.Message)
	}
}
