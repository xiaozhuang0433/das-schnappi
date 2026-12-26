package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/anthropic"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/openai"
)

// newFakeOpenAI 起一个讲 OpenAI 格式的测试服务并返回指向它的适配器。handler 负责应答，可以顺便检查收到的请求。
func newFakeOpenAI(t *testing.T, handler http.HandlerFunc) (*ollamaProvider, Upstream) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &ollamaProvider{client: srv.Client(), chatClient: srv.Client()},
		Upstream{ID: "fake", Type: TypeOllama, BaseURL: srv.URL}
}

// chatRequest 解一份带工具、带网关不认识的参数的对话请求。
func chatRequest(t *testing.T, stream bool) *llm.ChatRequest {
	t.Helper()
	req, err := openai.DecodeChatRequest([]byte(`{
		"model": "alias", "stream": ` + fmt.Sprint(stream) + `, "temperature": 0, "tool_choice": "required", "some_future_param": [1, 2],
		"messages": [{"role": "user", "content": "巴黎的天气"}, {"role": "user", "content": "东京的呢"}]
	}`))
	if err != nil {
		t.Fatalf("DecodeChatRequest() 报错: %v", err)
	}
	return req
}

// collectChunks 返回一个收集应答片段的 emit，以及读取已收集片段的函数。
func collectChunks() (emit func([]byte) error, chunks func() [][]byte) {
	var got [][]byte
	return func(chunk []byte) error {
			got = append(got, chunk)
			return nil
		}, func() [][]byte {
			return got
		}
}

// completionReply 是一份 OpenAI 格式的非流式应答。
const completionReply = `{"id":"chatcmpl-abc","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"你好！很高兴见到你。","tool_calls":null},"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":12,"total_tokens":20}}`

func TestOllamaProvider_Chat_NonStream(t *testing.T) {
	var gotMethod, gotPath, gotType, gotAccept string
	var gotBody []byte
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotType, gotAccept = r.Method, r.URL.Path, r.Header.Get("Content-Type"), r.Header.Get("Accept")
		gotBody, _ = io.ReadAll(r.Body)
		io.WriteString(w, completionReply)
	})
	req := chatRequest(t, false)
	req.Model = "upstream-model" // 转发时模型名已经换成上游那边的
	emit, chunks := collectChunks()

	err := p.Chat(context.Background(), u, req, emit)

	if err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/chat/completions" || gotType != "application/json" || gotAccept != "application/json" {
		t.Errorf("请求应为 POST /v1/chat/completions（JSON），实际 %s %s（%s，Accept %s）", gotMethod, gotPath, gotType, gotAccept)
	}
	// 顶层只换了 model、messages：别的字段原样带给上游，包括网关不认识的
	var sent map[string]json.RawMessage
	if err := json.Unmarshal(gotBody, &sent); err != nil {
		t.Fatalf("发给上游的请求体不是 JSON: %v", err)
	}
	if string(sent["model"]) != `"upstream-model"` || string(sent["temperature"]) != "0" || string(sent["tool_choice"]) != `"required"` ||
		string(sent["some_future_param"]) != "[1, 2]" || string(sent["stream"]) != "false" {
		t.Errorf("发给上游的请求体不符合预期: %s", gotBody)
	}
	var messages []map[string]json.RawMessage
	if err := json.Unmarshal(sent["messages"], &messages); err != nil || len(messages) != 2 || string(messages[1]["content"]) != `"东京的呢"` {
		t.Errorf("发给上游的消息不符合预期: %s（%v）", sent["messages"], err)
	}

	// 应答原样交给 emit 一次：一个字节都不改
	if got := chunks(); len(got) != 1 || strings.TrimSpace(string(got[0])) != completionReply {
		t.Errorf("应答应原样交出去，实际 %q", got)
	}
}

func TestOllamaProvider_Chat_ForwardsWhatItCannotInterpret(t *testing.T) {
	var gotBody []byte
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		io.WriteString(w, completionReply)
	})
	emit, _ := collectChunks()
	// 图片、reasoning_content、tool_choice 指定函数、思考的档位：网关一概不解释，原样带到
	body := `{"model":"m","messages":[
		{"role":"user","content":[{"type":"text","text":"看图"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]},
		{"role":"assistant","content":null,"reasoning_content":"想一想","tool_calls":[{"id":"call_1","type":"function","function":{"name":"f","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"结果"}],
		"tool_choice":{"type":"function","function":{"name":"f"}},"reasoning_effort":"high"}`
	req, err := openai.DecodeChatRequest([]byte(body))
	if err != nil {
		t.Fatalf("DecodeChatRequest() 报错: %v", err)
	}

	if err := p.Chat(context.Background(), u, req, emit); err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	var sent map[string]json.RawMessage
	json.Unmarshal(gotBody, &sent)
	for key, want := range map[string]string{
		"tool_choice":      `{"type":"function","function":{"name":"f"}}`,
		"reasoning_effort": `"high"`,
	} {
		if compact(t, sent[key]) != want {
			t.Errorf("发给上游的 %s = %s，期望 %s", key, sent[key], want)
		}
	}
	sentMessages := compact(t, sent["messages"])
	for _, want := range []string{`"image_url"`, `"data:image/png;base64,AA=="`, `"reasoning_content":"想一想"`, `"tool_call_id":"call_1"`} {
		if !strings.Contains(sentMessages, want) {
			t.Errorf("发给上游的消息里应有 %s，实际 %s", want, sentMessages)
		}
	}
}

// streamReply 是 OpenAI 格式的流式应答，一行一个事件。
var streamReply = []string{
	`data: {"id":"chatcmpl-abc","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"你"},"logprobs":null,"finish_reason":null}]}` + "\n",
	"\n",
	`data: {"id":"chatcmpl-abc","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"content":"好"},"logprobs":null,"finish_reason":null}]}` + "\n",
	"\n",
	`data: {"id":"chatcmpl-abc","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}` + "\n",
	"\n",
	"data: [DONE]\n",
	"\n",
}

