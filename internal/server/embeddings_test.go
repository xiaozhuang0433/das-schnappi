package server

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

const embedPath = "/v1/embeddings"

// embedModelReply 是假上游的向量接口，请求和应答都是 OpenAI 的写法（Ollama 的 OpenAI 兼容接口也是这个写法）。按模型名区分：
//   - embed:1b：每条输入回一条向量 [这是第几条, 1, 2, …]，要求了维数（dimensions）就照办，要求 base64 也照办
//   - wide:1b：不管要求什么维数都回八维的向量
//   - no-embed:1b：这个模型不支持向量，一律报错
//   - missing：不存在
//
// 输入超过 20 个字时：请求里写了 truncate 为 false 就报错，否则悄悄截断、照常应答（真实的 Ollama 也是这样）。
func embedModelReply(w http.ResponseWriter, req map[string]any) {
	model, _ := req["model"].(string)
	switch model {
	case "no-embed:1b":
		embedError(w, http.StatusNotImplemented, "This server does not support embeddings. Start it with `--embeddings`")
		return
	case "missing":
		embedError(w, http.StatusNotFound, "model 'missing' not found")
		return
	}
	inputs, _ := req["input"].([]any)
	if text, ok := req["input"].(string); ok {
		inputs = []any{text}
	}

	dim := 3
	if model == "wide:1b" {
		dim = 8
	} else if d, ok := req["dimensions"].(float64); ok {
		if d < 1 {
			embedError(w, http.StatusBadRequest, "dimensions must be at least 1")
			return
		}
		dim = int(d)
	}
	// truncate 为 false 表示调用方要求不截断（没有写时默认截断）
	truncate, wroteTruncate := req["truncate"].(bool)
	noTruncate := wroteTruncate && !truncate
	base64Format, _ := req["encoding_format"].(string)
	vectors := make([]string, 0, len(inputs))
	for i, item := range inputs {
		if text, _ := item.(string); len([]rune(text)) > 20 && noTruncate {
			embedError(w, http.StatusBadRequest, "the input length exceeds the context length")
			return
		}
		vector := make([]float64, dim)
		vector[0] = float64(i)
		for j := 1; j < len(vector); j++ {
			vector[j] = float64(j)
		}
		vectors = append(vectors, `{"object":"embedding","index":`+strconv.Itoa(i)+`,"embedding":`+encodeVector(vector, base64Format)+`}`)
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"object":"list","data":[%s],"model":%q,"usage":{"prompt_tokens":%d,"total_tokens":%d}}`,
		strings.Join(vectors, ","), model, len(inputs)*3, len(inputs)*3)
}

// encodeVector 把一条向量写成 JSON：默认是数组，format 为 base64 时是小端 float32 的 base64。
func encodeVector(vector []float64, format string) string {
	if format == "base64" {
		raw := make([]byte, 4*len(vector))
		for i, v := range vector {
			binary.LittleEndian.PutUint32(raw[4*i:], math.Float32bits(float32(v)))
		}
		out, _ := json.Marshal(base64.StdEncoding.EncodeToString(raw))
		return string(out)
	}
	numbers := make([]string, len(vector))
	for i, v := range vector {
		numbers[i] = strconv.FormatFloat(v, 'g', -1, 64)
	}
	return "[" + strings.Join(numbers, ",") + "]"
}

// embedError 按 OpenAI 的格式写一个出错的状态码。
func embedError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	fmt.Fprintf(w, `{"error":{"message":%q,"type":"api_error","param":null,"code":null}}`, message)
}

// postEmbed 发一个向量请求并返回响应。
func postEmbed(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	return send(t, h, http.MethodPost, embedPath, body, map[string]string{"Content-Type": "application/json"})
}

func TestEmbeddings_Float(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postEmbed(t, h, `{"model":"embed:1b","input":["你好", "再见"]}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200；响应: %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q，期望 application/json", ct)
	}
	// 上游的应答原样交回
	want := `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0,1,2]},{"object":"embedding","index":1,"embedding":[1,1,2]}],"model":"embed:1b","usage":{"prompt_tokens":6,"total_tokens":6}}`
	if rec.Body.String() != want {
		t.Errorf("响应不符合预期:\n实际 %s\n期望 %s", rec.Body, want)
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

	// 上游收到的就是调用方给的：网关不加 dimensions、truncate 这些，也不改 input 的写法
	if got := f.rawRequest(); got != `{"input":["你好", "再见"],"model":"embed:1b"}` {
		t.Errorf("上游收到的请求不符合预期:\n实际 %s", got)
	}
}

