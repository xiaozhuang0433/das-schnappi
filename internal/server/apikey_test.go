package server

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
	"golang.org/x/crypto/bcrypt"
)

// newTestKey 生成一个密钥，返回明文和写进配置用的那一项。
func newTestKey(t *testing.T, name string) (string, auth.APIKey) {
	t.Helper()
	key, cfg, err := auth.NewAPIKey(name)
	if err != nil {
		t.Fatalf("NewAPIKey() 报错: %v", err)
	}
	return key, cfg
}

// newKeyedServer 搭一个启用了密钥校验的服务实例：上游指向 f，访问日志写进 logs（不需要看日志时传 nil）。
// 密钥直接放进数据库，和「在控制台里创建密钥」殊途同归。
func newKeyedServer(t *testing.T, f *chatOllama, logs *bytes.Buffer, keys ...auth.APIKey) *Server {
	t.Helper()
	if logs == nil {
		logs = &bytes.Buffer{}
	}
	sv := newSettings(t, func(st *store.Store) {
		for _, k := range keys {
			if _, err := st.InsertAPIKey(k); err != nil {
				t.Fatalf("放入密钥: %v", err)
			}
		}
		if f != nil {
			if _, err := st.InsertUpstream(f.upstream()); err != nil {
				t.Fatalf("放入上游: %v", err)
			}
		}
	})
	opts := testOptions(sv)
	opts.Logger = slog.New(slog.NewTextHandler(logs, nil))
	return New(opts)
}

// send 发一个带指定请求头的请求并返回响应。
func send(t *testing.T, h http.Handler, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// chatError 是对话接口的错误体。
type chatError struct {
	Error struct {
		Message string  `json:"message"`
		Type    string  `json:"type"`
		Param   *string `json:"param"`
		Code    *string `json:"code"`
	} `json:"error"`
}

// wantUnauthorized 检查响应是不是一个符合预期的 401：OpenAI 的错误格式、带 WWW-Authenticate，说明里包含 inText。
// code 为空串时期望 code 是 null。
func wantUnauthorized(t *testing.T, rec *httptest.ResponseRecorder, code, inText string) {
	t.Helper()
	var got chatError
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusUnauthorized {
		t.Fatalf("状态码 = %d，期望 401 的 JSON 错误；响应: %s（%v）", rec.Code, rec.Body, err)
	}
	if got.Error.Type != "invalid_request_error" || !strings.Contains(got.Error.Message, inText) {
		t.Errorf("错误不符合预期: %s", rec.Body)
	}
	if got.Error.Param != nil {
		t.Errorf("param 应为 null: %s", rec.Body)
	}
	if (got.Error.Code == nil) != (code == "") || (code != "" && *got.Error.Code != code) {
		t.Errorf("code 应为 %q: %s", code, rec.Body)
	}
	if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q，期望 Bearer", got)
	}
}

// 没有配置密钥时不启用校验：不带 Authorization 也能调用。
func TestAPIKey_NotConfigured(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	if rec := postChat(t, h, chatBody); rec.Code != http.StatusOK {
		t.Errorf("没有配置密钥时对话接口不应要求密钥，实际 %d %s", rec.Code, rec.Body)
	}
	if rec := get(t, h, modelsPath); rec.Code != http.StatusOK {
		t.Errorf("没有配置密钥时模型列表不应要求密钥，实际 %d %s", rec.Code, rec.Body)
	}
}

