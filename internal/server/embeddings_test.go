package server

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const embedPath = "/v1/embeddings"

// embedModelReply 是假 Ollama 的向量接口，应答的写法照 Ollama 官方文档里的例子。按模型名区分：
//   - embed:1b：每条输入回一条向量 [这是第几条, 1, 2, …]，要求了维数（dimensions）就按它截短
//   - wide:1b：不管要求什么都回八维的向量。旧版本的 Ollama 不认识 dimensions 时就是这个样子
//   - no-embed:1b：这个模型不支持向量，一律报错
//   - missing：不存在
//
// 有输入超过 20 个字时报错：网关要求不截断（truncate 为 false），超长了上游就拒绝。
func embedModelReply(w http.ResponseWriter, req map[string]any) {
	model, _ := req["model"].(string)
	inputs, _ := req["input"].([]any)
	switch model {
	case "no-embed:1b":
		embedError(w, http.StatusBadRequest, "model 'no-embed:1b' does not support embeddings")
		return
	case "missing":
		embedError(w, http.StatusNotFound, "model 'missing' not found")
		return
	}

	dim := 3.0
	if model == "wide:1b" {
		dim = 8
	} else if d, ok := req["dimensions"].(float64); ok {
		dim = d
	}
	vectors := make([][]float64, 0, len(inputs))
	for i, item := range inputs {
		if text, _ := item.(string); len([]rune(text)) > 20 {
			embedError(w, http.StatusBadRequest, "input length exceeds context length")
			return
		}
		vector := make([]float64, int(dim))
		vector[0] = float64(i)
		for j := 1; j < len(vector); j++ {
			vector[j] = float64(j)
		}
		vectors = append(vectors, vector)
	}
	writeJSON(w, http.StatusOK, map[string]any{"model": model, "embeddings": vectors, "prompt_eval_count": len(inputs) * 3})
}

func embedError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// postEmbed 发一个向量请求并返回响应。
func postEmbed(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	return send(t, h, http.MethodPost, embedPath, body, map[string]string{"Content-Type": "application/json"})
}

// embeddingList 是向量接口应答里需要检查的字段。
type embeddingList struct {
	Object string `json:"object"`
	Data   []struct {
		Object    string          `json:"object"`
		Embedding json.RawMessage `json:"embedding"`
		Index     int             `json:"index"`
	} `json:"data"`
	Model string `json:"model"`
	Usage struct {
		PromptTokens     int  `json:"prompt_tokens"`
		CompletionTokens *int `json:"completion_tokens"`
		TotalTokens      int  `json:"total_tokens"`
	} `json:"usage"`
}