func TestOllamaProvider_Chat_Stream(t *testing.T) {
	var gotAccept string
	var gotBody []byte
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotAccept = r.Header.Get("Accept")
		w.Header().Set("Content-Type", "text/event-stream")
		for _, line := range streamReply {
			io.WriteString(w, line)
			w.(http.Flusher).Flush()
			time.Sleep(20 * time.Millisecond)
		}
	})
	emit, chunks := collectChunks()

	if err := p.Chat(context.Background(), u, chatRequest(t, true), emit); err != nil {
		t.Fatalf("Chat() 报错: %v", err)
	}
	if gotAccept != "text/event-stream" || !strings.Contains(string(gotBody), `"stream":true`) {
		t.Errorf("流式请求应要 SSE、带上 stream=true，实际 Accept=%s，请求体 %s", gotAccept, gotBody)
	}
	// 读到哪里交到哪里：每一行原样交出去，先后不变，不攒到最后
	got := chunks()
	if len(got) != len(streamReply) {
		t.Fatalf("应逐行交出 %d 段，实际 %d 段: %q", len(streamReply), len(got), got)
	}
	for i := range streamReply {
		if string(got[i]) != streamReply[i] {
			t.Errorf("第 %d 行 = %q，期望 %q", i+1, got[i], streamReply[i])
		}
	}
}

// statusHandler 回应一个出错的状态码和一段应答体。
func statusHandler(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

// 上游用出错的状态码报错：流式、非流式都一样，在读应答体之前就知道了。
func TestOllamaProvider_Chat_ErrorStatus(t *testing.T) {
	tests := []struct {
		name     string
		handler  http.HandlerFunc
		status   int
		upstream string
	}{
		{
			name: "模型不存在（OpenAI 格式的错误）", status: 404, upstream: "model 'nope' not found",
			handler: statusHandler(http.StatusNotFound, `{"error":{"message":"model 'nope' not found","type":"api_error","param":null,"code":null}}`),
		},
		{
			name: "上游认为请求不合法", status: 400, upstream: "invalid prompt",
			handler: statusHandler(http.StatusBadRequest, `{"error":"invalid prompt"}`),
		},
		{
			name: "模型不支持这个接口", status: 501, upstream: "does not support embeddings",
			handler: statusHandler(http.StatusNotImplemented, `{"error":{"message":"does not support embeddings","type":"api_error"}}`),
		},
		{
			name: "状态码说明不了什么", status: 502, upstream: `<html>502 Bad Gateway</html>`,
			handler: statusHandler(http.StatusBadGateway, `<html>502 Bad Gateway</html>`),
		},
	}
	for _, tt := range tests {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/流式=%v", tt.name, stream), func(t *testing.T) {
				p, u := newFakeOpenAI(t, tt.handler)
				emit, chunks := collectChunks()

				err := p.Chat(context.Background(), u, chatRequest(t, stream), emit)

				var e *Error
				if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) {
					t.Fatalf("应返回属于 ErrUpstream 的 *Error，实际 %#v", err)
				}
				if e.Status != tt.status || e.UpstreamMessage != tt.upstream {
					t.Errorf("Status=%d UpstreamMessage=%q，期望 %d %q", e.Status, e.UpstreamMessage, tt.status, tt.upstream)
				}
				if !strings.Contains(err.Error(), tt.upstream) || len(chunks()) != 0 {
					t.Errorf("说明应带上上游给的说明，且什么都没交出去: %v（%q）", err, chunks())
				}
			})
		}
	}
}

// 状态码是 200，应答的内容却不对，或者根本是一条错误：这时流式和非流式的表现不同。
func TestOllamaProvider_Chat_BadReply(t *testing.T) {
	cut := func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, streamReply[0]) }
	tests := []struct {
		name     string
		stream   bool
		handler  http.HandlerFunc
		kind     error
		upstream string // 上游给的说明；不是上游出错时为空
		want     string // 网关的说明里应包含的内容
		emitted  int    // 出错之前已经交给调用方的段数
	}{
		{
			name: "非流式：应答不是 JSON", kind: ErrBadResponse, want: "对话响应不是一个 JSON 对象",
			handler: func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "<html>登录页</html>") },
		},
		{
			name: "非流式：应答是空的", kind: ErrBadResponse, want: "对话响应不是一个 JSON 对象",
			handler: func(w http.ResponseWriter, _ *http.Request) {},
		},
		{
			name: "非流式：应答不是对象", kind: ErrBadResponse, want: "对话响应不是一个 JSON 对象",
			handler: func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `[1,2]`) },
		},
		{
			name: "非流式：应答里是一条错误", kind: ErrUpstream, upstream: "the input length exceeds the context length", want: "input length exceeds",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, `{"error":{"message":"the input length exceeds the context length","type":"api_error","param":null,"code":null}}`)
			},
		},
		{
			name: "流式：内容不是事件流", stream: true, kind: ErrBadResponse, want: "没有按事件流应答",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, "<!DOCTYPE html>\n<html>登录页</html>\n")
			},
		},
		{
			name: "流式：应答是一个普通的 JSON 对象，不是流", stream: true, kind: ErrBadResponse, want: "没有按事件流应答",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, completionReply)
			},
		},
		{
			name: "流式：应答不是流，是一条错误", stream: true, kind: ErrUpstream, upstream: "模型加载失败",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, `{"error":{"message":"模型加载失败","type":"api_error"}}`)
			},
		},
		{
			name: "流式：应答是空的", stream: true, kind: ErrBadResponse, want: "断了",
			handler: func(w http.ResponseWriter, _ *http.Request) {},
		},
		{
			name: "流式：在结束前断了", stream: true, kind: ErrBadResponse, want: "断了", emitted: 1, handler: cut,
		},
		{
			name: "流式：一上来就是一条错误", stream: true, kind: ErrUpstream, upstream: "the input length exceeds the context length",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, `data: {"error":{"message":"the input length exceeds the context length","type":"api_error","param":null,"code":null}}`+"\n")
			},
		},
		{
			name: "流式：流到中途返回错误", stream: true, kind: ErrUpstream, upstream: "context window exceeded", emitted: 1,
			handler: func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, streamReply[0]+`data: {"error":{"message":"context window exceeded","type":"api_error"}}`+"\n")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, u := newFakeOpenAI(t, tt.handler)
			emit, chunks := collectChunks()

			err := p.Chat(context.Background(), u, chatRequest(t, tt.stream), emit)

			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, tt.kind) {
				t.Fatalf("应返回 *Error 且属于 %v，实际 %#v", tt.kind, err)
			}
			if e.Status != 0 || e.UpstreamMessage != tt.upstream {
				t.Errorf("Status=%d UpstreamMessage=%q，期望 0 %q", e.Status, e.UpstreamMessage, tt.upstream)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("说明应包含 %q，实际: %v", tt.want, err)
			}
			// 出错之前交出去的收不回来，出错的那一行不交
			if len(chunks()) != tt.emitted {
				t.Errorf("出错前应交出 %d 段，实际 %d 段: %q", tt.emitted, len(chunks()), chunks())
			}
		})
	}
}

