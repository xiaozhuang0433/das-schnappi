package upstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/ollama"
)

// ---- Ollama 自己写法的接口：对话、生成、向量、模型详情（/api/…） ----

// ollamaReq 解析一个 Ollama 写法的请求。出错时让测试停下来。
func ollamaReq(t *testing.T, endpoint llm.Endpoint, body string) *llm.RelayRequest {
	t.Helper()
	req, err := ollama.DecodeRequest([]byte(body), endpoint)
	if err != nil {
		t.Fatalf("ollama.DecodeRequest() 报错: %v", err)
	}
	return req
}

// chatLines 是一份 /api/chat 的流式应答（照 Ollama 0.40.23 的实测），每一项是流里的一行：
// 一行一个 JSON 对象，前面没有 data:，以 done 为 true 的一行收尾，没有别的结束标记。
var chatLines = []string{
	`{"model":"qwen3.5:9b","created_at":"2026-12-26T06:51:55.361030647Z","message":{"role":"assistant","content":"你"},"done":false}` + "\n",
	`{"model":"qwen3.5:9b","created_at":"2026-12-26T06:51:55.461030647Z","message":{"role":"assistant","content":"好"},"done":false}` + "\n",
	`{"model":"qwen3.5:9b","created_at":"2026-12-26T06:51:55.561030647Z","message":{"role":"assistant","content":""},"done_reason":"stop","done":true,` +
		`"total_duration":201000000,"load_duration":1000000,"prompt_eval_count":22,"prompt_eval_duration":298729000,"eval_count":2,"eval_duration":28160000}` + "\n",
}

// loadReply 是只把模型加载起来的对话请求的应答：一个 JSON 对象，不是流（Content-Type 是 application/json）。
const loadReply = `{"model":"qwen3.5:9b","created_at":"2026-12-26T06:51:56.165617445Z","message":{"role":"assistant","content":""},"done_reason":"load","done":true}`

// nativeRelay 让假上游用 contentType 应答 text，适配器把请求 req 发过去。返回错误、交出去的全部内容、
// 交了几次、说明的应答类型，和说明类型时已经交过几段（应为 0）。
func nativeRelay(t *testing.T, endpoint llm.Endpoint, body, contentType, text string) (error, string, int, string, int) {
	t.Helper()
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		io.WriteString(w, text)
	})
	sink, out := typedSink()
	err := p.Relay(context.Background(), u, ollamaReq(t, endpoint, body), sink)
	got, count, typ, typed := out()
	return err, got, count, typ, typed
}

// TestOllamaProvider_Supports_Ollama：Ollama 自己写法的四个接口，Ollama 类型的上游都有。
func TestOllamaProvider_Supports_Ollama(t *testing.T) {
	p := &ollamaProvider{}
	for endpoint, want := range map[llm.Endpoint]bool{
		llm.EndpointOllamaChat: true, llm.EndpointOllamaGenerate: true, llm.EndpointOllamaEmbed: true, llm.EndpointOllamaShow: true,
	} {
		if got := p.Supports(endpoint); got != want {
			t.Errorf("Supports(%s) = %v，期望 %v", endpoint, got, want)
		}
	}
}