func TestEmbeddings_Float(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postEmbed(t, h, `{"model":"embed:1b","input":["你好","再见"]}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200；响应: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q，期望 application/json", ct)
	}
	// 字段的先后和取值都照 OpenAI 的写法：向量是数组，index 说明它是第几条输入，用量里没有 completion_tokens
	want := `{"object":"list","data":[{"object":"embedding","embedding":[0,1,2],"index":0},` +
		`{"object":"embedding","embedding":[1,1,2],"index":1}],"model":"embed:1b","usage":{"prompt_tokens":6,"total_tokens":6}}`
	if strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("响应不符合预期:\n实际 %s\n期望 %s", rec.Body, want)
	}
	var got embeddingList
	decodeJSON(t, rec, &got)
	if got.Usage.CompletionTokens != nil {
		t.Errorf("向量的用量里不应有 completion_tokens，实际 %d", *got.Usage.CompletionTokens)
	}

	// 调用方能看到请求交给了谁；向量请求没有结构转换，所以没有转换规则的头
	if got := rec.Header().Get(upstreamHeader); got != "fake" {
		t.Errorf("%s = %q，期望 fake", upstreamHeader, got)
	}
	if got := rec.Header().Get(modelHeader); got != "embed:1b" {
		t.Errorf("%s = %q，期望 embed:1b", modelHeader, got)
	}
	if got := rec.Header().Get(transformHeader); got != "" {
		t.Errorf("向量请求不应设置 %s，实际 %q", transformHeader, got)
	}

	// 上游收到的是 Ollama 的写法：一批输入放在一起，不悄悄截断，没有要求维数时不传 dimensions
	req := f.request()
	if input, _ := req["input"].([]any); len(input) != 2 || input[0] != "你好" || input[1] != "再见" {
		t.Errorf("上游收到的 input 不符合预期: %v", req["input"])
	}
	if req["model"] != "embed:1b" || req["truncate"] != false {
		t.Errorf("上游收到的模型名或 truncate 不符合预期: %v", req)
	}
	for _, key := range []string{"dimensions", "tools", "encoding_format"} {
		if _, has := req[key]; has {
			t.Errorf("上游不应收到 %s，实际 %v", key, req[key])
		}
	}
}

func TestEmbeddings_SingleString(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postEmbed(t, h, `{"model":"embed:1b","input":"你好"}`)

	var got embeddingList
	decodeJSON(t, rec, &got)
	if rec.Code != http.StatusOK || len(got.Data) != 1 || got.Data[0].Index != 0 || string(got.Data[0].Embedding) != "[0,1,2]" {
		t.Errorf("一条输入应回一条向量，实际 %d %s", rec.Code, rec.Body)
	}
	if input, _ := f.request()["input"].([]any); len(input) != 1 {
		t.Errorf("上游应收到一个元素的数组，实际 %v", f.request()["input"])
	}
}

func TestEmbeddings_Base64(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postEmbed(t, h, `{"model":"embed:1b","input":["你好"],"encoding_format":"base64"}`)

	var got embeddingList
	decodeJSON(t, rec, &got)
	if rec.Code != http.StatusOK || len(got.Data) != 1 {
		t.Fatalf("状态码 = %d；响应: %s", rec.Code, rec.Body)
	}
	// 向量是一个 base64 字符串，不是数组
	var text string
	if err := json.Unmarshal(got.Data[0].Embedding, &text); err != nil {
		t.Fatalf("base64 时向量应是字符串，实际 %s", got.Data[0].Embedding)
	}
	// 解开是 [0, 1, 2]，每个数按小端的 float32 排
	raw, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(raw) != 12 {
		t.Fatalf("解不开 base64（%v），或者长度不对: %d 字节", err, len(raw))
	}
	for i, want := range []float32{0, 1, 2} {
		if v := math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:])); v != want {
			t.Errorf("第 %d 个数 = %v，期望 %v", i+1, v, want)
		}
	}
	// encoding_format 是给调用方看的，不带给上游
	if _, has := f.request()["encoding_format"]; has {
		t.Error("上游不应收到 encoding_format")
	}
}

func TestEmbeddings_Dimensions(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	t.Run("上游照办", func(t *testing.T) {
		rec := postEmbed(t, h, `{"model":"embed:1b","input":["你好","再见"],"dimensions":2}`)

		var got embeddingList
		decodeJSON(t, rec, &got)
		if rec.Code != http.StatusOK || len(got.Data) != 2 || string(got.Data[0].Embedding) != "[0,1]" || string(got.Data[1].Embedding) != "[1,1]" {
			t.Errorf("向量应按要求的维数截短，实际 %d %s", rec.Code, rec.Body)
		}
		if f.request()["dimensions"] != float64(2) {
			t.Errorf("上游应收到的 dimensions = %v", f.request()["dimensions"])
		}
	})

	t.Run("上游没有照办时报错，不把没截短的向量交出去", func(t *testing.T) {
		rec := postEmbed(t, h, `{"model":"wide:1b","input":["你好"],"dimensions":2}`)

		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"upstream_bad_response"`) ||
			!strings.Contains(rec.Body.String(), "要求 2 维的向量，上游返回了 8 维") {
			t.Errorf("上游没有按要求的维数返回时应返回 502 并说明原因，实际 %d %s", rec.Code, rec.Body)
		}
	})
}

// 模型名是路由名时交给路由的目标；应答里写回的是路由名。
func TestEmbeddings_RouteAlias(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	// 没有登录账号时管理接口不需要登录
	added := send(t, h, http.MethodPost, routesPath, `{"name":"vec","targets":[{"upstream":"fake","model":"embed:1b","weight":1}]}`,
		map[string]string{"Content-Type": "application/json"})
	if added.Code != http.StatusOK {
		t.Fatalf("添加路由: %d %s", added.Code, added.Body)
	}

	rec := postEmbed(t, h, `{"model":"vec","input":["你好"]}`)

	var got embeddingList
	decodeJSON(t, rec, &got)
	if rec.Code != http.StatusOK || got.Model != "vec" || len(got.Data) != 1 {
		t.Fatalf("经路由的向量请求不符合预期: %d %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get(modelHeader); got != "embed:1b" {
		t.Errorf("%s = %q，期望 embed:1b", modelHeader, got)
	}
	if f.request()["model"] != "embed:1b" {
		t.Errorf("上游那边的模型名 = %v，期望 embed:1b", f.request()["model"])
	}
}

func TestEmbeddings_UpstreamErrors(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()
	tests := []struct {
		name   string
		body   string
		status int
		code   string
		inText string
	}{
		{"模型不支持向量", `{"model":"no-embed:1b","input":["你好"]}`, http.StatusBadRequest, "", "does not support embeddings"},
		{"输入超出了上下文长度", `{"model":"embed:1b","input":["` + strings.Repeat("长", 30) + `"]}`, http.StatusBadRequest, "", "input length exceeds context length"},
		{"模型不存在", `{"model":"missing","input":["你好"]}`, http.StatusNotFound, "model_not_found", "找不到模型"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postEmbed(t, h, tt.body)

			var got chatError
			decodeJSON(t, rec, &got)
			if rec.Code != tt.status || !strings.Contains(got.Error.Message, tt.inText) {
				t.Errorf("状态码 = %d，期望 %d；响应: %s", rec.Code, tt.status, rec.Body)
			}
			if (got.Error.Code == nil) != (tt.code == "") || (tt.code != "" && *got.Error.Code != tt.code) {
				t.Errorf("code 不符合预期: %s", rec.Body)
			}
			// 失败的请求也带上去向
			if upstream := rec.Header().Get(upstreamHeader); upstream != "fake" {
				t.Errorf("%s = %q，期望 fake", upstreamHeader, upstream)
			}
		})
	}
}