// 回答的内容里出现 error 这个词、或者带着值为 null 的 error 字段，都不是出错。
func TestStreamError_OnlyRealErrors(t *testing.T) {
	for _, line := range []string{
		"\n",
		"data: [DONE]\n",
		`data: {"id":"chatcmpl-1","choices":[{"index":0,"delta":{"content":"error handling in Go: errors.Is 和 errors.As"},"logprobs":null,"finish_reason":null}]}` + "\n",
		`data: {"id":"chatcmpl-1","error":null,"choices":[{"index":0,"delta":{"content":"好"},"finish_reason":"stop"}]}` + "\n",
		`data: {"id":"chatcmpl-1","choices":[{"delta":{"content":"{"error": "not top level"}"}}]}` + "\n",
		": keep-alive\n",
		"event: ping\n",
	} {
		if err := streamError([]byte(line)); err != nil {
			t.Errorf("%q 不是出错，实际判成了 %v", line, err)
		}
	}
	for _, tt := range []struct{ line, want string }{
		{`data: {"error":{"message":"oops","type":"api_error"}}` + "\n", "oops"},
		{`data: {"error":"oops"}` + "\n", "oops"},
		{"data:{\"error\":{\"message\":\"oops\"}}\n", "oops"},
		{`  data: {"error":{"message":"oops"}}`, "oops"}, // 行尾没有换行
	} {
		err := streamError([]byte(tt.line))
		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || e.UpstreamMessage != tt.want || e.Status != 0 {
			t.Errorf("%q 应判成上游出错（%q），实际 %#v", tt.line, tt.want, err)
		}
	}
}

// 流的第一行必须是事件流的写法：以 data: 这类字段名开头，或者是注释、空行。
func TestIsEventLine(t *testing.T) {
	for _, line := range []string{"data: {\"a\":1}\n", "\n", ": keep-alive\n", "event: ping\n", "id: 1\n", "retry: 100\n", "  data: x\n", "data:[DONE]"} {
		if !isEventLine([]byte(line)) {
			t.Errorf("%q 应算事件流的写法", line)
		}
		if err := offStreamError([]byte(line)); err != nil {
			t.Errorf("%q 是事件流的写法，不应报错，实际 %v", line, err)
		}
	}
	for _, line := range []string{"<html>登录页</html>\n", "{\"error\":{\"message\":\"oops\"}}\n", "data\n", "{\n  \"error\": \"多行的\"\n}"} {
		if isEventLine([]byte(line)) {
			t.Errorf("%q 不应算事件流的写法", line)
		}
	}
	err := offStreamError([]byte("{\"error\":{\"message\":\"oops\"}}\n"))
	var e *Error
	if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || e.UpstreamMessage != "oops" {
		t.Errorf("不是流、而是一条错误时应按上游出错处理，实际 %#v", err)
	}
	// 不是事件流，也不是一条完整的错误（比如多行写法的 JSON 的第一行、网页）：按应答格式不对处理
	for _, line := range []string{"{\n", "<!DOCTYPE html>\n", "data\n"} {
		if err := offStreamError([]byte(line)); !errors.Is(err, ErrBadResponse) {
			t.Errorf("%q 不是事件流的写法，应按应答格式不对处理，实际 %#v", line, err)
		}
	}
}

// 结束标记交出去之后连接断了：结果已经完整，不算出错。没有结束标记就断，才算。
func TestRelayStream_Disconnect(t *testing.T) {
	cut := errors.New("connection reset by peer")
	t.Run("结束标记之后断开", func(t *testing.T) {
		emit, chunks := collectChunks()
		reader := io.MultiReader(strings.NewReader(strings.Join(streamReply, "")), iotest.ErrReader(cut))

		err := relayStream(context.Background(), reader, emit, dataStream)

		if err != nil || len(chunks()) != len(streamReply) {
			t.Errorf("结束后断开应算成功，实际 err=%v，交出 %d 段", err, len(chunks()))
		}
	})
	t.Run("结束标记之前断开", func(t *testing.T) {
		emit, chunks := collectChunks()
		reader := io.MultiReader(strings.NewReader(streamReply[0]+streamReply[1]), iotest.ErrReader(cut))

		err := relayStream(context.Background(), reader, emit, dataStream)

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrBadResponse) || !strings.Contains(err.Error(), cut.Error()) || len(chunks()) != 2 {
			t.Errorf("应按应答格式不对处理并带上断开的原因，实际 %#v（交出 %d 段）", err, len(chunks()))
		}
	})
}

func TestOllamaProvider_Chat_StopsWhenEmitterFails(t *testing.T) {
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
		for _, line := range streamReply {
			io.WriteString(w, line)
		}
	})
	calls := 0
	stop := errors.New("调用方已经断开")

	err := p.Chat(context.Background(), u, chatRequest(t, true), func([]byte) error {
		calls++
		return stop
	})

	// emit 出错时要原样返回那个错误，并且不再继续读
	if !errors.Is(err, stop) || calls != 1 {
		t.Errorf("应原样返回 emit 的错误并停止，实际 err=%v，emit 被调用 %d 次", err, calls)
	}
}

