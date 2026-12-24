package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// tagsJSON 模拟 GET /api/tags 的响应：前两个条目照抄 Ollama 官方文档的示例，
// 后面三个是专门补的边界情况（只有 name 的旧格式、没有名字的条目、时间格式不对）。
const tagsJSON = `{
  "models": [
    {
      "name": "deepseek-r1:latest",
      "model": "deepseek-r1:latest",
      "modified_at": "2025-05-10T08:06:48.639712648-07:00",
      "size": 4683075271,
      "digest": "0a8c266910232fd3291e71e5ba1e058cc5af9d411192cf88b6d30e92b6e73163",
      "details": {
        "parent_model": "",
        "format": "gguf",
        "family": "qwen2",
        "families": ["qwen2"],
        "parameter_size": "7.6B",
        "quantization_level": "Q4_K_M"
      }
    },
    {
      "name": "llama3.2:latest",
      "model": "llama3.2:latest",
      "modified_at": "2025-05-04T17:37:44.706015396-07:00",
      "size": 2019393189,
      "digest": "a80c4f17acd55265feec403c7aef86be0c25983ab27d83f3bcd3abbcb5b8b72",
      "details": {
        "parent_model": "",
        "format": "gguf",
        "family": "llama",
        "families": ["llama"],
        "parameter_size": "3.2B",
        "quantization_level": "Q4_K_M"
      }
    },
    {"name": "legacy:latest", "size": 12, "details": {"families": ["mistral"]}},
    {"size": 99, "details": {"family": "orphan"}},
    {"model": "bad-time:latest", "modified_at": "not-a-time", "size": 5}
  ]
}`

// newFakeOllama 起一个行为像 Ollama 管理接口的测试服务，返回它和一个指向它的上游。
func newFakeOllama(t *testing.T) (*httptest.Server, Upstream) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/version", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"0.5.1"}`))
	})
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(tagsJSON))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, Upstream{ID: "fake", Type: TypeOllama, BaseURL: srv.URL}
}

func TestOllamaProvider_Check(t *testing.T) {
	srv, u := newFakeOllama(t)

	status, err := (&ollamaProvider{client: srv.Client()}).Check(context.Background(), u)

	if err != nil {
		t.Fatalf("Check() 报错: %v", err)
	}
	if status.Version != "0.5.1" {
		t.Errorf("Version = %q，期望 0.5.1", status.Version)
	}
	if status.Latency <= 0 {
		t.Errorf("应记录到往返耗时，实际 %v", status.Latency)
	}
}

func TestOllamaProvider_BaseURLWithTrailingSlash(t *testing.T) {
	srv, u := newFakeOllama(t)
	u.BaseURL += "/"

	if _, err := (&ollamaProvider{client: srv.Client()}).Check(context.Background(), u); err != nil {
		t.Fatalf("baseUrl 带末尾斜杠时也应能访问: %v", err)
	}
}

func TestOllamaProvider_ListModels(t *testing.T) {
	srv, u := newFakeOllama(t)

	models, err := (&ollamaProvider{client: srv.Client()}).ListModels(context.Background(), u)

	if err != nil {
		t.Fatalf("ListModels() 报错: %v", err)
	}
	deepseekTime := time.Date(2025, 5, 10, 8, 6, 48, 639712648, time.FixedZone("-0700", -7*3600))
	want := []Model{
		{ID: "deepseek-r1:latest", Family: "qwen2", ParameterSize: "7.6B", Quantization: "Q4_K_M", SizeBytes: 4683075271, ModifiedAt: deepseekTime},
		{ID: "llama3.2:latest", Family: "llama", ParameterSize: "3.2B", Quantization: "Q4_K_M", SizeBytes: 2019393189},
		{ID: "legacy:latest", Family: "mistral", SizeBytes: 12},
		{ID: "bad-time:latest", SizeBytes: 5},
	}
	want[1].ModifiedAt = time.Date(2025, 5, 4, 17, 37, 44, 706015396, time.FixedZone("-0700", -7*3600))
	if len(models) != len(want) {
		t.Fatalf("得到 %d 个模型，期望 %d 个: %+v", len(models), len(want), models)
	}
	for i := range want {
		got, exp := models[i], want[i]
		// 解析出来的时间带的是未命名的时区，和这里构造的命名时区不能用 == 比，统一换成 UTC 再比
		got.ModifiedAt, exp.ModifiedAt = got.ModifiedAt.UTC(), exp.ModifiedAt.UTC()
		if got != exp {
			t.Errorf("第 %d 个模型 = %+v\n期望 %+v", i+1, got, exp)
		}
	}
}

func TestOllamaProvider_ListModelsEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":[]}`))
	}))
	defer srv.Close()
	u := Upstream{ID: "fake", Type: TypeOllama, BaseURL: srv.URL}

	models, err := (&ollamaProvider{client: srv.Client()}).ListModels(context.Background(), u)

	if err != nil {
		t.Fatalf("ListModels() 报错: %v", err)
	}
	if models == nil || len(models) != 0 {
		t.Errorf("没有模型时应返回空的切片（JSON 里是 []），实际 %#v", models)
	}
}

func TestOllamaProvider_Errors(t *testing.T) {
	unreachable := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	unreachable.Close()
	unreachableURL := unreachable.URL

	tests := []struct {
		name    string
		handler http.HandlerFunc
		url     string
		want    string
	}{
		{"连不上", nil, unreachableURL, "连接不上"},
		{"状态码异常", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }, "", "返回了异常状态: 403 Forbidden"},
		{"响应不是 JSON", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>登录页</html>"))
		}, "", "不是预期的格式"},
		{"地址写坏了", nil, "http://[::1", "地址不合法"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseURL := tt.url
			if tt.handler != nil {
				srv := httptest.NewServer(tt.handler)
				defer srv.Close()
				baseURL = srv.URL
			}
			u := Upstream{ID: "fake", Type: TypeOllama, BaseURL: baseURL}
			p := &ollamaProvider{client: &http.Client{Timeout: 5 * time.Second}}

			if err := p.get(context.Background(), u, "/api/tags", &struct{}{}); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("错误应包含 %q，实际: %v", tt.want, err)
			}
		})
	}
}

func TestOllamaProvider_CancelledContext(t *testing.T) {
	srv, u := newFakeOllama(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := (&ollamaProvider{client: srv.Client()}).Check(ctx, u)

	if err == nil {
		t.Fatal("ctx 已取消时应返回错误")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("错误应能按 context.Canceled 判断，实际: %v", err)
	}
}

func TestOllamaProvider_SendsNoBodyAndExpectsJSON(t *testing.T) {
	var gotMethod, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotAccept = r.Method, r.Header.Get("Accept")
		_ = json.NewEncoder(w).Encode(map[string]string{"version": "0.5.1"})
	}))
	defer srv.Close()

	_, err := (&ollamaProvider{client: srv.Client()}).ListModels(context.Background(), Upstream{ID: "fake", Type: TypeOllama, BaseURL: srv.URL + "/"})
	if err != nil {
		t.Fatalf("ListModels() 报错: %v", err)
	}
	if gotMethod != http.MethodGet {
		t.Errorf("请求方法 = %s，期望 GET", gotMethod)
	}
	if gotAccept != "application/json" {
		t.Errorf("Accept = %q，期望 application/json", gotAccept)
	}
}