func TestOllamaProvider_Relay_OllamaChat(t *testing.T) {
	const messages = `[{"role":"user","content":"你好","images":["iVBORw0KGgo="]},` +
		`{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"city": "巴黎"}}}]}]`

	t.Run("非流式", func(t *testing.T) {
		const reply = `{"model":"qwen3.5:9b","created_at":"2026-12-26T06:51:55.361030647Z","message":{"role":"assistant","content":"你好！"},"done_reason":"stop","done":true,"total_duration":1}`
		var gotMethod, gotPath, gotAccept, gotType string
		var gotBody []byte
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
			gotMethod, gotPath, gotAccept, gotType = r.Method, r.URL.Path, r.Header.Get("Accept"), r.Header.Get("Content-Type")
			gotBody, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			io.WriteString(w, reply)
		})
		req := ollamaReq(t, llm.EndpointOllamaChat, `{"model":"alias","stream":false,"messages":`+messages+`,"options":{"temperature": 0.3},"think":false,"keep_alive":"10m"}`)
		// 网关按去处把模型名换成上游那边的（调用方请求的是 alias，路由指向 qwen3.5:9b）：适配器拿到的 req.Model 就是后者
		req.Model = "qwen3.5:9b"

		got, err := relayAll(context.Background(), p, u, req)

		if err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		if gotMethod != http.MethodPost || gotPath != "/api/chat" || gotAccept != "application/json" || gotType != "application/json" {
			t.Errorf("请求应为 POST /api/chat（JSON），实际 %s %s（Accept %s，Content-Type %s）", gotMethod, gotPath, gotAccept, gotType)
		}
		// 只换 model，其余的原样带上（值里面的写法也照抄）
		want := `{"keep_alive":"10m","messages":` + messages + `,"model":"qwen3.5:9b","options":{"temperature": 0.3},"stream":false,"think":false}`
		if string(gotBody) != want {
			t.Errorf("发给上游的请求体不符合预期:\n实际 %s\n期望 %s", gotBody, want)
		}
		if got != reply {
			t.Errorf("应答应原样交出去，实际 %s", got)
		}
	})

	t.Run("流式：逐行原样交出，类型照上游的写", func(t *testing.T) {
		var gotAccept string
		var gotBody []byte
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
			gotAccept = r.Header.Get("Accept")
			gotBody, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/x-ndjson")
			for _, line := range chatLines {
				io.WriteString(w, line)
				w.(http.Flusher).Flush()
			}
		})
		// 没写 stream：Ollama 的对话默认是流式的
		req := ollamaReq(t, llm.EndpointOllamaChat, `{"model":"qwen3.5:9b","messages":[{"role":"user","content":"你好"}]}`)
		sink, out := typedSink()

		if err := p.Relay(context.Background(), u, req, sink); err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		got, count, typ, typed := out()
		if !req.Stream {
			t.Error("没写 stream 的对话请求应算是流式的")
		}
		if gotAccept != "application/x-ndjson" {
			t.Errorf("流式请求的 Accept 应是 application/x-ndjson，实际 %s", gotAccept)
		}
		if want := `{"messages":[{"role":"user","content":"你好"}],"model":"qwen3.5:9b","stream":true}`; string(gotBody) != want {
			t.Errorf("发给上游的请求体不符合预期:\n实际 %s\n期望 %s", gotBody, want)
		}
		if got != strings.Join(chatLines, "") || count != len(chatLines) {
			t.Errorf("流应一行一行原样交出，实际 %q（交了 %d 次）", got, count)
		}
		if typ != "application/x-ndjson" || typed != 0 {
			t.Errorf("应在交出第一段之前说明应答的类型是上游写的那个，实际类型 %q、说明时已交 %d 段", typ, typed)
		}
	})

	// 不带消息的对话请求只把模型加载起来：Ollama 回的是一个 JSON 对象（不是流），带着 done: true，也照常交出去
	t.Run("流式：应答是一个 JSON 对象", func(t *testing.T) {
		err, got, count, typ, typed := nativeRelay(t, llm.EndpointOllamaChat, `{"model":"qwen3.5:9b","messages":[]}`,
			"application/json; charset=utf-8", loadReply)

		if err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		if got != loadReply || count != 1 {
			t.Errorf("应答应原样交出去（交一次），实际 %q（交了 %d 次）", got, count)
		}
		if typ != "application/json; charset=utf-8" || typed != 0 {
			t.Errorf("应答的类型应照上游的写，实际 %q（说明时已交 %d 段）", typ, typed)
		}
	})

	t.Run("模型不存在", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":"model 'no-such-model' not found"}`)
		})

		_, err := relayAll(context.Background(), p, u, ollamaReq(t, llm.EndpointOllamaChat, `{"model":"no-such-model","messages":[]}`))

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || e.Status != http.StatusNotFound || e.UpstreamMessage != "model 'no-such-model' not found" {
			t.Errorf("不符合预期: %#v", err)
		}
	})
}

