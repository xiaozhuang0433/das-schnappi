package ollama

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

func TestDecodeRequest(t *testing.T) {
	// 只看 model 和 stream；messages、images、tools、options、think、keep_alive 这些和网关不认识的参数原样留着
	body := `{"model":"qwen3.5:9b","messages":[{"role":"user","content":"你好","images":["iVBORw0KGgo="]},` +
		`{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"city": "巴黎"}}}]}],` +
		`"tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}],` +
		`"options":{"temperature": 0.3},"think":false,"keep_alive":"10m","stream":true,"some_future_param":{"x": [1, 2]}}`
	req, err := DecodeRequest([]byte(body), llm.EndpointOllamaChat)
	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if req.Endpoint != llm.EndpointOllamaChat || req.Model != "qwen3.5:9b" || !req.Stream || req.Upload != nil {
		t.Errorf("解析结果不符合预期: %+v", req)
	}
	for name, want := range map[string]string{
		"messages":          `[{"role":"user","content":"你好","images":["iVBORw0KGgo="]},{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"city": "巴黎"}}}]}]`,
		"tools":             `[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}]`,
		"options":           `{"temperature": 0.3}`,
		"think":             `false`,
		"keep_alive":        `"10m"`,
		"some_future_param": `{"x": [1, 2]}`,
	} {
		if got := string(req.Fields[name]); got != want {
			t.Errorf("字段 %s 应原样留着\n实际 %s\n期望 %s", name, got, want)
		}
	}
	if len(req.Fields) != 8 {
		t.Errorf("字段数应符合预期，实际 %d", len(req.Fields))
	}
	if _, ok := req.Fields["tool_choice"]; ok {
		t.Error("请求里没有的字段不应凭空出现")
	}

	// 没写 stream 就是流式：Ollama 的对话和生成默认是流式的，和 OpenAI 的那几个接口相反
	for _, endpoint := range []llm.Endpoint{llm.EndpointOllamaChat, llm.EndpointOllamaGenerate} {
		for _, stream := range []string{``, `,"stream":true`, `,"stream":null`} {
			req, err := DecodeRequest([]byte(`{"model":"m","prompt":"你好"`+stream+`}`), endpoint)
			if err != nil || !req.Stream {
				t.Errorf("%s：没写 stream 应是流式（%s），实际 %+v, %v", endpoint, stream, req, err)
			}
		}
		req, err := DecodeRequest([]byte(`{"model":"m","stream":false}`), endpoint)
		if err != nil || req.Stream {
			t.Errorf("%s：写了 stream: false 应是非流式，实际 %+v, %v", endpoint, req, err)
		}
	}

	// 不看 messages、prompt、input 在不在：Ollama 自己就收不带它们的请求（只把模型加载起来）
	req, err = DecodeRequest([]byte(`{"model":"m"}`), llm.EndpointOllamaChat)
	if err != nil || req.Model != "m" {
		t.Errorf("不带 messages 的对话请求应解析成功，实际 %+v, %v", req, err)
	}
	req, err = DecodeRequest([]byte(`{"model":"m","prompt":"你好"}`), llm.EndpointOllamaGenerate)
	if err != nil || req.Model != "m" {
		t.Errorf("生成请求应解析成功，实际 %+v, %v", req, err)
	}
	req, err = DecodeRequest([]byte(`{"model":"bge-m3","input":"你好","dimensions":512}`), llm.EndpointOllamaEmbed)
	if err != nil || req.Model != "bge-m3" || req.Stream {
		t.Errorf("向量请求应是非流式，实际 %+v, %v", req, err)
	}
	req, err = DecodeRequest([]byte(`{"model":"bge-m3","stream":"true"}`), llm.EndpointOllamaEmbed)
	if err != nil || req.Stream {
		t.Errorf("不是流式的接口不看 stream，实际 %+v, %v", req, err)
	}
}

func TestDecodeRequest_ShowModel(t *testing.T) {
	// 详情：先看 model，没有再看旧写法的 name
	for body, want := range map[string]string{
		`{"model":"qwen3.5:9b"}`:                "qwen3.5:9b",
		`{"model":"qwen3.5:9b","verbose":true}`: "qwen3.5:9b",
		`{"name":"qwen3.5:9b"}`:                 "qwen3.5:9b",
		`{"name":"a","model":"b"}`:              "b",
		`{"model":"","name":"a"}`:               "a",
	} {
		req, err := DecodeRequest([]byte(body), llm.EndpointOllamaShow)
		if err != nil {
			t.Fatalf("%s：不应报错: %v", body, err)
		}
		if req.Model != want || req.Stream || req.Endpoint != llm.EndpointOllamaShow {
			t.Errorf("%s：解析出的模型名 = %q，期望 %q", body, req.Model, want)
		}
		if len(req.Fields) == 0 {
			t.Errorf("%s：字段应原样留着", body)
		}
	}
}