// input 是一段文字时也照原样带过去，不包成数组。
func TestEmbeddings_SingleString(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postEmbed(t, h, `{"model":"embed:1b","input":"你好"}`)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"data":[{"object":"embedding","index":0,"embedding":[0,1,2]}]`) {
		t.Errorf("一条输入应回一条向量，实际 %d %s", rec.Code, rec.Body)
	}
	if got := f.rawRequest(); got != `{"input":"你好","model":"embed:1b"}` {
		t.Errorf("上游收到的 input 应和调用方给的一样，实际 %s", got)
	}
}

// encoding_format、dimensions、网关不认识的参数：原样带给上游，上游怎么应答就怎么交回。
func TestEmbeddings_ForwardsOtherFields(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postEmbed(t, h, `{"model":"embed:1b","input":["你好"],"encoding_format": "base64","dimensions":2,"user":"u-1","some_future_param":[1, 2]}`)

	if rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d；响应: %s", rec.Code, rec.Body)
	}
	if want := `{"dimensions":2,"encoding_format":"base64","input":["你好"],"model":"embed:1b","some_future_param":[1, 2],"user":"u-1"}`; f.rawRequest() != want {
		t.Errorf("上游收到的请求不符合预期:\n实际 %s\n期望 %s", f.rawRequest(), want)
	}
	// 向量是 base64 的字符串（两个 float32：0 和 1，小端），原样交回
	if !strings.Contains(rec.Body.String(), `"embedding":"AAAAAAAAgD8="`) {
		t.Errorf("应答应原样交回，实际 %s", rec.Body)
	}
}

// 上游没有按要求的维数返回：网关不核对，原样交回。
func TestEmbeddings_DoesNotJudgeReply(t *testing.T) {
	rec := postEmbed(t, newProxyServer(t, newFakeOllama(t)).Handler(), `{"model":"wide:1b","input":["你好"],"dimensions":2}`)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"embedding":[0,1,2,3,4,5,6,7]`) {
		t.Errorf("上游回了八维就交回八维，实际 %d %s", rec.Code, rec.Body)
	}
}

// 输入超长：截不截断由上游决定，网关不替调用方要求不截断。
func TestEmbeddings_LongInput(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()
	long := strings.Repeat("长", 30)

	t.Run("默认悄悄截断，照常应答", func(t *testing.T) {
		rec := postEmbed(t, h, `{"model":"embed:1b","input":["`+long+`"]}`)

		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"embedding":[0,1,2]`) {
			t.Errorf("上游照常应答时就原样交回，实际 %d %s", rec.Code, rec.Body)
		}
	})
	t.Run("调用方要求不截断，上游拒绝", func(t *testing.T) {
		rec := postEmbed(t, h, `{"model":"embed:1b","input":["`+long+`"],"truncate":false}`)

		var got chatError
		decodeJSON(t, rec, &got)
		if rec.Code != http.StatusBadRequest || !strings.Contains(got.Error.Message, "上游拒绝了请求: the input length exceeds the context length") {
			t.Errorf("应返回 400 并带上上游的说明，实际 %d %s", rec.Code, rec.Body)
		}
	})
}

// 模型名是路由名时交给路由的目标；应答里的模型名换回路由名，其余的原样。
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

	want := `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0,1,2]}],"model":"vec","usage":{"prompt_tokens":3,"total_tokens":3}}`
	if rec.Code != http.StatusOK || rec.Body.String() != want {
		t.Fatalf("经路由的向量请求不符合预期: %d\n实际 %s\n期望 %s", rec.Code, rec.Body, want)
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
		{"模型不支持向量", `{"model":"no-embed:1b","input":["你好"]}`, http.StatusBadGateway, "upstream_error", "does not support embeddings"},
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
			if (got.Error.Code == nil) != (tt.code == "") {
				t.Errorf("code 不符合预期: %s", rec.Body)
			}
		})
	}
	// 请求本身的问题在上游之前就拦下：没有发给上游
	if f.request() != nil {
		t.Errorf("有问题的请求不应发给上游，实际上游收到: %v", f.request())
	}
}

// input 是 token 数组、维数写得不合理、带着网关不认识的参数：都交给上游判断。
func TestEmbeddings_DoesNotJudgeWhatItForwards(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postEmbed(t, h, `{"model":"embed:1b","input":[1212,318],"dimensions":4,"dims":2}`)

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"embedding":[0,1,2,3]`) {
		t.Fatalf("应交给上游、照上游的应答交回，实际 %d %s", rec.Code, rec.Body)
	}
	if got := f.rawRequest(); got != `{"dimensions":4,"dims":2,"input":[1212,318],"model":"embed:1b"}` {
		t.Errorf("上游收到的请求应和调用方给的一样，实际 %s", got)
	}

	// 维数写得不合理：上游自己报错，照上游说的回
	var got chatError
	rec = postEmbed(t, h, `{"model":"embed:1b","input":"你好","dimensions":0}`)
	decodeJSON(t, rec, &got)
	if rec.Code != http.StatusBadRequest || !strings.Contains(got.Error.Message, "上游拒绝了请求: dimensions must be at least 1") {
		t.Errorf("应返回 400 并带上上游的说明，实际 %d %s", rec.Code, rec.Body)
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
