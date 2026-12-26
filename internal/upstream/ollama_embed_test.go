package upstream

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// embedRequest 是一份带两个输入的向量请求。
func embedRequest() *llm.EmbedRequest {
	return &llm.EmbedRequest{Model: "all-minilm", Input: []string{"Why is the sky blue?", "Why is the grass green?"}}
}

func TestOllamaProvider_Embed(t *testing.T) {
	var gotMethod, gotPath, gotType string
	var gotBody []byte
	p, u := newChatProvider(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotType = r.Method, r.URL.Path, r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		// 应答的写法取自 Ollama 官方文档里的例子（数值只留了前几个）
		io.WriteString(w, `{"model":"all-minilm","embeddings":[[0.010071029,-0.0017594862,0.05007221],[-0.0098027075,0.06042469,0.025257962]],"total_duration":14143917,"load_duration":1019500,"prompt_eval_count":16}`)
	})

	res, err := p.Embed(context.Background(), u, embedRequest())

	if err != nil {
		t.Fatalf("Embed() 报错: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/embed" || gotType != "application/json" {
		t.Errorf("请求应为 POST /api/embed（JSON），实际 %s %s（%s）", gotMethod, gotPath, gotType)
	}
	// 一批输入放在同一个请求里；不悄悄截断；没有要求维数时不传 dimensions
	wantBody := `{"model":"all-minilm","input":["Why is the sky blue?","Why is the grass green?"],"truncate":false}`
	if string(gotBody) != wantBody {
		t.Errorf("上游应收到的请求体不符合预期:\n实际 %s\n期望 %s", gotBody, wantBody)
	}
	want := llm.EmbedResponse{
		Embeddings: [][]float64{{0.010071029, -0.0017594862, 0.05007221}, {-0.0098027075, 0.06042469, 0.025257962}},
		Usage:      llm.Usage{PromptTokens: 16, TotalTokens: 16},
	}
	if !reflect.DeepEqual(res, want) {
		t.Errorf("结果不符合预期:\n实际 %+v\n期望 %+v", res, want)
	}
}

func TestOllamaProvider_Embed_SingleInputIsAnArray(t *testing.T) {
	var gotBody []byte
	p, u := newChatProvider(t, func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		io.WriteString(w, `{"embeddings":[[0.1,0.2]],"prompt_eval_count":2}`)
	})

	if _, err := p.Embed(context.Background(), u, &llm.EmbedRequest{Model: "m", Input: []string{"你好"}}); err != nil {
		t.Fatalf("Embed() 报错: %v", err)
	}
	// 上游也接受单个字符串，这里一律写成数组：一个地方处理一种写法
	if want := `{"model":"m","input":["你好"],"truncate":false}`; string(gotBody) != want {
		t.Errorf("上游应收到的请求体不符合预期:\n实际 %s\n期望 %s", gotBody, want)
	}
}

func TestOllamaProvider_Embed_Dimensions(t *testing.T) {
	request := embedRequest()
	dims := 4
	request.Dimensions = &dims

	t.Run("上游照要求的维数返回", func(t *testing.T) {
		var gotBody []byte
		p, u := newChatProvider(t, func(w http.ResponseWriter, r *http.Request) {
			gotBody, _ = io.ReadAll(r.Body)
			io.WriteString(w, `{"embeddings":[[1,0,0,0],[0,1,0,0]],"prompt_eval_count":16}`)
		})

		res, err := p.Embed(context.Background(), u, request)

		if err != nil {
			t.Fatalf("Embed() 报错: %v", err)
		}
		if !strings.Contains(string(gotBody), `"dimensions":4`) {
			t.Errorf("上游应收到的 dimensions，实际请求体: %s", gotBody)
		}
		if len(res.Embeddings) != 2 || len(res.Embeddings[0]) != 4 {
			t.Errorf("结果不符合预期: %+v", res.Embeddings)
		}
	})

	t.Run("上游没有照办时不交出没截短的向量", func(t *testing.T) {
		p, u := newChatProvider(t, func(w http.ResponseWriter, _ *http.Request) {
			// 旧版本的 Ollama 不认识 dimensions：字段被忽略，返回的还是模型自己的维数
			io.WriteString(w, `{"embeddings":[[1,0,0],[0,1,0]],"prompt_eval_count":16}`)
		})

		_, err := p.Embed(context.Background(), u, request)

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrBadResponse) {
			t.Fatalf("应返回属于 ErrBadResponse 的 *Error，实际 %#v", err)
		}
		if want := "要求 4 维的向量，上游返回了 3 维"; !strings.Contains(err.Error(), want) {
			t.Errorf("说明应包含 %q，实际: %v", want, err)
		}
	})
}