func TestOllamaProvider_Chat_Unreachable(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closed.Close()
	p := &ollamaProvider{client: &http.Client{}, chatClient: &http.Client{}}
	u := Upstream{ID: "x", Type: TypeOllama, BaseURL: closed.URL}
	emit, _ := collectChunks()

	err := p.Chat(context.Background(), u, chatRequest(t, false), emit)

	if !errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), "连接不上") {
		t.Errorf("连不上上游应返回 ErrUnreachable，实际: %v", err)
	}
}

func TestOllamaProvider_Chat_CancelledContext(t *testing.T) {
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, completionReply) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	emit, _ := collectChunks()

	err := p.Chat(ctx, u, chatRequest(t, false), emit)

	// 既能按「连不上上游」归类，也能按 context.Canceled 判断
	if !errors.Is(err, ErrUnreachable) || !errors.Is(err, context.Canceled) {
		t.Errorf("ctx 取消时应返回可按两种方式判断的错误，实际: %v", err)
	}
}

// 数据面的请求要等模型加载，可能很久：用的是不设超时的那一个 client，不是探测、列模型用的那个。
func TestOllamaProvider_Chat_WaitsForTheModel(t *testing.T) {
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, completionReply) })
	p.client = &http.Client{Transport: brokenTransport{}}
	emit, _ := collectChunks()

	if err := p.Chat(context.Background(), u, chatRequest(t, false), emit); err != nil {
		t.Errorf("数据面请求不应走带超时的 client，实际报错: %v", err)
	}
}

// brokenTransport 是一个一定失败的 Transport。
type brokenTransport struct{}

func (brokenTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("这个 client 不该被用到")
}

// embedReq 解析一个向量请求。出错时让测试停下来。
func embedReq(t *testing.T, body string) *llm.RelayRequest {
	t.Helper()
	req, err := openai.DecodeRelayRequest([]byte(body), llm.EndpointEmbeddings)
	if err != nil {
		t.Fatalf("DecodeRelayRequest() 报错: %v", err)
	}
	return req
}

// relayWith 让 Relay 收一个只收内容的口：这些用例不看应答的类型。
func relayWith(p *ollamaProvider, ctx context.Context, u Upstream, req *llm.RelayRequest, emit func([]byte) error) error {
	return p.Relay(ctx, u, req, Sink{Chunk: emit})
}

// relayAll 发一次原样转发的请求，把交给 emit 的每一段拼起来返回。
func relayAll(ctx context.Context, p *ollamaProvider, u Upstream, req *llm.RelayRequest) (string, error) {
	var out strings.Builder
	err := relayWith(p, ctx, u, req, func(chunk []byte) error {
		out.Write(chunk)
		return nil
	})
	return out.String(), err
}

func TestOllamaProvider_Relay(t *testing.T) {
	var gotMethod, gotPath, gotAccept string
	var gotBody []byte
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotAccept = r.Method, r.URL.Path, r.Header.Get("Accept")
		gotBody, _ = io.ReadAll(r.Body)
		io.WriteString(w, `{"object":"list","data":[{"object":"embedding","embedding":[0.1,-0.2],"index":0}],"model":"m","usage":{"prompt_tokens":2,"total_tokens":2}}`)
	})
	req := embedReq(t, `{"model":"alias","input":"你好","dimensions":256,"encoding_format":"base64"}`)
	// 网关在选去处之后把模型名换成了上游那边的
	req.Model = "real-model"

	got, err := relayAll(context.Background(), p, u, req)

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/v1/embeddings" || gotAccept != "application/json" {
		t.Errorf("请求应为 POST /v1/embeddings（JSON），实际 %s %s（Accept %s）", gotMethod, gotPath, gotAccept)
	}
	// 只把模型名换成上游那边的，其余的字段原样带上
	if want := `{"dimensions":256,"encoding_format":"base64","input":"你好","model":"real-model"}`; string(gotBody) != want {
		t.Errorf("发给上游的请求体不符合预期:\n实际 %s\n期望 %s", gotBody, want)
	}
	// 应答原样交出去
	if !strings.HasPrefix(got, `{"object":"list","data":[{"object":"embedding","embedding":[0.1,-0.2],"index":0}]`) {
		t.Errorf("应答应原样交出去，实际 %s", got)
	}
}

// completeReq 解析一个文本补全请求。出错时让测试停下来。
func completeReq(t *testing.T, body string) *llm.RelayRequest {
	t.Helper()
	req, err := openai.DecodeRelayRequest([]byte(body), llm.EndpointCompletions)
	if err != nil {
		t.Fatalf("DecodeRelayRequest() 报错: %v", err)
	}
	return req
}

// textLines 是一份文本补全的流式应答（OpenAI 的格式），每一项是流里的一行。
var textLines = []string{
	`data: {"id":"cmpl-1","object":"text_completion","model":"m","choices":[{"text":"Paris","index":0,"logprobs":null,"finish_reason":null}]}` + "\n",
	"\n",
	`data: {"id":"cmpl-1","object":"text_completion","model":"m","choices":[{"text":"","index":0,"logprobs":null,"finish_reason":"length"}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}` + "\n",
	"\n",
	"data: [DONE]\n",
	"\n",
}

