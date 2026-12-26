package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// ---- 音频：应答不是 JSON 的接口（语音合成、转写）----
//
// 适配器交出第一段应答之前会说明应答的类型（音频、文字这些的类型照上游的写），网关把它记在 Call.ReplyType 上交给入口那一层。

// typedProvider 是一个应答不是 JSON 的假适配器：说明类型 typ，交出 chunks 这几段内容。
// 设了 err 时在交出 after 段之后报这个错。
type typedProvider struct {
	typ      string
	chunks   []string
	err      error
	after    int
	endpoint llm.Endpoint
	seen     []string
}

func (p *typedProvider) Supports(endpoint llm.Endpoint) bool {
	return endpoint == p.endpoint
}

func (p *typedProvider) Relay(_ context.Context, _ upstream.Upstream, req *llm.RelayRequest, sink upstream.Sink) error {
	body, _ := req.Forward(req.Model)
	p.seen = append(p.seen, string(body))
	sink.Type(p.typ)
	for i, chunk := range p.chunks {
		if i == p.after && p.err != nil {
			return p.err
		}
		if err := sink.Chunk([]byte(chunk)); err != nil {
			return err
		}
	}
	return p.err
}

// useTyped 让 id 是这几个的上游由 p 应答，其余的上游照旧按类型去找适配器。
func useTyped(t *testing.T, p *typedProvider, ids ...string) {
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

func speechReq(model string) *llm.RelayRequest {
	return &llm.RelayRequest{Endpoint: llm.EndpointSpeech, Model: model, Fields: map[string]json.RawMessage{"input": json.RawMessage(`"你好"`)}}
}

// relayChunks 发一次请求，记下每一段应答和它来自的调用（看得到那时应答的类型）。
func relayChunks(ctx context.Context, s *Service, req *llm.RelayRequest) (*Call, error, []string, []string) {
	var chunks, types []string
	call, err := s.Relay(ctx, req, "", func(c *Call, chunk []byte) error {
		chunks, types = append(chunks, string(chunk)), append(types, c.ReplyType)
		return nil
	})
	return call, err, chunks, types
}

// 适配器说的应答类型记在 Call 上：每一段应答交到入口那一层时都已经带着类型了。
func TestRelay_Typed_ReplyType(t *testing.T) {
	p := &typedProvider{typ: "audio/wav", chunks: []string{"RIFF", "\x00\x01data"}, endpoint: llm.EndpointSpeech}
	a, calls := ollamaUpstream(t, "a")
	useTyped(t, p, "a")
	s := newRouted(t, nil, []upstream.Upstream{a})

	call, err, chunks, types := relayChunks(context.Background(), s, speechReq("tts-model"))

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if call == nil || call.ReplyType != "audio/wav" || call.Target.Upstream.ID != "a" {
		t.Errorf("应答的调用应带着上游说的类型，实际 %+v", call)
	}
	if strings.Join(chunks, "") != "RIFF\x00\x01data" || strings.Join(types, ",") != "audio/wav,audio/wav" {
		t.Errorf("每一段应答都应原样交出、并且带着类型，实际 %q %v", chunks, types)
	}
	if want := `{"input":"你好","model":"tts-model"}`; len(p.seen) != 1 || p.seen[0] != want {
		t.Errorf("上游收到的请求不符合预期: %v", p.seen)
	}
	if records := s.Records(); len(records) != 0 {
		t.Errorf("原样转发的请求不应留转换记录，实际 %+v", records)
	}
	if calls.Load() != 0 {
		t.Errorf("请求应由假的适配器应答，实际 Ollama 的适配器收到了 %d 个请求", calls.Load())
	}
}

// 排在前面的目标在交出第一段之前就失败：换下一个，应答的类型是换了之后那个上游的。
func TestRelay_Typed_FailoverBeforeOutput(t *testing.T) {
	failing := &typedProvider{typ: "audio/wav", endpoint: llm.EndpointSpeech,
		err: &upstream.Error{Kind: upstream.ErrUpstream, Status: http.StatusBadGateway, UpstreamMessage: "boom"}}
	good := &typedProvider{typ: "audio/pcm", chunks: []string{"pcm-bytes"}, endpoint: llm.EndpointSpeech}
	a, _ := ollamaUpstream(t, "a")
	b, _ := ollamaUpstream(t, "b")
	useTyped(t, failing, "a")
	useTyped(t, good, "b")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a, b},
		routing.Route{Name: "tts", Targets: []routing.Target{target("a", "", 1), target("b", "real-tts", 0)}})
	var logs strings.Builder
	s.logger = slog.New(slog.NewTextHandler(&logs, nil))

	call, err, chunks, types := relayChunks(context.Background(), s, speechReq("tts"))

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if call == nil || call.Target.Upstream.ID != "b" || call.Target.Model != "real-tts" || call.ReplyType != "audio/pcm" {
		t.Errorf("应由第二个目标应答、类型是它的，实际 %+v", call)
	}
	if strings.Join(chunks, "") != "pcm-bytes" || strings.Join(types, ",") != "audio/pcm" {
		t.Errorf("不符合预期: %q %v", chunks, types)
	}
	if want := `{"input":"你好","model":"real-tts"}`; len(good.seen) != 1 || good.seen[0] != want {
		t.Errorf("上游 b 收到的请求应符合预期: %v", good.seen)
	}
	if !strings.Contains(logs.String(), "目标失败，换下一个") {
		t.Errorf("换目标时应记一条日志，实际:\n%s", logs.String())
	}
}

