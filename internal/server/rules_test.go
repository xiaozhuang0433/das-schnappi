package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/config"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"golang.org/x/crypto/bcrypt"
)

// postPreview 向「试一试」发一个对话请求。
func postPreview(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, rulesPreviewPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRules(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := get(t, h, rulesPath)

	var got rulesBody
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200 的 JSON；响应: %s（%v）", rec.Code, rec.Body, err)
	}

	var ids []string
	for _, r := range got.Rules {
		ids = append(ids, r.ID)
		if r.Title == "" || r.Description == "" || r.Why == "" || !r.Enabled || r.Configured || r.Hits != 0 {
			t.Errorf("规则 %s 的说明或状态不完整: %+v", r.ID, r)
		}
		// 空列表要是 []，不是 null
		if r.Families == nil || r.Models == nil || r.Except == nil {
			t.Errorf("规则 %s 的列表字段在 JSON 里不应是 null: %+v", r.ID, r)
		}
	}
	if want := []string{"developer-to-system", "system-first", "merge-same-role"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("规则的顺序 = %v，期望 %v", ids, want)
	}
	if want := []string{"llama2", "gemma", "mistral"}; !reflect.DeepEqual(got.Rules[2].Families, want) {
		t.Errorf("merge-same-role 的生效范围 = %v，期望 %v", got.Rules[2].Families, want)
	}

	if len(got.Families) == 0 {
		t.Fatalf("应列出模型家族，实际: %s", rec.Body)
	}
	for _, f := range got.Families {
		if f.ID == "" || f.Title == "" || f.Source == "" || f.Note == "" || len(f.Examples) == 0 || f.Rules == nil || f.Custom == nil {
			t.Errorf("家族 %+v 的说明不完整", f)
		}
	}
	byID := map[string]familyInfo{}
	for _, f := range got.Families {
		byID[f.ID] = f
	}
	// Qwen 用得上 system 置顶；它不要求角色交替，用不上合并规则
	if f := byID["qwen"]; !reflect.DeepEqual(f.Rules, []string{"developer-to-system", "system-first"}) {
		t.Errorf("qwen 家族会用上的规则 = %v", f.Rules)
	}
	if f := byID["gemma"]; !reflect.DeepEqual(f.Rules, []string{"developer-to-system", "system-first", "merge-same-role"}) {
		t.Errorf("gemma 家族会用上的规则 = %v", f.Rules)
	}
}