func TestOllamaProvider_Relay_Completions(t *testing.T) {
	t.Run("非流式", func(t *testing.T) {
		const reply = `{"id":"cmpl-1","object":"text_completion","model":"m","choices":[{"text":"Paris","index":0,"logprobs":null,"finish_reason":"length"}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`
		var gotMethod, gotPath, gotAccept string
		var gotBody []byte
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
			gotMethod, gotPath, gotAccept = r.Method, r.URL.Path, r.Header.Get("Accept")
			gotBody, _ = io.ReadAll(r.Body)
			io.WriteString(w, reply)
		})
		req := completeReq(t, `{"model":"m", "prompt": "The capital of France is", "max_tokens": 8, "suffix": "!", "echo": true, "logprobs": 1}`)

		got, err := relayAll(context.Background(), p, u, req)

		if err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		if gotMethod != http.MethodPost || gotPath != "/v1/completions" || gotAccept != "application/json" {
			t.Errorf("请求应为 POST /v1/completions（JSON），实际 %s %s（Accept %s）", gotMethod, gotPath, gotAccept)
		}
		// 参数原样带到：值里面的空格照抄
		if want := `{"echo":true,"logprobs":1,"max_tokens":8,"model":"m","prompt":"The capital of France is","suffix":"!"}`; string(gotBody) != want {
			t.Errorf("发给上游的请求体不符合预期:\n实际 %s\n期望 %s", gotBody, want)
		}
		if got != reply {
			t.Errorf("应答应原样交出去，实际 %s", got)
		}
	})

	t.Run("流式", func(t *testing.T) {
		var gotAccept string
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
			gotAccept = r.Header.Get("Accept")
			w.Header().Set("Content-Type", "text/event-stream")
			for _, line := range textLines {
				io.WriteString(w, line)
			}
		})
		emit, chunks := collectChunks()

		err := relayWith(p, context.Background(), u, completeReq(t, `{"model":"m","prompt":"hi","stream":true}`), emit)

		if err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		if gotAccept != "text/event-stream" {
			t.Errorf("流式请求的 Accept 应是 text/event-stream，实际 %s", gotAccept)
		}
		// 每读到一行交一行，先后不变，空行和结束标记也在
		var got []string
		for _, c := range chunks() {
			got = append(got, string(c))
		}
		if strings.Join(got, "|") != strings.Join(textLines, "|") {
			t.Errorf("流应逐行原样交出，实际 %q", got)
		}
	})

	t.Run("流式：没有结束标记就断了", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, textLines[0]+textLines[1])
		})
		emit, chunks := collectChunks()

		err := relayWith(p, context.Background(), u, completeReq(t, `{"model":"m","prompt":"hi","stream":true}`), emit)

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrBadResponse) || !strings.Contains(err.Error(), "断了") || len(chunks()) != 2 {
			t.Errorf("不符合预期: %v（交出了 %d 段）", err, len(chunks()))
		}
	})
}

// responsesReq 解析一个 Responses 请求。出错时让测试停下来。
func responsesReq(t *testing.T, body string) *llm.RelayRequest {
	t.Helper()
	req, err := openai.DecodeRelayRequest([]byte(body), llm.EndpointResponses)
	if err != nil {
		t.Fatalf("DecodeRelayRequest() 报错: %v", err)
	}
	return req
}

// responseLines 是一份 Responses 的流式应答（OpenAI 的写法），每一项是流里的一行：
// 每个事件是 event: 一行、data: 一行、空一行；没有结束标记，以 response.completed 收尾。
var responseLines = []string{
	"event: response.created\n",
	`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp-1","object":"response","status":"in_progress","model":"m","output":[],"error":null}}` + "\n",
	"\n",
	"event: response.output_text.delta\n",
	`data: {"type":"response.output_text.delta","sequence_number":1,"item_id":"msg-1","output_index":0,"content_index":0,"delta":"你好"}` + "\n",
	"\n",
	"event: response.completed\n",
	`data: {"type":"response.completed","sequence_number":2,"response":{"id":"resp-1","object":"response","status":"completed","model":"m","output":[{"id":"msg-1","type":"message","role":"assistant","content":[{"type":"output_text","text":"你好"}]}],"error":null,"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}` + "\n",
	"\n",
}

// relayStreamText 让假上游以事件流应答 text，适配器把它交给 emit。返回错误和交给 emit 的全部内容（拼起来）。
func relayStreamText(t *testing.T, text string) (error, string) {
	t.Helper()
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, text)
	})
	emit, chunks := collectChunks()
	err := relayWith(p, context.Background(), u, responsesReq(t, `{"model":"m","input":"hi","stream":true}`), emit)
	var out strings.Builder
	for _, c := range chunks() {
		out.Write(c)
	}
	return err, out.String()
}

