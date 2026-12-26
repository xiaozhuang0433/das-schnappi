package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// nativeServer 是一个行为像 Ollama 自己接口的测试服务：应答 /api/version 和 /api/ps。
// version 是 /api/version 应答的版本号，为空时回 500（上游在、但探测不通）；ps 是 /api/ps 的应答。
type nativeServer struct {
	url         string
	version, ps string
	srv         *httptest.Server
}

func newNativeServer(t *testing.T, version, ps string) *nativeServer {
	t.Helper()
	ns := &nativeServer{version: version, ps: ps}
	ns.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/version":
			if ns.version == "" {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{"version":"` + ns.version + `"}`))
		case "/api/ps":
			_, _ = w.Write([]byte(ns.ps))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ns.srv.Close)
	ns.url = ns.srv.URL
	return ns
}

func (ns *nativeServer) upstream(id string) upstream.Upstream {
	return upstream.Upstream{ID: id, Type: upstream.TypeOllama, BaseURL: ns.url}
}

// GET /api/version 要的版本号：没有上游是 503；有多个上游时是配置顺序里第一个答得上来的那个的。
func TestVersion(t *testing.T) {
	t.Run("没有上游", func(t *testing.T) {
		s, _ := newService(t)

		_, _, err := s.Version(context.Background())

		wantError(t, err, http.StatusServiceUnavailable, "no_upstream")
	})

	t.Run("一个上游", func(t *testing.T) {
		ns := newNativeServer(t, "0.40.23", `{"models":[]}`)
		s, _ := newService(t, ns.upstream("a"))

		id, version, err := s.Version(context.Background())

		if err != nil || id != "a" || version != "0.40.23" {
			t.Errorf("不符合预期: %q %q %v", id, version, err)
		}
	})

	t.Run("排在前的问不到", func(t *testing.T) {
		down := newNativeServer(t, "9.9.9", "")
		down.srv.Close()
		up := newNativeServer(t, "0.40.23", "")
		s, _ := newService(t, down.upstream("down"), up.upstream("up"))

		id, version, err := s.Version(context.Background())

		// 答得上来的是哪一个就报哪一个的，调用方据此也看得出请求发给了谁
		if err != nil || id != "up" || version != "0.40.23" {
			t.Errorf("不符合预期: %q %q %v", id, version, err)
		}
	})

	t.Run("排在后的问不到", func(t *testing.T) {
		up := newNativeServer(t, "0.40.23", "")
		down := newNativeServer(t, "9.9.9", "")
		down.srv.Close()
		s, _ := newService(t, up.upstream("up"), down.upstream("down"))

		id, version, err := s.Version(context.Background())

		if err != nil || id != "up" || version != "0.40.23" {
			t.Errorf("排在前面的上游答得上来时就该用它，实际 %q %q %v", id, version, err)
		}
	})

	t.Run("都问不到", func(t *testing.T) {
		a := newNativeServer(t, "1.0.0", "")
		a.srv.Close()
		b := newNativeServer(t, "2.0.0", "")
		b.srv.Close()
		s, _ := newService(t, a.upstream("a"), b.upstream("b"))

		_, _, err := s.Version(context.Background())

		// 按第一个上游的说，另一个的原因附在后面
		wantError(t, err, http.StatusBadGateway, "upstream_unreachable")
		var e *llm.Error
		if errors.As(err, &e) && (!strings.Contains(e.Message, "连不上上游 a") || !strings.Contains(e.Message, "其余上游也问过了") || !strings.Contains(e.Message, "b: ")) {
			t.Errorf("说明里应带着各个上游的原因，实际 %q", e.Message)
		}
	})

	t.Run("上游在，但探测不通", func(t *testing.T) {
		a := newNativeServer(t, "", "")
		s, _ := newService(t, a.upstream("a"))

		_, _, err := s.Version(context.Background())

		wantError(t, err, http.StatusBadGateway, "upstream_error")
	})
}

// GET /api/ps 要的「此刻加载着的模型」：各个上游的条目按上游的先后合在一起，问不到的跳过。
func TestLoadedModels(t *testing.T) {
	t.Run("按上游的先后合在一起", func(t *testing.T) {
		a := newNativeServer(t, "1", `{"models":[{"name":"a-model"}]}`)
		b := newNativeServer(t, "2", `{"models":[{"name":"b-model-1"},{"name":"b-model-2"}]}`)
		s, _ := newService(t, a.upstream("a"), b.upstream("b"))

		got := s.LoadedModels(context.Background())

		want := []string{`{"name":"a-model"}`, `{"name":"b-model-1"}`, `{"name":"b-model-2"}`}
		if len(got) != len(want) {
			t.Fatalf("得到 %d 项，期望 %d 项: %s", len(got), len(want), got)
		}
		for i := range want {
			if string(got[i]) != want[i] {
				t.Errorf("第 %d 项 = %s，期望 %s", i+1, got[i], want[i])
			}
		}
	})

	t.Run("问不到的跳过", func(t *testing.T) {
		a := newNativeServer(t, "1", "")
		a.srv.Close()
		b := newNativeServer(t, "2", `{"models":[{"name":"b-model"}]}`)
		s, _ := newService(t, a.upstream("a"), b.upstream("b"))

		got := s.LoadedModels(context.Background())

		if len(got) != 1 || string(got[0]) != `{"name":"b-model"}` {
			t.Errorf("不符合预期: %s", got)
		}
	})

	t.Run("一个都没加载、没有上游", func(t *testing.T) {
		a := newNativeServer(t, "1", `{"models":[]}`)
		s, _ := newService(t, a.upstream("a"))
		if got := s.LoadedModels(context.Background()); len(got) != 0 {
			t.Errorf("没加载模型时应是空的，实际 %s", got)
		}
		none, _ := newService(t)
		if got := none.LoadedModels(context.Background()); len(got) != 0 {
			t.Errorf("没有上游时应是空的，实际 %s", got)
		}
	})
}

// Ollama 写法的对话走的是和别的原样转发的接口同一条路：按模型名选去处，开工之前出错时换目标，应答的类型记在 Call 上。
func TestRelay_OllamaChat_Failover(t *testing.T) {
	var first, second atomic.Int32
	firstUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		first.Add(1)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(`{"error":"model runner has unexpectedly stopped"}` + "\n"))
	}))
	defer firstUp.Close()
	secondUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		second.Add(1)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = w.Write([]byte(secondBody))
	}))
	defer secondUp.Close()
	s := newRouted(t, func(int) int { return 0 },
		[]upstream.Upstream{
			{ID: "a", Type: upstream.TypeOllama, BaseURL: firstUp.URL},
			{ID: "b", Type: upstream.TypeOllama, BaseURL: secondUp.URL},
		},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "a-model", 1), target("b", "b-model", 0)}})

	call, body, err := relayOnce(context.Background(), s, &llm.RelayRequest{Endpoint: llm.EndpointOllamaChat, Model: "chat", Stream: true,
		Fields: map[string]json.RawMessage{"messages": json.RawMessage(`[{"role":"user","content":"hi"}]`)}}, "")

	if err != nil {
		t.Fatalf("第一个目标在流的开头报错时应换到第二个，实际报错: %v", err)
	}
	if call == nil || call.Target.Upstream.ID != "b" || call.Target.Model != "b-model" {
		t.Errorf("应由第二个目标应答，实际 %+v", call)
	}
	if call.ReplyType != "application/x-ndjson" {
		t.Errorf("应答的类型应照第二个目标的上游写的记下，实际 %q", call.ReplyType)
	}
	if first.Load() != 1 || second.Load() != 1 {
		t.Errorf("两个目标各试一次，实际 %d、%d", first.Load(), second.Load())
	}
	if body != secondBody {
		t.Errorf("应答不符合预期:\n实际 %q\n期望 %q", body, secondBody)
	}
}

const secondBody = `{"model":"b-model","message":{"role":"assistant","content":"你好"},"done":false}` + "\n" +
	`{"model":"b-model","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop"}` + "\n"