// TestOllamaProvider_Relay_OllamaStreamErrors：上游在 Ollama 写法的流里报错、应答的格式不对时的处理。
func TestOllamaProvider_Relay_OllamaStreamErrors(t *testing.T) {
	content := strings.Join(chatLines[:2], "")
	for _, tt := range []struct {
		name    string
		text    string // 流的全部内容
		kind    error  // 应归到哪一类错
		inText  string // 说明里应带着的
		emitted string // 应当交出去的全部内容
	}{
		{"第一行就是错误", `{"error":"model runner has unexpectedly stopped"}` + "\n", ErrUpstream, "model runner has unexpectedly stopped", ""},
		{"错误是对象", `{"error":{"message":"模型加载失败"}}` + "\n", ErrUpstream, "模型加载失败", ""},
		{"输出过内容之后出错", content + `{"error":"context canceled"}` + "\n", ErrUpstream, "context canceled", content},
		{"没有 done 就断了", content, ErrBadResponse, "没有 done 为 true", content},
		{"一行不是 JSON 对象", content + "all go well\n", ErrBadResponse, "一行一个 JSON 对象", content},
		{"一个网页", "<!DOCTYPE html>\n<html>登录页</html>\n", ErrBadResponse, "一行一个 JSON 对象", ""},
		{"一条 JSON 数组", `[{"done":true}]` + "\n", ErrBadResponse, "一行一个 JSON 对象", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err, got, _, _, _ := nativeRelay(t, llm.EndpointOllamaChat, `{"model":"qwen3.5:9b","messages":[{"role":"user","content":"你好"}]}`, "application/x-ndjson", tt.text)

			if !errors.Is(err, tt.kind) || !strings.Contains(err.Error(), tt.inText) {
				t.Errorf("不符合预期（应带着 %q）: %v", tt.inText, err)
			}
			if got != tt.emitted {
				t.Errorf("交出去的内容不符合预期:\n实际 %q\n期望 %q", got, tt.emitted)
			}
		})
	}

	// done 之后断了不影响结果：收尾已经交出去了；done 之后的行照旧交出去
	t.Run("done 之后还有内容、然后断了", func(t *testing.T) {
		text := strings.Join(chatLines, "") + `{"extra":true}` + "\n"
		err, got, _, _, _ := nativeRelay(t, llm.EndpointOllamaChat, `{"model":"qwen3.5:9b","messages":[]}`, "application/x-ndjson", text)
		if err != nil || got != text {
			t.Errorf("不符合预期: %v（交出了 %q）", err, got)
		}
	})

	// 空行原样交出去，不算错
	t.Run("空行", func(t *testing.T) {
		text := "\n" + chatLines[0] + "\r\n" + strings.Join(chatLines[1:], "")
		err, got, _, _, _ := nativeRelay(t, llm.EndpointOllamaChat, `{"model":"qwen3.5:9b","messages":[]}`, "application/x-ndjson", text)
		if err != nil || got != text {
			t.Errorf("不符合预期: %v（交出了 %q）", err, got)
		}
	})

	// 调用方断开了：适配器立即停下，把这个错误原样返回
	t.Run("调用方断开", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/x-ndjson")
			for _, line := range chatLines {
				io.WriteString(w, line)
			}
		})
		calls := 0
		gone := errors.New("调用方断开了")
		err := p.Relay(context.Background(), u, ollamaReq(t, llm.EndpointOllamaChat, `{"model":"qwen3.5:9b","messages":[]}`), Sink{
			Chunk: func([]byte) error {
				calls++
				return gone
			},
		})
		if !errors.Is(err, gone) || calls != 1 {
			t.Errorf("应原样返回调用方的错误、只交一次，实际 %v（交了 %d 次）", err, calls)
		}
	})
}

func TestOllamaProvider_Relay_OllamaGenerate(t *testing.T) {
	// 照 Ollama 的写法：每行带 response，最后一行带 context 和统计
	lines := []string{
		`{"model":"qwen3.5:9b","created_at":"2026-12-26T06:51:55Z","response":"你","done":false}` + "\n",
		`{"model":"qwen3.5:9b","created_at":"2026-12-26T06:51:55Z","response":"好","done":false}` + "\n",
		`{"model":"qwen3.5:9b","created_at":"2026-12-26T06:51:55Z","response":"","done":true,"done_reason":"stop","context":[1,2,3],"total_duration":1,"load_duration":1,"prompt_eval_count":8,"eval_count":2}` + "\n",
	}
	var gotPath, gotAccept string
	var gotBody []byte
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAccept = r.URL.Path, r.Header.Get("Accept")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/x-ndjson")
		for _, line := range lines {
			io.WriteString(w, line)
		}
	})
	sink, out := typedSink()

	if err := p.Relay(context.Background(), u, ollamaReq(t, llm.EndpointOllamaGenerate, `{"model":"alias","prompt":"你好","options":{"num_predict": 8}}`), sink); err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}

	got, count, typ, typed := out()
	if gotPath != "/api/generate" || gotAccept != "application/x-ndjson" {
		t.Errorf("请求应为 /api/generate（Accept application/x-ndjson），实际 %s（Accept %s）", gotPath, gotAccept)
	}
	if want := `{"model":"alias","options":{"num_predict": 8},"prompt":"你好","stream":true}`; string(gotBody) != want {
		t.Errorf("发给上游的请求体不符合预期:\n实际 %s\n期望 %s", gotBody, want)
	}
	if got != strings.Join(lines, "") || count != len(lines) || typ != "application/x-ndjson" || typed != 0 {
		t.Errorf("流应一行一行原样交出、类型照上游的写，实际 %q（交了 %d 次，类型 %q，说明时已交 %d 段）", got, count, typ, typed)
	}

	// 非流式：一个 JSON 对象（最后一行那样的），整份交一次
	err, got, count, typ, _ := nativeRelay(t, llm.EndpointOllamaGenerate, `{"model":"alias","prompt":"你好","stream":false}`,
		"application/json; charset=utf-8", lines[2])
	// 非流式的应答去掉两头的空白（末尾的换行）再交出去
	if want := strings.TrimSuffix(lines[2], "\n"); err != nil || got != want || count != 1 || typ != "" {
		t.Errorf("非流式应整份交一次、不说明类型，实际 %v（交了 %q %d 次，类型 %q）", err, got, count, typ)
	}
}

