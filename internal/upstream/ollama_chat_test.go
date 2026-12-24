package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// collect 返回一个收集事件的 emit，以及读取已收集事件的函数。
func collect() (emit func(llm.StreamEvent) error, events func() []llm.StreamEvent) {
	var got []llm.StreamEvent
	return func(ev llm.StreamEvent) error {
			got = append(got, ev)
			return nil
		}, func() []llm.StreamEvent {
			return got
		}
}

// newChatProvider 起一个测试服务并返回指向它的对话适配器。handler 负责应答，可以顺便检查收到的请求。
func newChatProvider(t *testing.T, handler http.HandlerFunc) (*ollamaProvider, Upstream) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &ollamaProvider{client: srv.Client(), chatClient: srv.Client()},
		Upstream{ID: "fake", Type: TypeOllama, BaseURL: srv.URL}
}

// chatRequest 是发往 Ollama 的对话请求，按中间格式的字段原样编码后的样子。
func chatRequest(stream bool) *llm.ChatRequest {
	temp, topP, maxTokens, seed, freq, pres := 0.7, 0.9, 64, 7, 0.0, 0.5
	return &llm.ChatRequest{
		Model: "llama3.2",
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: "指令"},
			{Role: llm.RoleUser, Content: "天为什么是蓝的"},
		},
		Temperature: &temp, TopP: &topP, MaxTokens: &maxTokens, Seed: &seed,
		FrequencyPenalty: &freq, PresencePenalty: &pres,
		Stop:     []string{"。", "！"},
		JSONMode: true,
		Stream:   stream,
	}
}

func TestEncodeChatRequest(t *testing.T) {
	body, err := json.Marshal(encodeChatRequest(chatRequest(false)))
	if err != nil {
		t.Fatal(err)
	}
	got := string(body)
	for _, want := range []string{
		`"model":"llama3.2"`,
		`"messages":[{"role":"system","content":"指令"},{"role":"user","content":"天为什么是蓝的"}]`,
		`"stream":false`,
		`"format":"json"`,
		`"options":{"frequency_penalty":0,"num_predict":64,"presence_penalty":0.5,"seed":7,"stop":["。","！"],"temperature":0.7,"top_p":0.9}`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("编码结果里应有 %s\n实际 %s", want, got)
		}
	}
}

func TestEncodeChatRequest_OmitsUnsetParameters(t *testing.T) {
	body, err := json.Marshal(encodeChatRequest(&llm.ChatRequest{Model: "m", Messages: []llm.Message{{Role: llm.RoleUser, Content: "hi"}}}))
	if err != nil {
		t.Fatal(err)
	}
	// 没有设置的参数不传，让 Ollama 用模型自己的默认值；为 0 的参数要保留
	if string(body) != `{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":false}` {
		t.Errorf("不符合预期: %s", body)
	}
}

func TestOllamaProvider_Chat_NonStream(t *testing.T) {
	var gotMethod, gotPath, gotType string
	var gotBody []byte
	p, u := newChatProvider(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotType = r.Method, r.URL.Path, r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		// 应答取自 Ollama 官方文档里非流式对话的示例
		io.WriteString(w, `{"model":"llama3.2","created_at":"2023-12-12T14:13:43.416799Z","message":{"role":"assistant","content":"Hello! How are you today?"},"done":true,"total_duration":5191566416,"load_duration":2154458,"prompt_eval_count":26,"prompt_eval_duration":383809000,"eval_count":298,"eval_duration":4799921000}`)
	})
	emit, events := collect()

	err := p.Chat(context.Background(), u, chatRequest(false), emit)

	if err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/chat" || gotType != "application/json" {
		t.Errorf("请求应为 POST /api/chat（JSON），实际 %s %s（%s）", gotMethod, gotPath, gotType)
	}
	if !strings.Contains(string(gotBody), `"stream":false`) || !strings.Contains(string(gotBody), `"options"`) {
		t.Errorf("上游应收到的请求体不符合预期: %s", gotBody)
	}
	got := events()
	want := []llm.StreamEvent{{Delta: "Hello! How are you today?", Done: true, FinishReason: llm.FinishStop, Usage: llm.Usage{PromptTokens: 26, CompletionTokens: 298, TotalTokens: 324}}}
	if len(got) != 1 || got[0] != want[0] {
		t.Errorf("事件不符合预期:\n实际 %+v\n期望 %+v", got, want)
	}
}

