package anthropic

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
	// 只看 model、stream 和 messages 在不在；system、tools、thinking、metadata 这些和网关不认识的参数原样留着
	body := `{"model":"qwen3.5:9b","max_tokens":512,"system":[{"type":"text","text":"回答要短","cache_control":{"type":"ephemeral"}}],` +
		`"messages":[{"role":"user","content":[{"type":"text","text":"你好"}]},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"f","input":{"a": 1}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"11 度"}]}],` +
		`"tools":[{"name":"get_weather","input_schema":{"type":"object","properties": {}}}],"thinking":{"type":"enabled","budget_tokens":1024},` +
		`"metadata":{"user_id":"u1"},"stream":true,"some_future_param":{"x": [1, 2]}}`
	req, err := DecodeRequest([]byte(body))

	if err != nil {
		t.Fatalf("不应报错: %v", err)
	}
	if req.Endpoint != llm.EndpointMessages || req.Model != "qwen3.5:9b" || !req.Stream {
		t.Errorf("解析结果不符合预期: %+v", req)
	}
	for name, want := range map[string]string{
		"max_tokens":        "512",
		"thinking":          `{"type":"enabled","budget_tokens":1024}`,
		"some_future_param": `{"x": [1, 2]}`,
		"metadata":          `{"user_id":"u1"}`,
	} {
		if got := string(req.Fields[name]); got != want {
			t.Errorf("字段 %s 应原样留着\n实际 %s\n期望 %s", name, got, want)
		}
	}

	// 值里面的写法照抄，system、tools 里的条目一条不少；请求里没有的字段不会凭空出现
	if got := string(req.Fields["system"]); got != `[{"type":"text","text":"回答要短","cache_control":{"type":"ephemeral"}}]` || len(req.Fields) != 9 {
		t.Errorf("system 应原样留着、字段数应符合预期，实际 %s（%d 个字段）", got, len(req.Fields))
	}
	if _, ok := req.Fields["tool_choice"]; ok {
		t.Error("请求里没有的字段不应凭空出现")
	}

	// 没写 stream 就是非流式
	req, err = DecodeRequest([]byte(`{"model":"m","max_tokens":8,"messages":[]}`))
	if err != nil || req.Stream {
		t.Errorf("没写 stream 应是非流式，实际 %+v, %v", req, err)
	}

	tests := []struct {
		name   string
		body   string
		inText string
		param  string
	}{
		{"不是 JSON", `{model: m}`, "不是合法的 JSON", ""},
		{"不是对象", `["m"]`, "必须是一个 JSON 对象", ""},
		{"缺 model", `{"max_tokens":8,"messages":[]}`, "必须提供 model", "model"},
		{"model 不是字符串", `{"model":1,"messages":[]}`, "参数 model 的类型不对", "model"},
		{"缺 messages", `{"model":"m","max_tokens":8}`, "必须提供 messages", "messages"},
		{"messages 是 null", `{"model":"m","max_tokens":8,"messages":null}`, "必须提供 messages", "messages"},
		{"stream 的类型不对", `{"model":"m","messages":[],"stream":"yes"}`, "参数 stream 的类型不对", "stream"},
		// max_tokens 是 Anthropic 要求必填的，网关不看它：交给上游去判断
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := DecodeRequest([]byte(tt.body))
			if err == nil {
				t.Fatalf("期望报错，实际解析出了 %+v", req)
			}
			var e *llm.Error
			if !errors.As(err, &e) || e.Status != http.StatusBadRequest || !strings.Contains(e.Message, tt.inText) || e.Param != tt.param {
				t.Errorf("错误不符合预期: %v", err)
			}
		})
	}
}

// Anthropic 只用几种错误类型，按状态码对号；网关内部的错误不把细节透出去。
func TestErrorBody(t *testing.T) {
	tests := []struct {
		status int
		typ    string
	}{
		{http.StatusBadRequest, "invalid_request_error"},
		{http.StatusUnauthorized, "authentication_error"},
		{http.StatusForbidden, "permission_error"},
		{http.StatusNotFound, "not_found_error"},
		{http.StatusRequestEntityTooLarge, "request_too_large"},
		{http.StatusTooManyRequests, "rate_limit_error"},
		{http.StatusInternalServerError, "api_error"},
		{http.StatusNotImplemented, "api_error"},
		{http.StatusBadGateway, "api_error"},
		{http.StatusServiceUnavailable, "api_error"},
	}
	for _, tt := range tests {
		status, body := ErrorBody(llm.NewError(tt.status, llm.TypeServer, "some_code", "说明 <b> & 原样"))
		// 按解析之后的值比：writeJSON 会把 <、>、& 转成转义的形式，意思一样，字面上不同
		var got errorEnvelope
		if err := json.Unmarshal(mustJSON(t, body), &got); err != nil {
			t.Fatal(err)
		}
		if status != tt.status || got.Type != "error" || got.Error.Type != tt.typ || got.Error.Message != "说明 <b> & 原样" {
			t.Errorf("状态码 %d 不符合预期: %d %+v", tt.status, status, got)
		}
	}
	status, body := ErrorBody(errors.New("数据库密码是 123456"))
	var got errorEnvelope
	if err := json.Unmarshal(mustJSON(t, body), &got); err != nil {
		t.Fatal(err)
	}
	if status != http.StatusInternalServerError || got.Error.Type != "api_error" || got.Error.Message != "网关内部错误" {
		t.Errorf("网关内部的错误不应把细节透给调用方，实际 %d %+v", status, got)
	}
}

// mustJSON 把错误体编码成 JSON；编码不了时让测试停下来。
func mustJSON(t *testing.T, body any) []byte {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("错误体编码不成 JSON: %v", err)
	}
	return data
}

func TestWriteStreamError(t *testing.T) {
	var b bytes.Buffer
	err := WriteStreamError(&b, &llm.Error{Status: http.StatusBadGateway, Type: llm.TypeUpstream, Code: "upstream_error",
		Message: "上游 x 的流在没有 message_stop 这个收尾事件的情况下就断了"})
	want := "event: error\n" + `data: {"type":"error","error":{"type":"api_error","message":"上游 x 的流在没有 message_stop 这个收尾事件的情况下就断了"}}` + "\n\n"
	if err != nil || b.String() != want {
		t.Errorf("不符合预期（%v）:\n实际 %q\n期望 %q", err, b.String(), want)
	}

	b.Reset()
	if err := WriteStreamError(&b, errors.New("内部细节")); err != nil || !strings.Contains(b.String(), `"type":"api_error","message":"网关内部错误"`) || strings.Contains(b.String(), "内部细节") {
		t.Errorf("网关内部的错误不应把细节透出去，实际 %q（%v）", b.String(), err)
	}
}