func TestDecodeRequest_Bad(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		status int
		inText string
	}{
		{"空请求体", ``, 400, "请求体不是合法的 JSON"},
		{"不是对象", `["m"]`, 400, "JSON 对象"},
		{"null", `null`, 400, "JSON 对象"},
		{"缺 model", `{"messages":[]}`, 400, "必须提供 model"},
		{"model 是空的", `{"model":""}`, 400, "必须提供 model"},
		{"model 是 null", `{"model":null}`, 400, "必须提供 model"},
		{"model 的类型不对", `{"model":7}`, 400, "参数 model 的类型不对"},
		{"stream 的类型不对", `{"model":"m","stream":"true"}`, 400, "参数 stream 的类型不对"},
		{"stream 是数字", `{"model":"m","stream":1}`, 400, "参数 stream 的类型不对"},
		{"详情缺 model 和 name", `{"verbose":true}`, 400, "必须提供 model"},
		{"详情只有 name 但类型不对", `{"name":7}`, 400, "必须提供 model"},
	}
	// 前七条四个接口都一样；看 stream 的只有对话和生成；最后两条是详情独有的
	common := []int{0, 1, 2, 3, 4, 5, 6}
	for endpoint, indexes := range map[llm.Endpoint][]int{
		llm.EndpointOllamaChat:     append(append([]int{}, common...), 7, 8),
		llm.EndpointOllamaGenerate: append(append([]int{}, common...), 7, 8),
		llm.EndpointOllamaEmbed:    common,
		llm.EndpointOllamaShow:     append(append([]int{}, common...), 9, 10),
	} {
		for _, i := range indexes {
			tt := tests[i]
			req, err := DecodeRequest([]byte(tt.body), endpoint)
			if req != nil {
				t.Errorf("%s（%s）：出错时不应返回请求", tt.name, endpoint)
			}
			assertBad(t, string(endpoint)+"："+tt.name, err, tt.status, tt.inText)
		}
	}
}

func TestErrorBody(t *testing.T) {
	// 状态码照 llm.Error 的，说明写进 error 字段，不带 OpenAI、Anthropic 那些别的字段
	err := llm.NewError(http.StatusBadGateway, llm.TypeUpstream, "upstream_error", "上游 gpu-1 在应答里返回了错误: model 'x' not found")
	status, body := ErrorBody(err)
	data, _ := json.Marshal(body)
	if status != http.StatusBadGateway || string(data) != `{"error":"上游 gpu-1 在应答里返回了错误: model 'x' not found"}` {
		t.Errorf("不符合预期: %d %s", status, data)
	}

	// 不是给调用方的错误：按网关内部错误处理，细节不透出去
	status, body = ErrorBody(errors.New("dial tcp 10.0.0.1:11434: connection refused"))
	data, _ = json.Marshal(body)
	if status != http.StatusInternalServerError || string(data) != `{"error":"网关内部错误"}` {
		t.Errorf("内部错误不符合预期: %d %s", status, data)
	}
}

func TestWriteStreamError(t *testing.T) {
	// 流里的错误是一行 {"error": "…"}，没有 data: 前缀，没有 event: 行
	var out bytes.Buffer
	err := llm.NewError(http.StatusBadGateway, llm.TypeUpstream, "upstream_error", "上游 gpu-1 的响应不是预期的格式: 上游的流在没有 done 的一行的情况下就断了")
	if err := WriteStreamError(&out, err); err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	want := `{"error":"上游 gpu-1 的响应不是预期的格式: 上游的流在没有 done 的一行的情况下就断了"}` + "\n"
	if out.String() != want {
		t.Errorf("写出的不符合预期\n实际 %q\n期望 %q", out.String(), want)
	}

	// 说明里的特殊字符照 JSON 的规矩转义，仍然是一行
	out.Reset()
	_ = WriteStreamError(&out, errors.New("boom"))
	if lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n"); len(lines) != 1 || !strings.HasPrefix(out.String(), `{"error":"网关内部错误"}`) {
		t.Errorf("应是一行 Ollama 写法的错误，实际 %q", out.String())
	}
}

// assertBad 断言 err 是可以交给调用方的错误：状态码是 status，说明里带着 inText。
func assertBad(t *testing.T, name string, err error, status int, inText string) {
	t.Helper()
	var e *llm.Error
	if !errors.As(err, &e) {
		t.Fatalf("%s：应返回 *llm.Error，实际 %v", name, err)
	}
	if e.Status != status || !strings.Contains(e.Message, inText) {
		t.Errorf("%s：错误 = %d %q，期望 %d、说明里带着 %q", name, e.Status, e.Message, status, inText)
	}
}
