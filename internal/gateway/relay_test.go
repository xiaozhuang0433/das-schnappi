package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// 下面用向量请求代表原样转发的这一类接口；文本补全自己的见 TestRelay_Completions。

// embedReq 写一个向量请求的简写：input 是 input 字段的写法，其余的字段放在 fields 里原样带上。
func embedReq(model, input string, fields map[string]json.RawMessage) *llm.RelayRequest {
	all := map[string]json.RawMessage{"input": []byte(input)}
	maps.Copy(all, fields)
	return &llm.RelayRequest{Endpoint: llm.EndpointEmbeddings, Model: model, Fields: all}
}

// relayOutput 收下一次转发交给调用方的全部输出：每一段的原文，连同它来自哪个目标。
type relayOutput struct {
	calls  []*Call
	chunks []string
}

func (o *relayOutput) emit(call *Call, chunk []byte) error {
	o.calls = append(o.calls, call)
	o.chunks = append(o.chunks, string(chunk))
	return nil
}

// body 是全部输出拼起来的样子：非流式就是完整的应答体。
func (o *relayOutput) body() string { return strings.Join(o.chunks, "") }

// relayOnce 发一次原样转发的请求，返回应答它的 Call、交给调用方的应答和错误。
func relayOnce(ctx context.Context, s *Service, req *llm.RelayRequest, trace string) (*Call, string, error) {
	var out relayOutput
	call, err := s.Relay(ctx, req, trace, out.emit)
	return call, out.body(), err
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
// 这类请求没有消息结构，不留转换记录。
func TestRelay_SingleUpstream(t *testing.T) {
	f := newFakeChat(t, nil, "embed-model")
	s, _ := newService(t, f.upstream("a"))
	req := embedReq("随便写个模型名", `["你好", "再见"]`, map[string]json.RawMessage{"dimensions": []byte(`4`), "encoding_format": []byte(`"float"`)})

	call, body, err := relayOnce(context.Background(), s, req, "REQ-E")

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if call == nil || call.Target.Upstream.ID != "a" || call.Target.Model != "随便写个模型名" {
		t.Fatalf("应答的目标不符合预期，实际 %+v", call)
	}
	// 应答原样，非流式时交一次：模型名还是上游写的那个（换回调用方请求的名字是接口那一层的事）
	want := `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.1]},{"object":"embedding","index":1,"embedding":[0.1,0.1]}],"model":"m","usage":{"prompt_tokens":6,"total_tokens":6}}`
	if body != want {
		t.Errorf("应答不符合预期:\n实际 %s\n期望 %s", body, want)
	}
	if req.Model != "随便写个模型名" {
		t.Errorf("Relay() 不应改动调用方的请求，实际 model = %q", req.Model)
	}
	// 请求里网关不解释的字段原样带到
	wantBody := `{"dimensions":4,"encoding_format":"float","input":["你好", "再见"],"model":"随便写个模型名"}`
	if got := f.embeds(); len(got) != 1 || got[0].Model != "随便写个模型名" || got[0].Inputs != 2 || got[0].Body != wantBody {
		t.Errorf("上游应收到的请求不符合预期:\n实际 %+v\n期望 model=随便写个模型名 inputs=2 body=%s", got, wantBody)
	}
	if records := s.Records(); len(records) != 0 {
		t.Errorf("原样转发的请求不应留转换记录，实际 %+v", records)
	}
	// 没有结构转换，转换的情况都是空的
	if call.Family != "" || call.Before != "" || call.After != "" || call.Changes != nil {
		t.Errorf("原样转发的请求没有转换情况，实际 %+v", call)
	}
}

// 模型名命中路由时交给路由的目标，模型名换成上游那边的。
func TestRelay_RouteAliasesModel(t *testing.T) {
	f := newFakeChat(t, nil, "real-embed")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{f.upstream("a")},
		routing.Route{Name: "vec", Targets: []routing.Target{target("a", "real-embed", 1)}})

	call, body, err := relayOnce(context.Background(), s, embedReq("vec", `"你好"`, nil), "")

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if call == nil || call.Target.Upstream.ID != "a" || call.Target.Model != "real-embed" {
		t.Fatalf("应答的目标不符合预期，实际 %+v", call)
	}
	if got := f.embeds(); len(got) != 1 || got[0].Model != "real-embed" {
		t.Errorf("上游应收到的模型名不符合预期: %+v", got)
	}
	// 应答里写的是上游那边的模型名，原样带着
	if !strings.Contains(body, `"model":"m"`) {
		t.Errorf("应答不符合预期: %s", body)
	}
}