// 配置了密钥之后，/v1/ 下的请求必须带着其中之一。
func TestAPIKey_Required(t *testing.T) {
	key, cfg := newTestKey(t, "laptop")
	h := newKeyedServer(t, newFakeOllama(t), nil, cfg).Handler()

	tests := []struct {
		name    string
		method  string
		target  string
		headers map[string]string
		// 期望的 error.code，空串表示 null
		code   string
		inText string
	}{
		{
			name: "没有带 Authorization", method: http.MethodPost, target: chatCompletionsPath,
			code: "", inText: "没有提供调用密钥",
		},
		{
			name: "密钥不对", method: http.MethodPost, target: chatCompletionsPath,
			headers: map[string]string{"Authorization": "Bearer sk-0123456789abcdef0123456789abcdef0123456789abcdef01234567"},
			code:    "invalid_api_key", inText: "调用密钥不对",
		},
		{
			name: "差一个字符", method: http.MethodPost, target: chatCompletionsPath,
			headers: map[string]string{"Authorization": "Bearer " + wrongKey(key)},
			code:    "invalid_api_key", inText: "调用密钥不对",
		},
		{
			name: "只有前缀没有密钥", method: http.MethodPost, target: chatCompletionsPath,
			headers: map[string]string{"Authorization": "Bearer sk-"},
			code:    "invalid_api_key", inText: "调用密钥不对",
		},
		{
			name: "带了 Authorization 但没写 Bearer", method: http.MethodPost, target: chatCompletionsPath,
			headers: map[string]string{"Authorization": key},
			code:    "", inText: "写法不对",
		},
		{
			name: "用了别的方案", method: http.MethodPost, target: chatCompletionsPath,
			headers: map[string]string{"Authorization": "Basic " + key},
			code:    "", inText: "写法不对",
		},
		{
			name: "写了 Bearer 但后面没有密钥", method: http.MethodPost, target: chatCompletionsPath,
			headers: map[string]string{"Authorization": "Bearer "},
			code:    "", inText: "写法不对",
		},
		{
			name: "密钥放在别的请求头里", method: http.MethodPost, target: chatCompletionsPath,
			headers: map[string]string{"X-Api-Key": key},
			code:    "", inText: "没有提供调用密钥",
		},
		{
			name: "密钥放在地址里", method: http.MethodGet, target: modelsPath + "?api_key=" + key,
			code: "", inText: "没有提供调用密钥",
		},
		{
			name: "模型列表同样要密钥", method: http.MethodGet, target: modelsPath,
			code: "", inText: "没有提供调用密钥",
		},
		{
			name: "没登记的接口也先校验", method: http.MethodPost, target: "/v1/nope",
			code: "", inText: "没有提供调用密钥",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := send(t, h, tt.method, tt.target, chatBody, tt.headers)

			wantUnauthorized(t, rec, tt.code, tt.inText)
		})
	}
}

// wrongKey 把密钥的最后一个字符换掉，得到一个不正确的密钥。
func wrongKey(key string) string {
	last := key[len(key)-1]
	if last == '0' {
		return key[:len(key)-1] + "1"
	}
	return key[:len(key)-1] + "0"
}

// 带着有效的密钥就能调用，访问日志里记下用的是哪个密钥。
func TestAPIKey_Accepted(t *testing.T) {
	laptop, cfgLaptop := newTestKey(t, "laptop")
	ci, cfgCI := newTestKey(t, "ci")
	var logs bytes.Buffer
	h := newKeyedServer(t, newFakeOllama(t), &logs, cfgLaptop, cfgCI).Handler()

	tests := []struct {
		name   string
		method string
		target string
		body   string
		header string
		caller string
	}{
		{name: "对话", method: http.MethodPost, target: chatCompletionsPath, body: chatBody, header: "Bearer " + laptop, caller: "laptop"},
		{name: "模型列表", method: http.MethodGet, target: modelsPath, header: "Bearer " + ci, caller: "ci"},
		{name: "方案名小写", method: http.MethodPost, target: chatCompletionsPath, body: chatBody, header: "bearer " + laptop, caller: "laptop"},
		{name: "方案名大写", method: http.MethodPost, target: chatCompletionsPath, body: chatBody, header: "BEARER " + laptop, caller: "laptop"},
		{name: "方案名和密钥之间多一个空格", method: http.MethodPost, target: chatCompletionsPath, body: chatBody, header: "Bearer  " + laptop, caller: "laptop"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			logs.Reset()
			rec := send(t, h, tt.method, tt.target, tt.body, map[string]string{"Authorization": tt.header})

			if rec.Code != http.StatusOK {
				t.Fatalf("状态码 = %d，期望 200；响应: %s", rec.Code, rec.Body)
			}
			// 日志里记的是密钥的名称，不是密钥本身
			line := logs.String()
			for _, want := range []string{"status=200", "caller=" + tt.caller} {
				if !strings.Contains(line, want) {
					t.Errorf("访问日志应包含 %q，实际: %s", want, line)
				}
			}
			if strings.Contains(line, laptop) || strings.Contains(line, ci) {
				t.Errorf("访问日志里不应出现密钥本身: %s", line)
			}
		})
	}
}