func TestOllamaProvider_Chat_NonStream_ContentVariants(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"字符串", `"Hello"`, "Hello"},
		{"内容块数组", `[{"type":"text","text":"你"},{"type":"text","text":"好"}]`, "你好"},
		{"数组里的非文本块被忽略", `[{"type":"text","text":"答案"},{"type":"image","data":"…"}]`, "答案"},
		{"null", `null`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, u := newChatProvider(t, func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":`+tt.content+`},"done":true}`)
			})
			emit, events := collect()

			if err := p.Chat(context.Background(), u, &llm.ChatRequest{Model: "m"}, emit); err != nil {
				t.Fatalf("Chat() 报错: %v", err)
			}
			got := events()
			if len(got) != 1 || got[0].Delta != tt.want {
				t.Errorf("文本 = %q，期望 %q；事件 %+v", got[0].Delta, tt.want, got)
			}
		})
	}
}

func TestOllamaProvider_Chat_FinishLength(t *testing.T) {
	p, u := newChatProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":"说到一"},"done_reason":"length","done":true,"prompt_eval_count":3,"eval_count":5}`)
	})
	emit, events := collect()

	if err := p.Chat(context.Background(), u, &llm.ChatRequest{Model: "m"}, emit); err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	if got := events()[0].FinishReason; got != llm.FinishLength {
		t.Errorf("done_reason 为 length 时结束原因应是 length，实际 %q", got)
	}
}

// streamLines 是 Ollama 流式应答的示例（取自官方文档）。
var streamLines = []string{
	`{"model":"llama3.2","created_at":"2023-08-04T08:52:19.385406455-07:00","message":{"role":"assistant","content":"The","images":null},"done":false}`,
	`{"model":"llama3.2","created_at":"2023-08-04T08:52:19.485406455-07:00","message":{"role":"assistant","content":" sky"},"done":false}`,
	`{"model":"llama3.2","created_at":"2023-08-04T08:52:19.585406455-07:00","message":{"role":"assistant","content":""},"done":false}`,
	`{"model":"llama3.2","created_at":"2023-08-04T19:22:45.499127Z","message":{"role":"assistant","content":""},"done_reason":"stop","done":true,"total_duration":4883583458,"load_duration":1334875,"prompt_eval_count":26,"prompt_eval_duration":342546000,"eval_count":282,"eval_duration":4535599000}`,
}

func TestOllamaProvider_Chat_Stream(t *testing.T) {
	var gotBody []byte
	p, u := newChatProvider(t, func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/x-ndjson")
		for _, line := range streamLines {
			io.WriteString(w, line+"\n")
		}
	})
	emit, events := collect()

	err := p.Chat(context.Background(), u, chatRequest(true), emit)

	if err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	if !strings.Contains(string(gotBody), `"stream":true`) {
		t.Errorf("流式请求应要求上游流式返回: %s", gotBody)
	}
	got := events()
	want := []llm.StreamEvent{
		{Delta: "The"},
		{Delta: " sky"},
		{Delta: "", Done: true, FinishReason: llm.FinishStop, Usage: llm.Usage{PromptTokens: 26, CompletionTokens: 282, TotalTokens: 308}},
	}
	if len(got) != len(want) {
		t.Fatalf("得到 %d 个事件，期望 %d 个: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("第 %d 个事件 = %+v，期望 %+v", i+1, got[i], want[i])
		}
	}
}