func TestOllamaProvider_Embed_BadResponses(t *testing.T) {
	tests := []struct {
		name  string
		reply string
		want  string
	}{
		{"少了一条向量", `{"embeddings":[[0.1]]}`, "输入 2 条，上游返回了 1 条向量"},
		{"多了一条向量", `{"embeddings":[[0.1],[0.1],[0.1]]}`, "输入 2 条，上游返回了 3 条向量"},
		{"没有 embeddings", `{}`, "输入 2 条，上游返回了 0 条向量"},
		{"向量是空的", `{"embeddings":[[],[0.1]]}`, "第 1 条输入的向量是空的"},
		{"embeddings 不是数组", `{"embeddings":"0.1"}`, "向量响应不是预期的格式"},
		{"不是 JSON", `<html>登录页</html>`, "向量响应不是预期的格式"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, u := newChatProvider(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, tt.reply) })

			_, err := p.Embed(context.Background(), u, embedRequest())

			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, ErrBadResponse) {
				t.Fatalf("应返回属于 ErrBadResponse 的 *Error，实际 %#v", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("说明应包含 %q，实际: %v", tt.want, err)
			}
		})
	}
}

func TestOllamaProvider_Embed_UpstreamErrors(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		reply    string
		upstream string
	}{
		{name: "模型不存在", status: http.StatusNotFound, reply: `{"error":"model 'nope' not found"}`, upstream: "model 'nope' not found"},
		{name: "输入超出了上下文长度", status: http.StatusBadRequest, reply: `{"error":"input length exceeds context length"}`, upstream: "input length exceeds context length"},
		{name: "模型不支持向量", status: http.StatusBadRequest, reply: `{"error":"does not support embed"}`, upstream: "does not support embed"},
		// 没有状态码：上游答应了请求，却在应答里报了错
		{name: "应答里带着错误", reply: `{"error":"something went wrong"}`, upstream: "something went wrong"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, u := newChatProvider(t, func(w http.ResponseWriter, _ *http.Request) {
				if tt.status != 0 {
					w.WriteHeader(tt.status)
				}
				io.WriteString(w, tt.reply)
			})

			_, err := p.Embed(context.Background(), u, embedRequest())

			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) {
				t.Fatalf("应返回属于 ErrUpstream 的 *Error，实际 %#v", err)
			}
			if e.Status != tt.status || e.UpstreamMessage != tt.upstream {
				t.Errorf("Status=%d UpstreamMessage=%q，期望 %d %q", e.Status, e.UpstreamMessage, tt.status, tt.upstream)
			}
		})
	}
}

func TestOllamaProvider_Embed_Unreachable(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	p := &ollamaProvider{client: &http.Client{}, chatClient: &http.Client{}}
	u := Upstream{ID: "x", Type: TypeOllama, BaseURL: closed.URL}

	_, err := p.Embed(context.Background(), u, embedRequest())

	if !errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), "连接不上") {
		t.Errorf("连不上上游应返回 ErrUnreachable，实际: %v", err)
	}
}

func TestOllamaProvider_Embed_CancelledContext(t *testing.T) {
	p, u := newChatProvider(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{}`) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := p.Embed(ctx, u, embedRequest())

	// 既能按「连不上上游」归类，也能按 context.Canceled 判断
	if !errors.Is(err, ErrUnreachable) || !errors.Is(err, context.Canceled) {
		t.Errorf("ctx 取消时应返回可按两种方式判断的错误，实际: %v", err)
	}
}

// 向量请求要等模型加载，可能很久：用的是不设超时的那一个 client，不是探测、列模型用的那个。
func TestOllamaProvider_Embed_WaitsForTheModel(t *testing.T) {
	p, u := newChatProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"embeddings":[[0.1],[0.2]]}`)
	})
	p.client = &http.Client{Transport: brokenTransport{}}

	if _, err := p.Embed(context.Background(), u, embedRequest()); err != nil {
		t.Errorf("向量请求不应走带超时的 client，实际报错: %v", err)
	}
}

// brokenTransport 是一个一定失败的 Transport。
type brokenTransport struct{}

func (brokenTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("这个 client 不该被用到")
}

func TestEmbedProviderFor(t *testing.T) {
	if _, ok := EmbedProviderFor(Upstream{Type: TypeOllama}); !ok {
		t.Error("ollama 类型应支持向量")
	}
	if _, ok := EmbedProviderFor(Upstream{Type: "nope"}); ok {
		t.Error("没有登记的类型不应返回向量适配器")
	}
}
