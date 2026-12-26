package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/config"
)

// rerankBody 是一份重排请求（Cohere、vLLM 那一派的写法）。
const rerankBody = `{"model":"qwen2.5:7b","query":"什么是首都","documents":["巴黎是法国的首都","今天下雨了"],"top_n":1}`

// postRerank 发一个重排请求并返回响应。
func postRerank(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, rerankPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// 假上游是 Ollama 类型的，它没有重排接口：网关回 501，用 OpenAI 的错误格式说明是哪个上游、哪种类型、哪个接口。
// 请求没有发出去，所以也没有说明去向的响应头。
func TestRerank_UnsupportedUpstream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postRerank(t, h, rerankBody)

	var got chatError
	decodeJSON(t, rec, &got)
	if rec.Code != http.StatusNotImplemented || got.Error.Type != "server_error" || got.Error.Message != "上游 fake 的类型 ollama 不支持重排接口" {
		t.Errorf("应回 501 并说明上游不支持重排，实际 %d %s", rec.Code, rec.Body)
	}
	if got.Error.Code == nil || *got.Error.Code != "unsupported_upstream" || got.Error.Param != nil {
		t.Errorf("code 应是 unsupported_upstream、param 应是 null: %s", rec.Body)
	}
	if rec.Header().Get(upstreamHeader) != "" || rec.Header().Get(modelHeader) != "" {
		t.Errorf("请求没有发出去，不应带说明去向的响应头: %v", rec.Header())
	}
	if f.request() != nil {
		t.Errorf("Ollama 没有这个接口，请求不应发给上游，实际上游收到: %v", f.request())
	}
}

func TestRerank_BadRequests(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	tests := []struct {
		name   string
		body   string
		code   string
		param  string
		inText string
	}{
		{"不是 JSON", `{model: m}`, "invalid_json", "", "不是合法的 JSON"},
		{"请求体是数组", `["m"]`, "invalid_json", "", "必须是一个 JSON 对象"},
		{"缺 model", `{"query":"q","documents":["a"]}`, "", "model", "必须提供 model"},
		{"缺 query", `{"model":"qwen2.5:7b","documents":["a"]}`, "", "query", "必须提供 query"},
		{"缺 documents", `{"model":"qwen2.5:7b","query":"q"}`, "", "documents", "必须提供 documents"},
		{"documents 是空数组", `{"model":"qwen2.5:7b","query":"q","documents":[]}`, "", "documents", "必须提供 documents"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postRerank(t, h, tt.body)

			var got chatError
			decodeJSON(t, rec, &got)
			if rec.Code != http.StatusBadRequest || got.Error.Type != "invalid_request_error" || !strings.Contains(got.Error.Message, tt.inText) {
				t.Errorf("状态码 = %d，期望 400 的 JSON 错误；响应: %s", rec.Code, rec.Body)
			}
			if (got.Error.Param == nil) != (tt.param == "") || (tt.param != "" && *got.Error.Param != tt.param) {
				t.Errorf("param 不符合预期: %s", rec.Body)
			}
			if (got.Error.Code == nil) != (tt.code == "") {
				t.Errorf("code 不符合预期: %s", rec.Body)
			}
		})
	}
	if f.request() != nil {
		t.Errorf("有问题的请求不应发给上游，实际上游收到: %v", f.request())
	}
}

// 没有上游时是 503（选不出去处），不是「不支持」。
func TestRerank_NoUpstream(t *testing.T) {
	rec := postRerank(t, New(Options{Config: config.Default(), Logger: newDiscardLogger(), Web: testWeb}).Handler(), rerankBody)

	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"no_upstream"`) {
		t.Errorf("没有上游时应返回 503 no_upstream，实际 %d %s", rec.Code, rec.Body)
	}
}

// /v1/rerank 只登记了 POST：其余方法落到 /v1/ 的兜底，是 OpenAI 格式的 404。
func TestRerank_WrongMethod(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := send(t, h, http.MethodGet, rerankPath, "", nil)

	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "接口不存在: GET /v1/rerank") {
		t.Errorf("状态码 = %d，期望 404；响应: %s", rec.Code, rec.Body)
	}
}

// 重排接口和对话接口一样要带调用密钥。
func TestRerank_RequiresAPIKey(t *testing.T) {
	key, cfg := newTestKey(t, "laptop")
	h := newKeyedServer(t, newFakeOllama(t), nil, cfg).Handler()

	wantUnauthorized(t, send(t, h, http.MethodPost, rerankPath, rerankBody, map[string]string{"Content-Type": "application/json"}), "", "没有提供调用密钥")

	withKey := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + key}
	if rec := send(t, h, http.MethodPost, rerankPath, rerankBody, withKey); rec.Code != http.StatusNotImplemented {
		t.Errorf("带着密钥时应走到「上游不支持」那一步（501），实际 %d %s", rec.Code, rec.Body)
	}
}