func TestEmbeddings_UpstreamUnreachable(t *testing.T) {
	f := newFakeOllama(t)
	s := newProxyServer(t, f)
	f.Close()

	rec := postEmbed(t, s.Handler(), `{"model":"embed:1b","input":"你好"}`)

	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), `"code":"upstream_unreachable"`) {
		t.Errorf("状态码 = %d，期望 502 upstream_unreachable；响应: %s", rec.Code, rec.Body)
	}
}

func TestEmbeddings_BadRequests(t *testing.T) {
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
		{"请求体是空的", ``, "invalid_json", "", "不是合法的 JSON"},
		{"缺 model", `{"input":"你好"}`, "", "model", "必须提供 model"},
		{"缺 input", `{"model":"embed:1b"}`, "", "input", "必须提供 input"},
		{"input 是空数组", `{"model":"embed:1b","input":[]}`, "", "input", "不能是空数组"},
		{"input 是 token 数组", `{"model":"embed:1b","input":[1212,318]}`, "unsupported", "input", "token 数组"},
		{"dimensions 是 0", `{"model":"embed:1b","input":"你好","dimensions":0}`, "", "dimensions", "不小于 1"},
		{"参数拼错", `{"model":"embed:1b","input":"你好","dims":2}`, "", "dims", "无法识别的参数"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postEmbed(t, h, tt.body)

			var got chatError
			decodeJSON(t, rec, &got)
			if rec.Code != http.StatusBadRequest || got.Error.Type != "invalid_request_error" || !strings.Contains(got.Error.Message, tt.inText) {
				t.Errorf("状态码 = %d，期望 400 的 JSON 错误；响应: %s", rec.Code, rec.Body)
			}
			if (got.Error.Param == nil) != (tt.param == "") || (tt.param != "" && *got.Error.Param != tt.param) {
				t.Errorf("param 不符合预期: %s", rec.Body)
			}
			if (got.Error.Code == nil) != (tt.code == "") || (tt.code != "" && *got.Error.Code != tt.code) {
				t.Errorf("code 不符合预期: %s", rec.Body)
			}
		})
	}
	// 请求本身的问题在上游之前就拦下：没有发给上游
	if f.request() != nil {
		t.Errorf("有问题的请求不应发给上游，实际上游收到: %v", f.request())
	}
}

func TestEmbeddings_TooLarge(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := postEmbed(t, h, `{"model":"embed:1b","input":"`+strings.Repeat("a", maxEmbeddingsBody)+`"}`)

	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("状态码 = %d，期望 413；响应: %.120s", rec.Code, rec.Body)
	}
}

// /v1/embeddings 只登记了 POST：其余方法落到 /v1/ 的兜底，是 OpenAI 格式的 404。
func TestEmbeddings_WrongMethod(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := send(t, h, http.MethodGet, embedPath, "", nil)

	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "接口不存在: GET /v1/embeddings") {
		t.Errorf("状态码 = %d，期望 404；响应: %s", rec.Code, rec.Body)
	}
}

// 向量接口和对话接口一样要带调用密钥。
func TestEmbeddings_RequiresAPIKey(t *testing.T) {
	key, cfg := newTestKey(t, "laptop")
	h := newKeyedServer(t, newFakeOllama(t), nil, cfg).Handler()
	const body = `{"model":"embed:1b","input":"你好"}`
	jsonHeaders := map[string]string{"Content-Type": "application/json"}

	wantUnauthorized(t, send(t, h, http.MethodPost, embedPath, body, jsonHeaders), "", "没有提供调用密钥")

	withKey := map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + key}
	if rec := send(t, h, http.MethodPost, embedPath, body, withKey); rec.Code != http.StatusOK {
		t.Errorf("带着密钥时应能调用，实际 %d %s", rec.Code, rec.Body)
	}
}
