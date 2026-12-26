package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// modelJSON 是一个模型在 OpenAI 格式里需要检查的字段。
type modelJSON struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
}

// newModelServer 搭一个服务实例，它的上游列出两个模型：带着修改时间，其中一个的名字里有斜杠。
func newModelServer(t *testing.T) http.Handler {
	t.Helper()
	tags := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":[
			{"model":"qwen2.5:7b","modified_at":"2026-12-20T08:00:00Z","details":{"family":"qwen2"}},
			{"model":"Qwen/Qwen3-8B","modified_at":"2026-12-21T08:00:00Z","details":{"family":"qwen3"}}
		]}`))
	}))
	t.Cleanup(tags.Close)
	u := upstream.Upstream{ID: "lab", Type: upstream.TypeOllama, BaseURL: tags.URL}
	return New(testOptions(settingsWithUpstreams(t, u))).Handler()
}

// GET /v1/models/{model}：一个模型的详情。路由的归属是网关自己，上游的模型的归属是那个上游、时间是模型的修改时间；
// 和 GET /v1/models 里对应的项是同一个对象。名字里可以带冒号和斜杠。
func TestModelDetail(t *testing.T) {
	h := newModelServer(t)
	added := postJSON(t, h, routesPath, `{"name":"chat","targets":[{"upstream":"lab","model":"qwen2.5:7b","weight":1}]}`, nil)
	if added.Code != http.StatusOK {
		t.Fatalf("添加路由: %d %s", added.Code, added.Body)
	}

	var list struct {
		Data []modelJSON `json:"data"`
	}
	decodeJSON(t, get(t, h, modelsPath), &list)

	created := func(day int) int64 { return time.Date(2026, 12, day, 8, 0, 0, 0, time.UTC).Unix() }
	tests := []struct {
		name  string
		model string
		want  modelJSON
	}{
		{"上游的模型", "qwen2.5:7b", modelJSON{"qwen2.5:7b", "model", created(20), "lab"}},
		{"名字里带斜杠", "Qwen/Qwen3-8B", modelJSON{"Qwen/Qwen3-8B", "model", created(21), "lab"}},
		{"路由", "chat", modelJSON{"chat", "model", 0, "schnappi"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := get(t, h, modelsPath+"/"+tt.model)

			var got modelJSON
			decodeJSON(t, rec, &got)
			if rec.Code != http.StatusOK || got != tt.want {
				t.Fatalf("状态码 = %d，响应 %s；期望 %+v", rec.Code, rec.Body, tt.want)
			}
			// 详情和列表里对应的那一项一模一样
			var listed *modelJSON
			for i := range list.Data {
				if list.Data[i].ID == tt.model {
					listed = &list.Data[i]
				}
			}
			if listed == nil || *listed != got {
				t.Errorf("列表里的 %s 是 %+v，详情是 %+v，两者应当相同", tt.model, listed, got)
			}
		})
	}
}

// 网关的名单里没有这个名字时回 404（model_not_found）：不去问上游，调用方查得到的和列表列出来的一样。
func TestModelDetail_NotFound(t *testing.T) {
	h := newModelServer(t)

	for _, name := range []string{"nope", "qwen2.5:7b/latest", "a/b/c", ""} {
		rec := get(t, h, modelsPath+"/"+name)

		want := `{"error":{"message":"模型不存在: ` + name + `","type":"invalid_request_error","param":"model","code":"model_not_found"}}` + "\n"
		if rec.Code != http.StatusNotFound || rec.Body.String() != want {
			t.Errorf("查 %q：状态码 = %d，响应 %q；期望 404 %q", name, rec.Code, rec.Body.String(), want)
		}
	}
}

// 只登记了 GET：其余方法落到 /v1/ 的兜底，是 OpenAI 格式的 404。
func TestModelDetail_WrongMethod(t *testing.T) {
	h := newModelServer(t)

	rec := send(t, h, http.MethodPost, modelsPath+"/qwen2.5:7b", "{}", nil)

	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "接口不存在: POST /v1/models/qwen2.5:7b") {
		t.Errorf("状态码 = %d，期望 404；响应: %s", rec.Code, rec.Body)
	}
}

// 模型详情和模型列表一样要带调用密钥。
func TestModelDetail_RequiresAPIKey(t *testing.T) {
	key, cfg := newTestKey(t, "laptop")
	h := newKeyedServer(t, newFakeOllama(t), nil, cfg).Handler()
	target := modelsPath + "/qwen2.5:7b"

	wantUnauthorized(t, send(t, h, http.MethodGet, target, "", nil), "", "没有提供调用密钥")

	withKey := map[string]string{"Authorization": "Bearer " + key}
	if rec := send(t, h, http.MethodGet, target, "", withKey); rec.Code != http.StatusOK {
		t.Errorf("带着密钥时应能查询，实际 %d %s", rec.Code, rec.Body)
	}
}