// 已经交出过一段之后目标再出错：不换目标（半截的应答没法从头再来），把错误报回去，交出去的那一段留在我这里。
func TestRelay_Typed_NoFailoverAfterOutput(t *testing.T) {
	failing := &typedProvider{typ: "audio/wav", chunks: []string{"first"}, after: 1, endpoint: llm.EndpointSpeech,
		err: &upstream.Error{Kind: upstream.ErrBadResponse, Message: "读上游的应答失败: unexpected EOF"}}
	good := &typedProvider{typ: "audio/wav", chunks: []string{"whole"}, endpoint: llm.EndpointSpeech}
	a, _ := ollamaUpstream(t, "a")
	b, _ := ollamaUpstream(t, "b")
	useTyped(t, failing, "a")
	useTyped(t, good, "b")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a, b},
		routing.Route{Name: "tts", Targets: []routing.Target{target("a", "", 1), target("b", "", 0)}})

	call, err, chunks, _ := relayChunks(context.Background(), s, speechReq("tts"))

	wantError(t, err, http.StatusBadGateway, "upstream_bad_response")
	if call == nil || call.Target.Upstream.ID != "a" {
		t.Errorf("出错的调用应是第一个目标的，实际 %+v", call)
	}
	if strings.Join(chunks, "") != "first" {
		t.Errorf("出错之前交出去的那一段应留在调用方那里，实际 %q", chunks)
	}
	if len(good.seen) != 0 {
		t.Errorf("已经交出过内容之后不应换目标，实际上游 b 收到了 %v", good.seen)
	}
}

// 适配器自己出错（不是上游的错）：按网关内部错误报，不透给调用方。
func TestRelay_Typed_AdapterErrorIsInternal(t *testing.T) {
	p := &typedProvider{typ: "text/plain", endpoint: llm.EndpointTranscription, err: errors.New("适配器内部的细节")}
	a, _ := ollamaUpstream(t, "a")
	useTyped(t, p, "a")
	s := newRouted(t, nil, []upstream.Upstream{a})

	call, err, chunks, _ := relayChunks(context.Background(), s, &llm.RelayRequest{Endpoint: llm.EndpointTranscription, Model: "whisper"})

	wantError(t, err, http.StatusInternalServerError, "internal_error")
	if err != nil && strings.Contains(err.Error(), "适配器内部的细节") {
		t.Errorf("网关内部的错误细节不应透给调用方，实际 %q", err.Error())
	}
	if len(chunks) != 0 || call == nil || call.Target.Upstream.ID != "a" {
		t.Errorf("不符合预期: %q %+v", chunks, call)
	}
}