func TestOllamaProvider_Relay_Responses(t *testing.T) {
	t.Run("非流式", func(t *testing.T) {
		const reply = `{"id":"resp-1","object":"response","created_at":1798600000,"status":"completed","model":"m","output":[{"id":"msg-1","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":"你好","annotations":[]}]}],"error":null,"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}`
		var gotMethod, gotPath, gotAccept string
		var gotBody []byte
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
			gotMethod, gotPath, gotAccept = r.Method, r.URL.Path, r.Header.Get("Accept")
			gotBody, _ = io.ReadAll(r.Body)
			io.WriteString(w, reply)
		})
		req := responsesReq(t, `{"model":"m", "input": [{"role": "user", "content": "你好"}], "instructions": "请简短", "max_output_tokens": 32, "reasoning": {"effort": "low"}}`)

		got, err := relayAll(context.Background(), p, u, req)

		if err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		if gotMethod != http.MethodPost || gotPath != "/v1/responses" || gotAccept != "application/json" {
			t.Errorf("请求应为 POST /v1/responses（JSON），实际 %s %s（Accept %s）", gotMethod, gotPath, gotAccept)
		}
		// 参数原样带到：值里面的写法照抄
		want := `{"input":[{"role": "user", "content": "你好"}],"instructions":"请简短","max_output_tokens":32,"model":"m","reasoning":{"effort": "low"}}`
		if string(gotBody) != want {
			t.Errorf("发给上游的请求体不符合预期:\n实际 %s\n期望 %s", gotBody, want)
		}
		if got != reply {
			t.Errorf("应答应原样交出去，实际 %s", got)
		}
	})

	// 状态码是 200、应答体是一个 response 对象，但它的 status 是 failed、带着 error：按上游出错处理
	failed := `{"id":"resp-1","object":"response","status":"failed","model":"m","output":[],"error":{"code":"server_error","message":"模型加载失败"}}`
	t.Run("非流式：失败的 response", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, failed) })

		_, err := relayAll(context.Background(), p, u, responsesReq(t, `{"model":"m","input":"hi"}`))

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || e.Status != 0 || e.UpstreamMessage == "" || !strings.Contains(e.UpstreamMessage, "模型加载失败") {
			t.Errorf("不符合预期: %#v", err)
		}
	})

	t.Run("流式：逐行原样交出", func(t *testing.T) {
		var gotAccept string
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
			gotAccept = r.Header.Get("Accept")
			w.Header().Set("Content-Type", "text/event-stream")
			for _, line := range responseLines {
				io.WriteString(w, line)
			}
		})
		emit, chunks := collectChunks()

		err := relayWith(p, context.Background(), u, responsesReq(t, `{"model":"m","input":"hi","stream":true}`), emit)

		if err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		if gotAccept != "text/event-stream" {
			t.Errorf("流式请求的 Accept 应是 text/event-stream，实际 %s", gotAccept)
		}
		// 内容逐字节相同：event: 行和它的数据行是攒在一起交的，空行自己交
		var got strings.Builder
		for _, c := range chunks() {
			got.Write(c)
		}
		if got.String() != strings.Join(responseLines, "") {
			t.Errorf("流应原样交出，实际 %q", got.String())
		}
		if len(chunks()) != 6 {
			t.Errorf("三个事件（各两行）加三个空行应交 6 次，实际 %d 次", len(chunks()))
		}
	})

	t.Run("流式：response.incomplete 也是收尾", func(t *testing.T) {
		lines := append([]string{}, responseLines[:6]...)
		lines = append(lines, strings.Replace(responseLines[6], "response.completed", "response.incomplete", 1),
			strings.Replace(responseLines[7], "response.completed", "response.incomplete", 1), responseLines[8])
		err, got := relayStreamText(t, strings.Join(lines, ""))

		if err != nil || got != strings.Join(lines, "") {
			t.Errorf("以 response.incomplete 收尾应算完整，实际 err=%v，交出 %q", err, got)
		}
	})

	// 上游在流里报错：一个 error 事件，或者一个失败的收尾事件。
	// 第一个事件就是错误时还什么都没交出去；输出过内容之后，报错的那个事件（连同它的 event: 行）不交出去，之前交出去的收不回来。
	created := responseLines[0] + responseLines[1]
	streamErrors := []struct {
		name    string
		text    string // 第一个事件之后的内容
		inText  string
		emitted string // 应当交出去的全部内容
	}{
		{"失败事件：第一个事件就是它", "", "模型加载失败", ""},
		{"失败事件：输出过内容之后", strings.Join(responseLines[2:6], ""), "context canceled", created + strings.Join(responseLines[2:6], "")},
		{"错误事件：说明在顶层", created, "The server had an error", created + created},
		{"错误事件：说明在 error 里面", created, "慢一点", created + created},
		{"对话那一种写法的错误", created, "模型加载失败", created + created},
	}
	firstFailed := "event: response.failed\ndata: {\"type\":\"response.failed\",\"sequence_number\":0,\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"模型加载失败\"}}}\n\n"
	failedEvent := "event: response.failed\ndata: {\"type\":\"response.failed\",\"sequence_number\":9,\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"context canceled\"}}}\n\n"
	flatError := "event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"The server had an error\",\"param\":null,\"sequence_number\":3}\n\n"
	nestedError := "event: error\ndata: {\"type\":\"error\",\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"慢一点\"},\"sequence_number\":3}\n\n"
	chatError := "data: {\"error\":{\"message\":\"模型加载失败\",\"type\":\"api_error\"}}\n\n"
	replies := map[string]string{
		"失败事件：第一个事件就是它":     firstFailed,
		"失败事件：输出过内容之后":      failedEvent,
		"错误事件：说明在顶层":        flatError,
		"错误事件：说明在 error 里面": nestedError,
		"对话那一种写法的错误":        chatError,
	}
	for _, tt := range streamErrors {
		t.Run("流式："+tt.name, func(t *testing.T) {
			err, got := relayStreamText(t, tt.emitted+replies[tt.name])

			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || !strings.Contains(e.UpstreamMessage, tt.inText) {
				t.Errorf("应按上游出错处理并带上上游的说明，实际 %#v", err)
			}
			// 报错的那一个事件不交出去
			if got != tt.emitted {
				t.Errorf("交出去的内容不符合预期:\n实际 %q\n期望 %q", got, tt.emitted)
			}
		})
	}

	t.Run("流式：报错的事件里没写原因", func(t *testing.T) {
		for _, reply := range []string{
			"event: error\ndata: {\"type\":\"error\",\"sequence_number\":3}\n\n",
			"event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\"}}\n\n",
		} {
			err, got := relayStreamText(t, strings.Join(responseLines, "")+reply)

			var e *Error
			// 流已经收尾过了，之后再来的错误事件照样按上游出错处理
			if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || !strings.Contains(err.Error(), "上游没有说明原因") {
				t.Errorf("应按上游出错处理、说明上游没给原因，实际 %#v", err)
			}
			if got != strings.Join(responseLines, "") {
				t.Errorf("之前的内容应原样交出，实际 %q", got)
			}
		}
	})

	t.Run("流式：没有收尾就断了", func(t *testing.T) {
		err, got := relayStreamText(t, strings.Join(responseLines[:6], ""))

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrBadResponse) || !strings.Contains(err.Error(), "没有收尾事件") || got != strings.Join(responseLines[:6], "") {
			t.Errorf("不符合预期: %v（交出了 %q）", err, got)
		}
	})

	t.Run("流式：读到一个事件的开头就断了", func(t *testing.T) {
		err, got := relayStreamText(t, strings.Join(responseLines[:7], ""))

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrBadResponse) || got != strings.Join(responseLines[:7], "") {
			t.Errorf("不符合预期: %v（交出了 %q）", err, got)
		}
	})

	t.Run("流式：收尾之后断开", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, strings.Join(responseLines, ""))
			// 收尾已经交出去了，之后把连接掐断
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		})
		emit, chunks := collectChunks()

		err := relayWith(p, context.Background(), u, responsesReq(t, `{"model":"m","input":"hi","stream":true}`), emit)

		var got strings.Builder
		for _, c := range chunks() {
			got.Write(c)
		}
		if err != nil || got.String() != strings.Join(responseLines, "") {
			t.Errorf("收尾之后断开应算成功，实际 err=%v，交出 %q", err, got.String())
		}
	})

	t.Run("流式：第一行不是事件流", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "<html>登录页</html>\n") })
		emit, chunks := collectChunks()

		err := relayWith(p, context.Background(), u, responsesReq(t, `{"model":"m","input":"hi","stream":true}`), emit)

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrBadResponse) || len(chunks()) != 0 {
			t.Errorf("不符合预期: %#v", err)
		}
	})
}