// 排在前面的目标失败了——连不上、返回了错误、应答的格式不对、应答里是一条错误——就换下一个。
func TestRelay_Failover(t *testing.T) {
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

			call, body, err := relayOnce(context.Background(), s, embedReq("vec", `["你好", "再见"]`, map[string]json.RawMessage{"dimensions": []byte(`4`)}), "REQ-F")

			if err != nil {
				t.Fatalf("Relay() 报错: %v", err)
			}
			if call == nil || call.Target.Upstream.ID != "b" {
				t.Fatalf("应由第二个目标应答，实际 %+v", call)
			}
			// 是 b 的应答：两条四维的向量
			if vectors := vectorsOf(t, []byte(body)); len(vectors) != 2 || len(vectors[0]) != 4 {
				t.Errorf("应答不符合预期: %s", body)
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
func TestRelay_RelaysReplyAsIs(t *testing.T) {
	a := newFakeChat(t, nil, "m")
	a.embed = func(w http.ResponseWriter) { embedReply(w, 1, 3) }
	b := newFakeChat(t, nil, "m")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "vec", Targets: []routing.Target{target("a", "", 1), target("b", "", 0)}})

	call, body, err := relayOnce(context.Background(), s, embedReq("vec", `["你好", "再见"]`, nil), "")

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	// 要了两条，上游只给了一条三维的：照原样交回
	if call == nil || call.Target.Upstream.ID != "a" {
		t.Fatalf("应由上游 a 应答，实际 %+v", call)
	}
	if vectors := vectorsOf(t, []byte(body)); len(vectors) != 1 || len(vectors[0]) != 3 {
		t.Errorf("应答应原样交回，实际 %s", body)
	}
	if len(b.embeds()) != 0 {
		t.Errorf("不应换目标，实际上游 b 收到 %d 个请求", len(b.embeds()))
	}
}

// 全部目标都失败：按第一个目标的错误返回，说明里带上其余目标失败的原因；
// 返回的 Call 说明第一个试过的目标。
func TestRelay_AllTargetsFail(t *testing.T) {
	a := newFakeChat(t, nil, "m")
	a.embed = embedFailWith(http.StatusNotFound, "model 'vec' not found")
	b := newFakeChat(t, nil, "m")
	b.srv.Close()
	c := newFakeChat(t, nil, "m")
	c.embed = embedFailWith(http.StatusBadRequest, "does not support embed")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b"), c.upstream("c")},
		routing.Route{Name: "vec", Targets: []routing.Target{target("a", "", 1), target("b", "real-b", 1), target("c", "", 0)}})

	call, _, err := relayOnce(context.Background(), s, embedReq("vec", `"你好"`, nil), "")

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
	if call == nil || call.Target.Upstream.ID != "a" {
		t.Errorf("应返回第一个试过的目标，实际 %+v", call)
	}
}

func TestRelay_NoUpstream(t *testing.T) {
	s, _ := newService(t)

	call, _, err := relayOnce(context.Background(), s, embedReq("m", `"你好"`, nil), "")

	wantError(t, err, http.StatusServiceUnavailable, "no_upstream")
	if call != nil {
		t.Errorf("选不出去处时 Call 应为 nil，实际 %+v", call)
	}
}

func TestRelay_ModelNotFound(t *testing.T) {
	a := newFakeChat(t, nil, "a-model")
	b := newFakeChat(t, nil, "b-model")
	s, _ := newService(t, a.upstream("a"), b.upstream("b"))

	call, _, err := relayOnce(context.Background(), s, embedReq("nope", `"你好"`, nil), "")

	wantError(t, err, http.StatusNotFound, "model_not_found")
	if call != nil {
		t.Errorf("选不出去处时 Call 应为 nil，实际 %+v", call)
	}
	if len(a.embeds()) != 0 || len(b.embeds()) != 0 {
		t.Error("选不出去处时不应有上游收到请求")
	}
}

