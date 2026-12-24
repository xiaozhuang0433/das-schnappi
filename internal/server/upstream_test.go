package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/config"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// fakeOllama 返回一个行为像 Ollama 管理接口的处理器，以及指向它的上游配置。
func fakeOllama(t *testing.T) (*httptest.Server, upstream.Upstream) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"version":"0.5.1"}`))
	})
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":[
			{"model":"qwen2.5:7b","size":4683075271,"details":{"family":"qwen2","parameter_size":"7.6B","quantization_level":"Q4_K_M"}},
			{"model":"llama3.2:latest","size":2019393189,"details":{"family":"llama","parameter_size":"3.2B"}}
		]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, upstream.Upstream{ID: "fake-ollama", Name: "假 Ollama", Type: upstream.TypeOllama, BaseURL: srv.URL}
}

// newUpstreamServer 搭一个服务实例，它的上游指向 handler。
func newUpstreamServer(t *testing.T, handler http.Handler) *Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	m, err := upstream.NewManager([]upstream.Upstream{{ID: "u1", Type: upstream.TypeOllama, BaseURL: srv.URL}})
	if err != nil {
		t.Fatalf("上游配置: %v", err)
	}
	s := newServer(newDiscardLogger())
	s.upstreams = m
	return s
}

func TestUpstreamList(t *testing.T) {
	srv, u := fakeOllama(t)
	m, err := upstream.NewManager([]upstream.Upstream{u, {ID: "second", Type: upstream.TypeOllama, BaseURL: srv.URL}})
	if err != nil {
		t.Fatalf("上游配置: %v", err)
	}
	s := newServer(newDiscardLogger())
	s.upstreams = m

	rec := get(t, s.Handler(), upstreamsPath)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200；响应: %s", rec.Code, rec.Body)
	}
	var list []upstream.Upstream
	decodeJSON(t, rec, &list)
	if len(list) != 2 || list[0].ID != "fake-ollama" || list[0].Name != "假 Ollama" || list[0].Type != "ollama" || list[1].ID != "second" {
		t.Errorf("应按配置顺序返回上游，实际: %s", rec.Body)
	}
}

func TestUpstreamList_Empty(t *testing.T) {
	s := New(Options{Config: config.Default(), Logger: newDiscardLogger(), Web: testWeb})

	rec := get(t, s.Handler(), upstreamsPath)

	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Errorf("没有配置上游时应返回空数组 []，实际 %d %s", rec.Code, rec.Body)
	}
}

func TestUpstreamStatus_Up(t *testing.T) {
	_, u := fakeOllama(t)
	m, _ := upstream.NewManager([]upstream.Upstream{u})
	s := newServer(newDiscardLogger())
	s.upstreams = m

	rec := get(t, s.Handler(), upstreamsPath+"/fake-ollama/status")

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200；响应: %s", rec.Code, rec.Body)
	}
	var st upstreamStatus
	decodeJSON(t, rec, &st)
	if st.Status != statusUp || st.Version != "0.5.1" || st.LatencyMs <= 0 || st.Detail != "" {
		t.Errorf("探测结果不符合预期: %+v", st)
	}
}

func TestUpstreamStatus_Down(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	m, _ := upstream.NewManager([]upstream.Upstream{{ID: "u1", Type: upstream.TypeOllama, BaseURL: closed.URL}})
	s := newServer(newDiscardLogger())
	s.upstreams = m

	rec := get(t, s.Handler(), upstreamsPath+"/u1/status")

	// 探测本身完成了，所以是 200；结论通过 status 表达
	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200；响应: %s", rec.Code, rec.Body)
	}
	var st upstreamStatus
	decodeJSON(t, rec, &st)
	if st.Status != statusDown || !strings.Contains(st.Detail, "连接不上") || st.Version != "" {
		t.Errorf("不可用时应给出结论和原因，实际: %+v", st)
	}
}

func TestUpstreamStatus_UpstreamMisbehaves(t *testing.T) {
	for name, handler := range map[string]http.HandlerFunc{
		"状态码异常": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
		"响应不是 JSON": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html></html>"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			rec := get(t, newUpstreamServer(t, handler).Handler(), upstreamsPath+"/u1/status")

			var st upstreamStatus
			decodeJSON(t, rec, &st)
			if rec.Code != http.StatusOK || st.Status != statusDown || st.Detail == "" {
				t.Errorf("上游行为异常时结论应为 down 并说明原因，实际 %d %+v", rec.Code, st)
			}
		})
	}
}

func TestUpstreamModels(t *testing.T) {
	_, u := fakeOllama(t)
	m, _ := upstream.NewManager([]upstream.Upstream{u})
	s := newServer(newDiscardLogger())
	s.upstreams = m

	rec := get(t, s.Handler(), upstreamsPath+"/fake-ollama/models")

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200；响应: %s", rec.Code, rec.Body)
	}
	var models []upstream.Model
	decodeJSON(t, rec, &models)
	if len(models) != 2 || models[0].ID != "qwen2.5:7b" || models[0].Family != "qwen2" || models[0].ParameterSize != "7.6B" ||
		models[0].Quantization != "Q4_K_M" || models[0].SizeBytes != 4683075271 || models[1].ID != "llama3.2:latest" {
		t.Errorf("模型列表不符合预期: %s", rec.Body)
	}
}

func TestUpstreamModels_UpstreamError(t *testing.T) {
	handler := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }

	rec := get(t, newUpstreamServer(t, http.HandlerFunc(handler)).Handler(), upstreamsPath+"/u1/models")

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("上游出错时状态码 = %d，期望 502；响应: %s", rec.Code, rec.Body)
	}
	var body errorBody
	decodeJSON(t, rec, &body)
	if !strings.Contains(body.Message, "获取模型列表失败") || !strings.Contains(body.Message, "500") {
		t.Errorf("错误信息应说明是上游出了什么问题，实际: %q", body.Message)
	}
}

func TestUpstream_UnknownID(t *testing.T) {
	for _, sub := range []string{"status", "models"} {
		t.Run(sub, func(t *testing.T) {
			rec := get(t, newUpstreamServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).Handler(), upstreamsPath+"/ghost/"+sub)

			if rec.Code != http.StatusNotFound {
				t.Fatalf("状态码 = %d，期望 404；响应: %s", rec.Code, rec.Body)
			}
			var body errorBody
			decodeJSON(t, rec, &body)
			if !strings.Contains(body.Message, "ghost") {
				t.Errorf("错误信息应带上 id，实际: %q", body.Message)
			}
		})
	}
}

func TestUpstreamModels_JSONShape(t *testing.T) {
	_, u := fakeOllama(t)
	m, _ := upstream.NewManager([]upstream.Upstream{u})
	s := newServer(newDiscardLogger())
	s.upstreams = m

	rec := get(t, s.Handler(), upstreamsPath+"/fake-ollama/models")

	// 没有值的字段不应出现：前端按「有没有这个键」区分「未知」和「零」
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil || len(raw) != 2 {
		t.Fatalf("响应不是预期的数组: %v；响应: %s", err, rec.Body)
	}
	// 假上游的第二个模型没有量化和修改时间，其余字段都有
	for _, key := range []string{"quantization", "modifiedAt"} {
		if _, ok := raw[1][key]; ok {
			t.Errorf("第二个模型没有 %s，响应里不应出现这个键: %s", key, raw[1][key])
		}
	}
}