func TestOllamaProvider_Relay_Errors(t *testing.T) {
	t.Run("上游报错", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotImplemented)
			io.WriteString(w, `{"error":{"message":"This server does not support embeddings","type":"api_error"}}`)
		})

		_, err := relayAll(context.Background(), p, u, embedReq(t, `{"model":"m","input":"你好"}`))

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || e.Status != 501 || e.UpstreamMessage != "This server does not support embeddings" {
			t.Errorf("不符合预期: %#v", err)
		}
	})
	t.Run("应答不是 JSON", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `nope`) })

		_, err := relayAll(context.Background(), p, u, embedReq(t, `{"model":"m","input":"你好"}`))

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrBadResponse) || !strings.Contains(err.Error(), "向量响应不是一个 JSON 对象") {
			t.Errorf("不符合预期: %#v", err)
		}
	})
	t.Run("状态码是 200，应答里是一条错误", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"error":{"message":"dimensions 2000 exceeds embedding length 1024","type":"api_error"}}`)
		})

		_, err := relayAll(context.Background(), p, u, embedReq(t, `{"model":"m","input":"你好"}`))

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || e.UpstreamMessage != "dimensions 2000 exceeds embedding length 1024" {
			t.Errorf("不符合预期: %#v", err)
		}
	})
	t.Run("连不上", func(t *testing.T) {
		closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		closed.Close()

		_, err := relayAll(context.Background(), &ollamaProvider{client: &http.Client{}, chatClient: &http.Client{}},
			Upstream{ID: "x", Type: TypeOllama, BaseURL: closed.URL}, embedReq(t, `{"model":"m","input":"你好"}`))

		if !errors.Is(err, ErrUnreachable) {
			t.Errorf("连不上上游应返回 ErrUnreachable，实际: %v", err)
		}
	})
	t.Run("没有登记的接口", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) { t.Error("请求不应发出去") })

		_, err := relayAll(context.Background(), p, u, &llm.RelayRequest{Endpoint: llm.Endpoint("nope"), Model: "m"})

		// 没有登记的接口按「上游不支持」分类，说明里带着是哪个接口
		if !errors.Is(err, ErrUnsupported) || !strings.Contains(err.Error(), "nope") {
			t.Errorf("没有登记的接口应在发出去之前报「上游不支持」，实际: %v", err)
		}
	})
}

// messageReq 解析一个 Anthropic 写法的对话请求。出错时让测试停下来。
func messageReq(t *testing.T, body string) *llm.RelayRequest {
	t.Helper()
	req, err := anthropic.DecodeRequest([]byte(body))
	if err != nil {
		t.Fatalf("anthropic.DecodeRequest() 报错: %v", err)
	}
	return req
}

// anthropicLines 是一份 Anthropic 写法的流式应答，每一项是流里的一行：每个事件是 event: 一行、data: 一行、空一行，
// 以 message_stop 收尾，没有结束标记。
var anthropicLines = []string{
	"event: message_start\n",
	`data: {"type":"message_start","message":{"id":"msg-1","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":3,"output_tokens":0}}}` + "\n",
	"\n",
	"event: content_block_delta\n",
	`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"你好"}}` + "\n",
	"\n",
	"event: message_stop\n",
	`data: {"type":"message_stop"}` + "\n",
	"\n",
}

// relayMessageStream 让假上游以事件流应答 text，适配器把它交给 emit。返回错误和交给 emit 的全部内容（拼起来）。
func relayMessageStream(t *testing.T, text string) (error, string) {
	t.Helper()
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, text)
	})
	emit, chunks := collectChunks()
	err := relayWith(p, context.Background(), u, messageReq(t, `{"model":"m","max_tokens":32,"messages":[{"role":"user","content":"hi"}],"stream":true}`), emit)
	var out strings.Builder
	for _, c := range chunks() {
		out.Write(c)
	}
	return err, out.String()
}

func TestOllamaProvider_Relay_Messages(t *testing.T) {
	t.Run("非流式", func(t *testing.T) {
		const reply = `{"id":"msg-1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"你好"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":2}}`
		var gotMethod, gotPath, gotAccept string
		var gotBody []byte
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
			gotMethod, gotPath, gotAccept = r.Method, r.URL.Path, r.Header.Get("Accept")
			gotBody, _ = io.ReadAll(r.Body)
			io.WriteString(w, reply)
		})
		req := messageReq(t, `{"model":"m", "max_tokens": 32, "messages": [{"role": "user", "content": "你好"}], "system": "请简短", "tools": [{"name": "f"}], "thinking": {"type": "enabled"}}`)

		got, err := relayAll(context.Background(), p, u, req)

		if err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		if gotMethod != http.MethodPost || gotPath != "/v1/messages" || gotAccept != "application/json" {
			t.Errorf("请求应为 POST /v1/messages（JSON），实际 %s %s（Accept %s）", gotMethod, gotPath, gotAccept)
		}
		want := `{"max_tokens":32,"messages":[{"role": "user", "content": "你好"}],"model":"m","system":"请简短","thinking":{"type": "enabled"},"tools":[{"name": "f"}]}`
		if string(gotBody) != want {
			t.Errorf("发给上游的请求体不符合预期:\n实际 %s\n期望 %s", gotBody, want)
		}
		if got != reply {
			t.Errorf("应答应原样交出去，实际 %s", got)
		}
	})

	// 状态码是 200、应答体却是一条 Anthropic 格式的错误：按上游出错处理
	t.Run("非流式：应答体是一条错误", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"type":"error","error":{"type":"api_error","message":"模型加载失败"}}`)
		})

		_, err := relayAll(context.Background(), p, u, messageReq(t, `{"model":"m","max_tokens":32,"messages":[]}`))

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || e.Status != 0 || e.UpstreamMessage != "模型加载失败" {
			t.Errorf("不符合预期: %#v", err)
		}
	})

	t.Run("流式：逐行原样交出", func(t *testing.T) {
		var gotAccept string
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
			gotAccept = r.Header.Get("Accept")
			w.Header().Set("Content-Type", "text/event-stream")
			for _, line := range anthropicLines {
				io.WriteString(w, line)
			}
		})
		emit, chunks := collectChunks()

		err := relayWith(p, context.Background(), u, messageReq(t, `{"model":"m","max_tokens":32,"messages":[],"stream":true}`), emit)

		if err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		if gotAccept != "text/event-stream" {
			t.Errorf("流式请求的 Accept 应是 text/event-stream，实际 %s", gotAccept)
		}
		var got strings.Builder
		for _, c := range chunks() {
			got.Write(c)
		}
		// 内容逐字节相同：event: 行和它的数据行是攒在一起交的，空行自己交（三个事件加三个空行，6 次）
		if got.String() != strings.Join(anthropicLines, "") || len(chunks()) != 6 {
			t.Errorf("流应原样交出，实际 %q（交了 %d 次）", got.String(), len(chunks()))
		}
	})

	// 上游在流里报错：一个 error 事件。第一个事件就是它时还什么都没交出去；输出过内容之后，报错的那个事件不交出去。
	start := anthropicLines[0] + anthropicLines[1]
	for _, tt := range []struct {
		name    string
		text    string // 流的全部内容
		inText  string
		emitted string // 应当交出去的全部内容
	}{
		{"第一个事件就是错误", "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"慢一点\"}}\n\n", "慢一点", ""},
		{"输出过内容之后", start + "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"context canceled\"}}\n\n", "context canceled", start},
		{"错误事件里没写原因", start + "event: error\ndata: {\"type\":\"error\"}\n\n", "上游没有说明原因", start},
		{"对话那一种写法的错误", start + "data: {\"error\":{\"message\":\"模型加载失败\"}}\n\n", "模型加载失败", start},
	} {
		t.Run("流式："+tt.name, func(t *testing.T) {
			err, got := relayMessageStream(t, tt.text)

			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || !strings.Contains(e.UpstreamMessage, tt.inText) {
				t.Errorf("应按上游出错处理并带上上游的说明，实际 %#v", err)
			}
			if got != tt.emitted {
				t.Errorf("交出去的内容不符合预期:\n实际 %q\n期望 %q", got, tt.emitted)
			}
		})
	}

	t.Run("流式：没有 message_stop 就断了", func(t *testing.T) {
		err, got := relayMessageStream(t, strings.Join(anthropicLines[:6], ""))

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrBadResponse) || !strings.Contains(err.Error(), "没有 message_stop") || got != strings.Join(anthropicLines[:6], "") {
			t.Errorf("不符合预期: %v（交出了 %q）", err, got)
		}
	})

	t.Run("流式：第一行不是事件流", func(t *testing.T) {
		for name, reply := range map[string]string{
			"网页":       "<!DOCTYPE html>\n<html>登录页</html>\n",
			"普通的 JSON": `{"error":{"type":"not_found_error","message":"model 'm' not found"}}` + "\n",
		} {
			err, got := relayMessageStream(t, reply)
			var e *Error
			if name == "网页" {
				if !errors.As(err, &e) || !errors.Is(err, ErrBadResponse) || got != "" {
					t.Errorf("%s：应按应答格式不对处理、什么都不交出去，实际 %#v（交出 %q）", name, err, got)
				}
			} else if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || !strings.Contains(e.UpstreamMessage, "not found") || got != "" {
				t.Errorf("%s：应按上游出错处理、什么都不交出去，实际 %#v（交出 %q）", name, err, got)
			}
		}
	})
}