// 没通过校验的请求同样不能把密钥写进日志。
func TestAPIKey_RejectedKeyIsNotLogged(t *testing.T) {
	key, cfg := newTestKey(t, "laptop")
	var logs bytes.Buffer
	h := newKeyedServer(t, newFakeOllama(t), &logs, cfg).Handler()

	send(t, h, http.MethodPost, chatCompletionsPath, chatBody, map[string]string{"Authorization": "Bearer " + wrongKey(key)})

	line := logs.String()
	if !strings.Contains(line, "status=401") {
		t.Errorf("被拒绝的请求应有访问日志，实际: %s", line)
	}
	if strings.Contains(line, wrongKey(key)) || strings.Contains(line, "caller=") {
		t.Errorf("被拒绝的请求的日志里不应出现密钥和密钥名称: %s", line)
	}
}

// 密钥只管 /v1/：其余的接口照旧，不会因为配置了密钥而要求带上。
func TestAPIKey_OnlyGuardsTheDataPlane(t *testing.T) {
	_, cfg := newTestKey(t, "laptop")
	h := newKeyedServer(t, newFakeOllama(t), nil, cfg).Handler()

	for _, target := range []string{healthPath, "/api/auth/session", systemInfoPath, "/", "/favicon.svg"} {
		if rec := get(t, h, target); rec.Code != http.StatusOK {
			t.Errorf("GET %s 不应要求密钥，实际 %d %s", target, rec.Code, rec.Body)
		}
	}
}

// 控制台的登录和调用密钥是两套鉴权，互相不能代替：登录会话不能用来调对话接口，密钥也不能用来访问管理接口。
func TestAPIKey_AndConsoleLoginAreSeparate(t *testing.T) {
	key, cfg := newTestKey(t, "laptop")
	hash, err := bcrypt.GenerateFromPassword([]byte("secret-密码"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("生成密码哈希: %v", err)
	}
	sv := newSettings(t, func(st *store.Store) {
		if _, err := st.InsertAPIKey(cfg); err != nil {
			t.Fatalf("放入密钥: %v", err)
		}
		if _, err := st.InsertUser(auth.User{Username: "alice", PasswordHash: string(hash)}); err != nil {
			t.Fatalf("放入账号: %v", err)
		}
	})
	h := New(testOptions(sv)).Handler()

	// 登录拿到会话
	rec := send(t, h, http.MethodPost, "/api/auth/login", `{"username":"alice","password":"secret-密码"}`, map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusOK {
		t.Fatalf("登录失败: %d %s", rec.Code, rec.Body)
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatalf("登录成功时应下发会话 Cookie，实际: %s", rec.Body)
	}

	// 只带会话、不带密钥：对话接口不认
	rec = send(t, h, http.MethodPost, chatCompletionsPath, chatBody, map[string]string{"Cookie": cookie.String()})
	wantUnauthorized(t, rec, "", "没有提供调用密钥")

	// 只带密钥、不带会话：管理接口不认
	rec = send(t, h, http.MethodGet, systemInfoPath, "", map[string]string{"Authorization": "Bearer " + key})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("带着密钥访问管理接口应回 401，实际 %d %s", rec.Code, rec.Body)
	}
}

// 请求本身有问题时，先校验密钥再解析请求体：没带密钥的请求拿不到 400。
func TestAPIKey_CheckedBeforeParsingTheBody(t *testing.T) {
	_, cfg := newTestKey(t, "laptop")
	h := newKeyedServer(t, newFakeOllama(t), nil, cfg).Handler()

	rec := send(t, h, http.MethodPost, chatCompletionsPath, `{model: m}`, nil)

	wantUnauthorized(t, rec, "", "没有提供调用密钥")
}

// 系统信息里带上配置了的密钥个数，概览页据此提示「没有启用密钥」。
func TestSystemInfo_IncludesAPIKeyCount(t *testing.T) {
	t.Run("没有配置", func(t *testing.T) {
		var info systemInfo
		decodeJSON(t, get(t, newServer(newDiscardLogger()).Handler(), systemInfoPath), &info)
		if info.APIKeys != 0 {
			t.Errorf("apiKeys = %d，期望 0", info.APIKeys)
		}
	})
	t.Run("配置了两个", func(t *testing.T) {
		_, first := newTestKey(t, "laptop")
		_, second := newTestKey(t, "ci")
		s := newKeyedServer(t, newFakeOllama(t), nil, first, second)

		var info systemInfo
		decodeJSON(t, get(t, s.Handler(), systemInfoPath), &info)
		if info.APIKeys != 2 {
			t.Errorf("apiKeys = %d，期望 2", info.APIKeys)
		}
	})
}