// 这类上游不支持这个接口：说明是哪个上游、哪种类型、哪个接口，请求没有发出去。
func TestRelay_UnsupportedUpstreamType(t *testing.T) {
	original := relayProviderFor
	t.Cleanup(func() { relayProviderFor = original })
	var asked []upstream.Upstream
	relayProviderFor = func(u upstream.Upstream) (upstream.RelayProvider, bool) {
		asked = append(asked, u)
		return nil, false
	}
	f := newFakeChat(t, nil, "m")
	s, _ := newService(t, f.upstream("a"))

	_, _, err := relayOnce(context.Background(), s, embedReq("m", `"你好"`, nil), "")

	wantError(t, err, http.StatusInternalServerError, "unsupported_upstream")
	var e *llm.Error
	if errors.As(err, &e) && !strings.Contains(e.Message, "上游 a 的类型 ollama 不支持向量") {
		t.Errorf("说明应指出哪个上游不支持这个接口，实际 %q", e.Message)
	}
	if len(asked) != 1 || asked[0].ID != "a" {
		t.Errorf("应按这个目标去找适配器，实际 %+v", asked)
	}
	if len(f.embeds()) != 0 {
		t.Error("请求不应发出去")
	}
}

// 调用方断开了：换了目标也没用，不再试别的目标。
func TestRelay_CallerGoneDoesNotFailover(t *testing.T) {
	release := make(chan struct{})
	a := newFakeChat(t, nil, "m")
	a.embed = func(http.ResponseWriter) { <-release }
	// 上游的处理器一直等到放行才返回；测试结束（包括 Relay 提前返回）后放行，假服务才关得掉
	t.Cleanup(func() { close(release) })
	b := newFakeChat(t, nil, "m")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "vec", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel)

	call, _, err := relayOnce(ctx, s, embedReq("vec", `"你好"`, nil), "")

	wantError(t, err, http.StatusBadGateway, "upstream_unreachable")
	if call == nil || call.Target.Upstream.ID != "a" {
		t.Errorf("应返回出错的那个目标，实际 %+v", call)
	}
	if len(b.embeds()) != 0 {
		t.Errorf("调用方断开之后不应再试别的目标，实际上游 b 收到 %d 个请求", len(b.embeds()))
	}
}

// ---- 文本补全 ----

// completeReq 写一个文本补全请求的简写。
func completeReq(model string, stream bool) *llm.RelayRequest {
	return &llm.RelayRequest{Endpoint: llm.EndpointCompletions, Model: model, Stream: stream,
		Fields: map[string]json.RawMessage{"prompt": []byte(`"你好"`), "temperature": []byte(`0.2`)}}
}

// 非流式：上游的应答体原样交给调用方，交一次；请求里别的字段原样带到，模型名是目标那边的；调用方的请求不被修改。
func TestRelay_Completions_NonStream(t *testing.T) {
	f := newFakeChat(t, nil, "m")
	s := newRouted(t, nil, []upstream.Upstream{f.upstream("a")},
		routing.Route{Name: "text", Targets: []routing.Target{target("a", "real-model", 1)}})
	req := completeReq("text", false)

	call, body, err := relayOnce(context.Background(), s, req, "")

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if body != textCompletion("好的") {
		t.Errorf("应答应原样交回，实际 %s", body)
	}
	if call == nil || call.Target.Upstream.ID != "a" || call.Target.Model != "real-model" {
		t.Errorf("应答的目标不符合预期，实际 %+v", call)
	}
	if got := f.completions(); len(got) != 1 || got[0].Body != `{"model":"real-model","prompt":"你好","temperature":0.2}` {
		t.Errorf("上游应收到的请求不符合预期: %+v", f.completions())
	}
	if req.Model != "text" {
		t.Errorf("Relay() 不应改动调用方的请求，实际 model = %q", req.Model)
	}
	if records := s.Records(); len(records) != 0 {
		t.Errorf("原样转发的请求不应留转换记录，实际 %+v", records)
	}
}