// 配置里的覆盖要如实反映出来，并且在「试一试」里看得到效果。
func TestRules_ReflectsConfig(t *testing.T) {
	sv := newSettings(t, func(st *store.Store) {
		if _, err := st.InsertUpstream(newFakeOllama(t).upstream()); err != nil {
			t.Fatalf("放入上游: %v", err)
		}
		if err := st.PutRuleOverride("merge-same-role", transform.RuleConfig{Models: []string{"acme-*"}, Except: []string{"acme-v1"}}); err != nil {
			t.Fatalf("放入规则的覆盖: %v", err)
		}
		if err := st.PutRuleOverride("system-first", transform.RuleConfig{Disabled: true}); err != nil {
			t.Fatalf("放入规则的覆盖: %v", err)
		}
		if err := st.PutFamilyModels("qwen", []string{"acme-chat*"}); err != nil {
			t.Fatalf("放入家族的模型: %v", err)
		}
	})
	h := New(testOptions(sv)).Handler()

	var got rulesBody
	decodeJSON(t, get(t, h, rulesPath), &got)
	byID := map[string]ruleInfo{}
	for _, r := range got.Rules {
		byID[r.ID] = r
	}
	if r := byID["system-first"]; r.Enabled || !r.Configured {
		t.Errorf("被关闭的规则应显示为未启用、配置里写过: %+v", r)
	}
	if r := byID["merge-same-role"]; !r.Enabled || !r.Configured || !reflect.DeepEqual(r.Models, []string{"acme-*"}) || !reflect.DeepEqual(r.Except, []string{"acme-v1"}) {
		t.Errorf("应带上配置里的追加和排除: %+v", r)
	}
	if r := byID["developer-to-system"]; r.Configured {
		t.Errorf("配置里没写的规则不应显示为改写过: %+v", r)
	}
	for _, f := range got.Families {
		if f.ID == "qwen" && (!reflect.DeepEqual(f.Custom, []string{"acme-chat*"}) || !reflect.DeepEqual(f.Rules, []string{"developer-to-system"})) {
			t.Errorf("qwen 家族应带上归进来的模型，并且因为 system-first 被关闭，只剩一条规则: %+v", f)
		}
	}

	// 归到 qwen 名下的模型：不置顶 system（规则关了），但配置把它追加进了合并规则
	rec := postPreview(t, h, `{"model":"acme-chat-v9","messages":[{"role":"user","content":"一"},{"role":"system","content":"指令"},{"role":"user","content":"二"}]}`)
	var preview rulesPreview
	decodeJSON(t, rec, &preview)
	if preview.Family != "qwen" || preview.After != "user, system, user" || len(preview.Changes) != 0 {
		t.Errorf("acme-chat-v9 的转换结果不符合预期: %d %+v", rec.Code, preview)
	}
	// 被排除的模型不合并连续的同角色消息；其余 acme-* 会合并
	decodeJSON(t, postPreview(t, h, `{"model":"acme-v1","messages":[{"role":"user","content":"一"},{"role":"user","content":"二"}]}`), &preview)
	if preview.After != "user, user" || len(preview.Changes) != 0 {
		t.Errorf("except 里的模型不应合并: %+v", preview)
	}
	decodeJSON(t, postPreview(t, h, `{"model":"acme-v2","messages":[{"role":"user","content":"一"},{"role":"user","content":"二"}]}`), &preview)
	if preview.After != "user" || len(preview.Changes) != 1 {
		t.Errorf("models 里的模型应合并: %+v", preview)
	}
}