func TestChatProviderFor(t *testing.T) {
	if _, ok := ChatProviderFor(Upstream{Type: TypeOllama}); !ok {
		t.Error("ollama 类型应支持对话")
	}
	if _, ok := ChatProviderFor(Upstream{Type: "nope"}); ok {
		t.Error("没有登记的类型不应返回对话适配器")
	}
}

// Ollama 没有重排接口：不发请求，返回的错误按「上游不支持」分类，说明里带着是哪个接口。
func TestOllamaProvider_Relay_RerankIsUnsupported(t *testing.T) {
	calls := new(atomic.Int32)
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "不应收到请求", http.StatusInternalServerError)
	})

	_, err := relayAll(context.Background(), p, u, &llm.RelayRequest{Endpoint: llm.EndpointRerank, Model: "m"})

	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("应返回 ErrUnsupported，实际 %v", err)
	}
	var e *Error
	if !errors.As(err, &e) || e.Message != "不支持重排接口" || e.Kind != ErrUnsupported {
		t.Errorf("错误不符合预期: %+v", e)
	}
	if calls.Load() != 0 {
		t.Errorf("Ollama 没有这个接口，不应发请求，实际收到 %d 个", calls.Load())
	}
}

// Ollama 有哪些原样转发的接口：向量、文本补全、Responses 有，重排没有。
func TestOllamaProvider_Supports(t *testing.T) {
	p := &ollamaProvider{}
	for endpoint, want := range map[llm.Endpoint]bool{
		llm.EndpointEmbeddings:  true,
		llm.EndpointCompletions: true,
		llm.EndpointResponses:   true,
		llm.EndpointRerank:      false,
		llm.Endpoint("nope"):    false,
	} {
		if got := p.Supports(endpoint); got != want {
			t.Errorf("Supports(%q) = %v，期望 %v", endpoint, got, want)
		}
	}
}

func TestRelayProviderFor(t *testing.T) {
	if _, ok := RelayProviderFor(Upstream{Type: TypeOllama}); !ok {
		t.Error("ollama 类型应支持原样转发（向量）")
	}
	if _, ok := RelayProviderFor(Upstream{Type: "nope"}); ok {
		t.Error("没有登记的类型不应返回原样转发的适配器")
	}
}

// compact 只去掉 JSON 里无关紧要的空白，字段的先后不动。
func compact(t *testing.T, raw []byte) string {
	t.Helper()
	var out bytes.Buffer
	if err := json.Compact(&out, raw); err != nil {
		t.Fatalf("不是合法 JSON: %v（%s）", err, raw)
	}
	return out.String()
}