// 流式：每读到一行交一行，先后不变；每一段都说明它来自哪个目标。
func TestRelay_Completions_Stream(t *testing.T) {
	f := newFakeChat(t, nil, "m")
	s, _ := newService(t, f.upstream("a"))
	var out relayOutput

	call, err := s.Relay(context.Background(), completeReq("m", true), "", out.emit)

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if strings.Join(out.chunks, "") != strings.Join(textLines("好的"), "") {
		t.Errorf("流应原样交给调用方，实际 %q", out.chunks)
	}
	if call == nil || call.Target.Upstream.ID != "a" {
		t.Errorf("应答的目标不符合预期，实际 %+v", call)
	}
	for i, c := range out.calls {
		if c == nil || c != call {
			t.Errorf("第 %d 段输出应说明它来自应答的那个目标，实际 %+v", i+1, c)
		}
	}
	if got := f.completions(); len(got) != 1 || !got[0].Stream {
		t.Errorf("上游应收到一个流式请求，实际 %+v", f.completions())
	}
}

// 排在前面的目标在开工之前失败时换下一个：流式的和非流式的一样。
func TestRelay_Completions_Failover(t *testing.T) {
	// 状态码是 200，应答却是一条错误：流式的在流的第一行里，非流式的在应答体里
	errorInReply := func(w http.ResponseWriter, stream bool) {
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, `data: {"error":{"message":"模型加载失败","type":"api_error"}}`+"\n")
			return
		}
		fmt.Fprint(w, `{"error":{"message":"模型加载失败","type":"api_error"}}`)
	}
	garbage := func(w http.ResponseWriter, _ bool) { _, _ = w.Write([]byte("<html>502 Bad Gateway</html>")) }
	tests := []struct {
		name       string
		first      func(w http.ResponseWriter, stream bool)
		aUnreached bool
	}{
		{"上游找不到模型", func(w http.ResponseWriter, _ bool) { replyError(w, http.StatusNotFound, "model 'text' not found") }, false},
		{"上游返回 400", func(w http.ResponseWriter, _ bool) { replyError(w, http.StatusBadRequest, "invalid prompt") }, false},
		{"上游内部错误", func(w http.ResponseWriter, _ bool) { replyError(w, http.StatusInternalServerError, "boom") }, false},
		{"应答的格式不对", garbage, false},
		{"应答里是一条错误", errorInReply, false},
		{"连不上", nil, true},
	}
	for _, tt := range tests {
		for _, stream := range []bool{false, true} {
			name := tt.name
			if stream {
				name += "（流式请求）"
			}
			t.Run(name, func(t *testing.T) {
				a := newFakeChat(t, nil, "m")
				a.complete = tt.first
				if tt.aUnreached {
					a.srv.Close()
				}
				b := newFakeChat(t, nil, "m")
				s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
					routing.Route{Name: "text", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
				var out relayOutput

				call, err := s.Relay(context.Background(), completeReq("text", stream), "", out.emit)

				if err != nil {
					t.Fatalf("换到下一个目标后应成功，实际报错: %v", err)
				}
				if call == nil || call.Target.Upstream.ID != "b" {
					t.Fatalf("应由上游 b 应答，实际 %+v", call)
				}
				if got := b.completions(); len(got) != 1 || got[0].Stream != stream || got[0].Model != "text" {
					t.Errorf("上游 b 应收到 1 个请求，实际 %+v", got)
				}
				// 调用方只看到 b 的输出：调用方什么都没收到过 a 的
				want := textCompletion("好的")
				if stream {
					want = strings.Join(textLines("好的"), "")
				}
				if out.body() != want {
					t.Errorf("输出不符合预期:\n实际 %q\n期望 %q", out.body(), want)
				}
				for i, c := range out.calls {
					if c == nil || c.Target.Upstream.ID != "b" {
						t.Errorf("第 %d 段输出应来自上游 b，实际 %+v", i+1, c)
					}
				}
			})
		}
	}
}