func TestRulesPreview(t *testing.T) {
	t.Run("按模型家族应用规则", func(t *testing.T) {
		f := newFakeOllama(t)
		h := newProxyServer(t, f).Handler()
		body := `{"model":"gemma3:4b","messages":[{"role":"user","content":"一"},{"role":"system","content":"指令"},{"role":"user","content":"二"}]}`

		rec := postPreview(t, h, body)

		var got rulesPreview
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("状态码 = %d，期望 200 的 JSON；响应: %s（%v）", rec.Code, rec.Body, err)
		}
		if got.Model != "gemma3:4b" || got.Family != "gemma" || got.Upstream != "fake" {
			t.Errorf("模型、家族、上游不符合预期: %+v", got)
		}
		if got.Before != "user, system, user" || got.After != "system, user" {
			t.Errorf("转换前后的角色序列不符合预期: %q → %q", got.Before, got.After)
		}
		if len(got.Messages) != 2 || got.Messages[0].Role != "system" || got.Messages[0].Content != "指令" ||
			got.Messages[1].Role != "user" || got.Messages[1].Content != "一\n\n二" {
			t.Errorf("转换之后的消息不符合预期: %+v", got.Messages)
		}
		var ids []string
		for _, c := range got.Changes {
			ids = append(ids, c.Rule)
			if c.Detail == "" {
				t.Errorf("改动 %s 缺少说明", c.Rule)
			}
		}
		if !reflect.DeepEqual(ids, []string{"system-first", "merge-same-role"}) {
			t.Errorf("命中的规则 = %v", ids)
		}

		// 试一试不调用上游，也不留转换记录
		if f.request() != nil {
			t.Error("试一试不应调用上游")
		}
		if got := get(t, h, rulesRecordsPath); strings.Contains(got.Body.String(), `"requestId"`) {
			t.Errorf("试一试不应留下转换记录: %s", got.Body)
		}
	})

	t.Run("带工具调用和工具结果的消息", func(t *testing.T) {
		h := newProxyServer(t, newFakeOllama(t)).Handler()
		// 这一家要求角色交替：开头的两条 user 消息合并，工具调用和工具结果原样保留
		body := `{"model":"mistral-nemo","messages":[
			{"role":"user","content":"巴黎的天气"},{"role":"user","content":"东京的呢"},
			{"role":"assistant","content":null,"tool_calls":[
				{"id":"call_a","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Paris\"}"}},
				{"id":"call_b","type":"function","function":{"name":"get_time","arguments":"{}"}}]},
			{"role":"tool","content":"12 点","tool_call_id":"call_b"},
			{"role":"tool","content":"晴","tool_call_id":"call_a"}]}`

		var got rulesPreview
		decodeJSON(t, postPreview(t, h, body), &got)

		want := []previewMessage{
			{Role: "user", Content: "巴黎的天气\n\n东京的呢"},
			{Role: "assistant", ToolCalls: []previewToolCall{
				{Name: "get_weather", Arguments: `{"city":"Paris"}`},
				{Name: "get_time", Arguments: "{}"},
			}},
			{Role: "tool", Content: "12 点", ToolName: "get_time"},
			{Role: "tool", Content: "晴", ToolName: "get_weather"},
		}
		if got.After != "user, assistant, tool, tool" || !reflect.DeepEqual(got.Messages, want) {
			t.Errorf("转换之后的消息不符合预期:\n实际 %q → %+v\n期望 user, assistant, tool, tool → %+v", got.After, got.Messages, want)
		}
	})

	t.Run("没有配置上游也能试", func(t *testing.T) {
		h := New(Options{Config: config.Default(), Logger: newDiscardLogger(), Web: testWeb}).Handler()

		rec := postPreview(t, h, `{"model":"qwen2.5:7b","messages":[{"role":"user","content":"你好"},{"role":"system","content":"指令"}]}`)

		var got rulesPreview
		decodeJSON(t, rec, &got)
		if rec.Code != http.StatusOK || got.Upstream != "" || got.Family != "qwen" || got.After != "system, user" || len(got.Changes) != 1 {
			t.Errorf("没有上游时也应照常转换，实际 %d %+v", rec.Code, got)
		}
	})

	t.Run("请求体有问题", func(t *testing.T) {
		h := newProxyServer(t, newFakeOllama(t)).Handler()
		tests := []struct {
			name   string
			body   string
			status int
			inText string
		}{
			{"不是 JSON", `{model: m}`, http.StatusBadRequest, "不是合法的 JSON"},
			{"没有 model", `{"messages":[{"role":"user","content":"hi"}]}`, http.StatusBadRequest, "必须提供 model"},
			{"没有 messages", `{"model":"m"}`, http.StatusBadRequest, "必须提供 messages"},
			{"消息没有 role：说明是第几条", `{"model":"m","messages":[{"role":"user","content":"hi"},{"content":"hi"}]}`, http.StatusBadRequest, "messages[1].role: 消息必须有 role"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				rec := postPreview(t, h, tt.body)

				var body errorBody
				decodeJSON(t, rec, &body)
				// 管理接口的错误格式是 { "error": "说明" }
				if rec.Code != tt.status || !strings.Contains(body.Message, tt.inText) {
					t.Errorf("状态码 = %d，期望 %d；响应: %s", rec.Code, tt.status, rec.Body)
				}
				if strings.Contains(rec.Body.String(), `"error":{`) {
					t.Errorf("管理接口的错误应是一个字符串，不是对象: %s", rec.Body)
				}
			})
		}
	})

	t.Run("请求体太大", func(t *testing.T) {
		h := newProxyServer(t, newFakeOllama(t)).Handler()

		rec := postPreview(t, h, `{"model":"m","messages":[{"role":"user","content":"`+strings.Repeat("a", maxRulesPreviewBody)+`"}]}`)

		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("状态码 = %d，期望 413；响应: %.120s", rec.Code, rec.Body)
		}
	})
}