func TestOllamaProvider_Chat_Errors(t *testing.T) {
	notFound := `{"error":"model 'nope' not found"}`
	tests := []struct {
		name     string
		handler  http.HandlerFunc
		kind     error
		status   int
		upstream string
		want     string
		// emitted 是出错之前已经交给调用方的事件数：流式应答里先到的那部分文本是有效的
		emitted int
	}{
		{
			name: "模型不存在", status: 404, kind: ErrUpstream, upstream: "model 'nope' not found",
			want: "model 'nope' not found",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, notFound)
			},
		},
		{
			name: "上游内部错误", status: 500, kind: ErrUpstream, upstream: "boom",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, `{"error":"boom"}`)
			},
		},
		{
			name: "应答不是 JSON", kind: ErrBadResponse, want: "不是预期的格式",
			handler: func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "<html>登录页</html>") },
		},
		{
			name: "流在结束前断了", kind: ErrBadResponse, want: "断了", emitted: 1,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, streamLines[0]+"\n")
			},
		},
		{
			name: "流的中途返回错误", kind: ErrUpstream, upstream: "context window exceeded", want: "context window exceeded", emitted: 1,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, streamLines[0]+"\n"+`{"error":"context window exceeded"}`+"\n")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, u := newChatProvider(t, tt.handler)
			emit, events := collect()

			err := p.Chat(context.Background(), u, &llm.ChatRequest{Model: "nope", Stream: true}, emit)

			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, tt.kind) {
				t.Fatalf("应返回 *Error 且属于 %v，实际 %#v", tt.kind, err)
			}
			if e.Status != tt.status || e.UpstreamMessage != tt.upstream {
				t.Errorf("Status=%d UpstreamMessage=%q，期望 %d %q", e.Status, e.UpstreamMessage, tt.status, tt.upstream)
			}
			if tt.want != "" && !strings.Contains(err.Error(), tt.want) {
				t.Errorf("说明应包含 %q，实际: %v", tt.want, err)
			}
			if len(events()) != tt.emitted {
				t.Errorf("出错前交出的事件数 = %d，期望 %d: %+v", len(events()), tt.emitted, events())
			}
		})
	}
}

func TestOllamaProvider_Chat_Unreachable(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	p := &ollamaProvider{client: &http.Client{}, chatClient: &http.Client{}}
	u := Upstream{ID: "x", Type: TypeOllama, BaseURL: closed.URL}
	emit, _ := collect()

	err := p.Chat(context.Background(), u, &llm.ChatRequest{Model: "m"}, emit)

	if !errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), "连接不上") {
		t.Errorf("连不上上游应返回 ErrUnreachable，实际: %v", err)
	}
}

func TestOllamaProvider_Chat_StopsWhenEmitterFails(t *testing.T) {
	p, u := newChatProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		for _, line := range streamLines {
			io.WriteString(w, line+"\n")
		}
	})
	calls := 0
	stop := errors.New("调用方已经断开")

	err := p.Chat(context.Background(), u, &llm.ChatRequest{Model: "m", Stream: true}, func(llm.StreamEvent) error {
		calls++
		return stop
	})

	// emit 出错时要原样返回那个错误，并且不再继续处理
	if !errors.Is(err, stop) || calls != 1 {
		t.Errorf("应原样返回 emit 的错误并停止，实际 err=%v，emit 被调用 %d 次", err, calls)
	}
}

func TestOllamaProvider_Chat_CancelledContext(t *testing.T) {
	p, u := newChatProvider(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{}`) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	emit, _ := collect()

	err := p.Chat(ctx, u, &llm.ChatRequest{Model: "m"}, emit)

	// 既能按「连不上上游」归类，也能按 context.Canceled 判断
	if !errors.Is(err, ErrUnreachable) || !errors.Is(err, context.Canceled) {
		t.Errorf("ctx 取消时应返回可按两种方式判断的错误，实际: %v", err)
	}
}

func TestChatProviderFor(t *testing.T) {
	if _, ok := ChatProviderFor(Upstream{Type: TypeOllama}); !ok {
		t.Error("ollama 类型应支持对话")
	}
	if _, ok := ChatProviderFor(Upstream{Type: "nope"}); ok {
		t.Error("没有登记的类型不应返回对话适配器")
	}
}