// 已经给调用方写出过内容之后，目标再失败就不换了：流到一半的响应没法从头再来。
func TestRelay_Completions_NoFailoverAfterOutput(t *testing.T) {
	a := newFakeChat(t, nil, "m")
	a.complete = func(w http.ResponseWriter, _ bool) {
		// 写出两段文字，然后没有结束标记就断了
		w.Header().Set("Content-Type", "text/event-stream")
		lines := textLines("说了一半")
		fmt.Fprint(w, lines[0]+lines[1])
	}
	b := newFakeChat(t, nil, "m")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "text", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
	var out relayOutput

	call, err := s.Relay(context.Background(), completeReq("text", true), "", out.emit)

	wantError(t, err, http.StatusBadGateway, "upstream_bad_response")
	if call == nil || call.Target.Upstream.ID != "a" {
		t.Errorf("应返回失败的那一次（上游 a），实际 %+v", call)
	}
	if len(b.completions()) != 0 {
		t.Errorf("已经写出过内容之后不应再试别的目标，实际上游 b 收到 %d 个请求", len(b.completions()))
	}
	if want := strings.Join(textLines("说了一半")[:2], ""); out.body() != want {
		t.Errorf("已经写出去的内容应原样交给调用方，实际 %q", out.body())
	}
}

// 调用方在流的中途断开了（emit 报错）：这个错误原样返回，不怪目标，也不换目标。
func TestRelay_Completions_CallerGoneMidStream(t *testing.T) {
	a := newFakeChat(t, nil, "m")
	b := newFakeChat(t, nil, "m")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
		routing.Route{Name: "text", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
	gone := errors.New("调用方已经断开")
	seen := 0

	call, err := s.Relay(context.Background(), completeReq("text", true), "", func(c *Call, chunk []byte) error {
		seen++
		if seen == 2 {
			return gone
		}
		return nil
	})

	if !errors.Is(err, gone) {
		t.Errorf("emit 的错误应原样返回，实际 %v", err)
	}
	if call == nil || call.Target.Upstream.ID != "a" {
		t.Errorf("应返回上游 a 的那一次调用，实际 %+v", call)
	}
	if seen != 2 || len(b.completions()) != 0 {
		t.Errorf("emit 报错后应立即停止、不换目标，实际交了 %d 段，上游 b 收到 %d 个请求", seen, len(b.completions()))
	}
}

// ---- Responses ----

// responsesReq 写一个 Responses 请求的简写。
func responsesReq(model string, stream bool) *llm.RelayRequest {
	return &llm.RelayRequest{Endpoint: llm.EndpointResponses, Model: model, Stream: stream,
		Fields: map[string]json.RawMessage{"input": []byte(`"你好"`), "instructions": []byte(`"请简短回答"`)}}
}

// 非流式：response 对象原样交给调用方；流式：一个个事件原样交给调用方。模型名是目标那边的，请求里别的字段原样带到。
func TestRelay_Responses(t *testing.T) {
	f := newFakeChat(t, nil, "m")
	s := newRouted(t, nil, []upstream.Upstream{f.upstream("a")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "real-model", 1)}})

	_, body, err := relayOnce(context.Background(), s, responsesReq("chat", false), "")
	if err != nil {
		t.Fatalf("非流式：Relay() 报错: %v", err)
	}
	if body != responseObject("好的") {
		t.Errorf("非流式：应答应原样交回，实际 %s", body)
	}

	var out relayOutput
	call, err := s.Relay(context.Background(), responsesReq("chat", true), "", out.emit)
	if err != nil {
		t.Fatalf("流式：Relay() 报错: %v", err)
	}
	if out.body() != strings.Join(responseLines("好的"), "") {
		t.Errorf("流式：每个事件应原样交给调用方，实际 %q", out.chunks)
	}
	if call == nil || call.Target.Model != "real-model" {
		t.Errorf("应答的目标不符合预期，实际 %+v", call)
	}
	want := `{"input":"你好","instructions":"请简短回答","model":"real-model"}`
	if got := f.responses(); len(got) != 2 || got[0].Body != want || got[1].Body != want[:len(want)-1]+`,"stream":true}` {
		t.Errorf("上游收到的请求不符合预期: %+v", got)
	}
	if records := s.Records(); len(records) != 0 {
		t.Errorf("原样转发的请求不应留转换记录，实际 %+v", records)
	}
}