func TestOllamaProvider_Relay_OllamaEmbed(t *testing.T) {
	const reply = `{"model":"bge-m3:latest","embeddings":[[0.1,0.2],[0.3,0.4]],"total_duration":1,"load_duration":1,"prompt_eval_count":8}`
	var gotMethod, gotPath, gotAccept, gotType string
	var gotBody []byte
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotAccept, gotType = r.Method, r.URL.Path, r.Header.Get("Accept"), r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		io.WriteString(w, reply)
	})
	// 向量不是流式的：请求里带了 stream 也原样带给上游，网关不看它
	req := ollamaReq(t, llm.EndpointOllamaEmbed, `{"model":"alias","input":["你好","世界"],"dimensions":512,"stream":"true"}`)
	sink, out := typedSink()

	if err := p.Relay(context.Background(), u, req, sink); err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}

	got, count, typ, _ := out()
	if req.Stream {
		t.Error("向量应是非流式的")
	}
	if gotMethod != http.MethodPost || gotPath != "/api/embed" || gotAccept != "application/json" || gotType != "application/json" {
		t.Errorf("请求应为 POST /api/embed（JSON），实际 %s %s（Accept %s，Content-Type %s）", gotMethod, gotPath, gotAccept, gotType)
	}
	if want := `{"dimensions":512,"input":["你好","世界"],"model":"alias","stream":"true"}`; string(gotBody) != want {
		t.Errorf("发给上游的请求体不符合预期:\n实际 %s\n期望 %s", gotBody, want)
	}
	if got != reply || count != 1 {
		t.Errorf("应答应原样交出去（交一次），实际 %s（交了 %d 次）", got, count)
	}
	if typ != "" {
		t.Errorf("应答是 JSON 对象的接口不用说明类型，实际 %q", typ)
	}

	// 上游返回了 400
	p, u = newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":"invalid input type"}`)
	})
	_, err := relayAll(context.Background(), p, u, ollamaReq(t, llm.EndpointOllamaEmbed, `{"model":"m","input":7}`))
	var e *Error
	if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || e.Status != http.StatusBadRequest || e.UpstreamMessage != "invalid input type" {
		t.Errorf("不符合预期: %#v", err)
	}
}

func TestOllamaProvider_Relay_OllamaShow(t *testing.T) {
	const reply = `{"modelfile":"# Modelfile generated by \"ollama show\"\nFROM /root/.ollama/models/blobs/sha256-abc","parameters":"stop token","template":"{{ .Prompt }}","details":{"format":"gguf","family":"qwen3","families":["qwen3"],"parameter_size":"9B","quantization_level":"Q4_K_M"},"model_info":{"general.architecture":"qwen3"},"capabilities":["completion","tools","thinking"],"modified_at":"2026-12-25T06:31:09.537494334Z","serving_context_length":262144}`
	var gotPath string
	var gotBody []byte
	p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		io.WriteString(w, reply)
	})
	// 旧客户端只写 name：网关按它选去处，发给上游时写进 model（Ollama 先看 model），name 原样留着
	req := ollamaReq(t, llm.EndpointOllamaShow, `{"name":"alias","verbose":true}`)
	req.Model = "qwen3.5:9b"

	got, err := relayAll(context.Background(), p, u, req)

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if req.Stream {
		t.Error("模型详情应是非流式的")
	}
	if gotPath != "/api/show" {
		t.Errorf("请求应为 /api/show，实际 %s", gotPath)
	}
	if want := `{"model":"qwen3.5:9b","name":"alias","verbose":true}`; string(gotBody) != want {
		t.Errorf("发给上游的请求体不符合预期:\n实际 %s\n期望 %s", gotBody, want)
	}
	if got != reply {
		t.Errorf("应答应原样交出去，实际 %s", got)
	}

	// 状态码 200、应答体是一条错误
	p, u = newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"error":"model 'm' not found"}`)
	})
	_, err = relayAll(context.Background(), p, u, ollamaReq(t, llm.EndpointOllamaShow, `{"model":"m"}`))
	var e *Error
	if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || e.Status != 0 || e.UpstreamMessage != "model 'm' not found" {
		t.Errorf("不符合预期: %#v", err)
	}
}