// 每个对话请求留一条转换记录，请求 ID 和响应头里的一致；试一试不留。
func TestRulesRecords(t *testing.T) {
	s := newProxyServer(t, newFakeOllama(t))
	h := s.Handler()

	chat := postChat(t, h, chatBody) // system 在靠后的位置，会被置顶
	requestID := chat.Header().Get("X-Request-Id")
	postChat(t, h, `{"model":"qwen2.5:7b","messages":[{"role":"user","content":"已经规范"}]}`)
	postPreview(t, h, chatBody)

	rec := get(t, h, rulesRecordsPath)
	var got struct {
		Records []rulesRecord `json:"records"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("状态码 = %d，期望 200 的 JSON；响应: %s（%v）", rec.Code, rec.Body, err)
	}
	if len(got.Records) != 2 {
		t.Fatalf("应只有 2 条记录（试一试不留），实际 %d: %s", len(got.Records), rec.Body)
	}

	// 最新的在前
	second, first := got.Records[0], got.Records[1]
	if first.RequestID != requestID || first.Time.IsZero() || first.Model != "qwen2.5:7b" || first.Family != "qwen" || first.Upstream != "fake" ||
		first.Before != "user, system" || first.After != "system, user" || len(first.Changes) != 1 || first.Changes[0].Rule != "system-first" {
		t.Errorf("第一条记录不符合预期: %+v", first)
	}
	if second.Before != "user" || second.After != "user" || second.Changes == nil || len(second.Changes) != 0 {
		t.Errorf("没有改动的请求也应留一条记录，改动是空数组: %+v", second)
	}
	if strings.Contains(rec.Body.String(), "你好") || strings.Contains(rec.Body.String(), "指令") {
		t.Errorf("转换记录里不应出现消息内容: %s", rec.Body)
	}
}

// 规则、试一试、转换记录都是管理接口：启用了登录之后必须登录。
func TestRules_RequireLogin(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("secret-密码"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("生成密码哈希: %v", err)
	}
	sv := newSettings(t, func(st *store.Store) {
		if _, err := st.InsertUpstream(newFakeOllama(t).upstream()); err != nil {
			t.Fatalf("放入上游: %v", err)
		}
		if _, err := st.InsertUser(auth.User{Username: "alice", PasswordHash: string(hash)}); err != nil {
			t.Fatalf("放入账号: %v", err)
		}
	})
	h := New(testOptions(sv)).Handler()

	requests := []struct {
		method, target string
	}{
		{http.MethodGet, rulesPath},
		{http.MethodGet, rulesRecordsPath},
		{http.MethodPost, rulesPreviewPath},
	}
	for _, r := range requests {
		rec := send(t, h, r.method, r.target, chatBody, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s 没有登录时应回 401，实际 %d %s", r.method, r.target, rec.Code, rec.Body)
		}
	}

	// 登录之后照常可用
	login := send(t, h, http.MethodPost, "/api/auth/login", `{"username":"alice","password":"secret-密码"}`, map[string]string{"Content-Type": "application/json"})
	if login.Code != http.StatusOK {
		t.Fatalf("登录失败: %d %s", login.Code, login.Body)
	}
	var cookie string
	for _, c := range login.Result().Cookies() {
		if c.Name == sessionCookie {
			cookie = c.String()
		}
	}
	if cookie == "" {
		t.Fatalf("登录成功时应下发会话 Cookie: %s", login.Body)
	}
	for _, r := range requests {
		if rec := send(t, h, r.method, r.target, chatBody, map[string]string{"Cookie": cookie}); rec.Code != http.StatusOK {
			t.Errorf("%s %s 登录后应可用，实际 %d %s", r.method, r.target, rec.Code, rec.Body)
		}
	}
}