// 排在前面的目标在开工之前失败时换下一个：非流式的应答是一个失败的 response、流式的第一个事件就是错误，都算。
func TestRelay_Responses_Failover(t *testing.T) {
	failedEvent := func(w http.ResponseWriter, _ bool) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"模型加载失败\"}\n\n")
	}
	tests := []struct {
		name  string
		first func(w http.ResponseWriter, stream bool)
	}{
		{"上游找不到模型", func(w http.ResponseWriter, _ bool) { replyError(w, http.StatusNotFound, "model 'chat' not found") }},
		{"应答是一个失败的 response", func(w http.ResponseWriter, _ bool) {
			fmt.Fprint(w, `{"id":"resp-1","object":"response","status":"failed","error":{"code":"server_error","message":"模型加载失败"}}`)
		}},
		{"应答的格式不对", func(w http.ResponseWriter, _ bool) { _, _ = w.Write([]byte("<html>502 Bad Gateway</html>")) }},
		{"流的第一行就是一条错误", failedEvent},
	}
	for _, tt := range tests {
		for _, stream := range []bool{false, true} {
			name := tt.name
			if stream {
				name += "（流式请求）"
			}
			t.Run(name, func(t *testing.T) {
				a := newFakeChat(t, nil, "m")
				a.respond = tt.first
				b := newFakeChat(t, nil, "m")
				s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
					routing.Route{Name: "chat", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
				var out relayOutput

				call, err := s.Relay(context.Background(), responsesReq("chat", stream), "", out.emit)

				if err != nil {
					t.Fatalf("换到下一个目标后应成功，实际报错: %v", err)
				}
				if call == nil || call.Target.Upstream.ID != "b" {
					t.Fatalf("应由上游 b 应答，实际 %+v", call)
				}
				if got := b.responses(); len(got) != 1 || got[0].Stream != stream {
					t.Errorf("上游 b 应收到 1 个请求，实际 %+v", got)
				}
				want := responseObject("好的")
				if stream {
					want = strings.Join(responseLines("好的"), "")
				}
				if out.body() != want {
					t.Errorf("调用方只应看到 b 的输出:\n实际 %q\n期望 %q", out.body(), want)
				}
			})
		}
	}
}

// 已经给调用方写出过内容之后，目标再失败就不换了：流到一半以一个失败的事件收尾，或者没有收尾就断了。
func TestRelay_Responses_NoFailoverAfterOutput(t *testing.T) {
	// 两种情形都是输出了一个事件之后出的事
	said := strings.Join(responseLines("说了一半")[:3], "")
	tests := []struct {
		name   string
		stream string
		inText string
	}{
		{"没有收尾就断了", said, "没有收尾事件"},
		{"以失败的收尾事件结束", said +
			"event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"context canceled\"}}}\n\n",
			"context canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newFakeChat(t, nil, "m")
			a.respond = func(w http.ResponseWriter, _ bool) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, tt.stream)
			}
			b := newFakeChat(t, nil, "m")
			s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b")},
				routing.Route{Name: "chat", Targets: []routing.Target{target("a", "", 1), target("b", "", 1)}})
			var out relayOutput

			call, err := s.Relay(context.Background(), responsesReq("chat", true), "", out.emit)

			if err == nil || !strings.Contains(err.Error(), tt.inText) {
				t.Errorf("应报错并带上原因 %q，实际 %v", tt.inText, err)
			}
			if call == nil || call.Target.Upstream.ID != "a" {
				t.Errorf("应返回失败的那一次（上游 a），实际 %+v", call)
			}
			if len(b.responses()) != 0 {
				t.Errorf("已经写出过内容之后不应再试别的目标，实际上游 b 收到 %d 个请求", len(b.responses()))
			}
			// 断掉或者报错之前的内容原样交给了调用方；报错的那个事件没有
			if out.body() != said {
				t.Errorf("已经写出去的内容应原样交给调用方，实际 %q", out.body())
			}
		})
	}
}
