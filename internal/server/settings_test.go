package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/settings"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// 在控制台里管理配置的接口：登录账号、调用密钥、上游、转换规则的覆盖。
// 共同的要求有两个。一是改完立即生效：下面每个用例都接着发一个转发的请求来确认。
// 二是要登录、拒绝跨站的写请求（TestManagement_RequiresLogin）。

// jsonHeaders 声明请求体是 JSON。send 不替调用方设 Content-Type。
var jsonHeaders = map[string]string{"Content-Type": "application/json"}

// loginAsUser 用账号密码登录，返回之后的请求要带的请求头（里面是会话 Cookie）。
func loginAsUser(t *testing.T, h http.Handler, username, password string) map[string]string {
	t.Helper()
	rec := postJSON(t, h, "/api/auth/login", fmt.Sprintf(`{"username":%q,"password":%q}`, username, password), nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("以 %s 登录失败: %d %s", username, rec.Code, rec.Body)
	}
	return map[string]string{"Cookie": sessionCookieOf(t, rec).String()}
}

// canLogin 报告用这组账号密码现在能不能登录。
func canLogin(t *testing.T, h http.Handler, username, password string) bool {
	t.Helper()
	rec := postJSON(t, h, "/api/auth/login", fmt.Sprintf(`{"username":%q,"password":%q}`, username, password), nil)
	return rec.Code == http.StatusOK
}

// withHeaders 返回 base 的副本，再加上额外的请求头。
func withHeaders(base map[string]string, extra map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(extra))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// loggedInHandler 搭一个启用了登录的服务实例（唯一的账号是 alice，密码是 testPassword），prepare 用来摆好别的配置。
// 返回处理链和 alice 登录后要带的请求头。
func loggedInHandler(t *testing.T, prepare func(st *store.Store)) (http.Handler, map[string]string) {
	t.Helper()
	h := handlerWith(t, func(st *store.Store) {
		if _, err := st.InsertUser(auth.User{Username: "alice", PasswordHash: testHash(t, testPassword)}); err != nil {
			t.Fatalf("放入账号: %v", err)
		}
		if prepare != nil {
			prepare(st)
		}
	}, nil)
	return h, loginAsUser(t, h, "alice", testPassword)
}

// handlerWith 搭一个服务实例的处理链：运行时配置存在临时数据库里，prepare 在它生效之前直接往数据库里摆东西；
// logs 不是 nil 时把日志写进去。
func handlerWith(t *testing.T, prepare func(st *store.Store), logs *bytes.Buffer) http.Handler {
	t.Helper()
	logger := newDiscardLogger()
	if logs != nil {
		logger = slog.New(slog.NewTextHandler(logs, nil))
	}
	// 改动配置的日志由运行时配置自己来记，所以它和 HTTP 服务共用同一个 logger
	return New(testOptions(newSettingsLogged(t, logger, prepare))).Handler()
}

// wantStatus 检查状态码。
func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, status int) {
	t.Helper()
	if rec.Code != status {
		t.Errorf("状态码 = %d，期望 %d；响应: %s", rec.Code, status, rec.Body)
	}
}

// wantError 检查响应是一个带 status 的错误响应，说明里包含 inText。
func wantError(t *testing.T, rec *httptest.ResponseRecorder, status int, inText string) {
	t.Helper()
	var got errorBody
	decodeJSON(t, rec, &got)
	if rec.Code != status || !strings.Contains(got.Message, inText) {
		t.Errorf("状态码 = %d，说明 = %q；期望 %d，说明包含 %q", rec.Code, got.Message, status, inText)
	}
}

// upstreamBody 拼出添加、修改上游的请求体。
func upstreamBody(id, name, baseURL string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"type":"ollama","baseUrl":%q}`, id, name, baseURL)
}

// put 发一个 JSON 的 PUT 请求。
func put(t *testing.T, h http.Handler, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return send(t, h, http.MethodPut, target, body, withHeaders(headers, jsonHeaders))
}

// upstreamIDs 返回上游列表里的 id，按排列的先后。
func upstreamIDs(t *testing.T, h http.Handler, headers map[string]string) []string {
	t.Helper()
	var list []upstreamInfo
	decodeJSON(t, send(t, h, http.MethodGet, upstreamsPath, "", headers), &list)
	var ids []string
	for _, u := range list {
		ids = append(ids, u.ID)
	}
	return ids
}

// rulesByID 返回规则列表，按 id 索引。
func rulesByID(t *testing.T, h http.Handler) map[string]ruleInfo {
	t.Helper()
	var got rulesBody
	decodeJSON(t, get(t, h, rulesPath), &got)
	byID := make(map[string]ruleInfo, len(got.Rules))
	for _, r := range got.Rules {
		byID[r.ID] = r
	}
	return byID
}

// previewFamily 返回一个模型在「试一试」里被认作哪个家族；认不出来时是空串。
func previewFamily(t *testing.T, h http.Handler, model string) string {
	t.Helper()
	var preview rulesPreview
	decodeJSON(t, postPreview(t, h, `{"model":"`+model+`","messages":[{"role":"user","content":"你好"}]}`), &preview)
	return preview.Family
}

// messageRoles 返回发给上游的一串消息的角色，用逗号连起来（如 "system, user"）；messages 不是消息列表时返回空串。
func messageRoles(messages any) string {
	list, ok := messages.([]any)
	if !ok {
		return ""
	}
	var roles []string
	for _, item := range list {
		if message, ok := item.(map[string]any); ok {
			roles = append(roles, fmt.Sprint(message["role"]))
		}
	}
	return strings.Join(roles, ", ")
}

// ---------- 第一次启动 ----------

// 网关还没有任何账号时控制台不需要登录。要创建第一个账号，得给出启动日志里的设置码。
func TestSetup(t *testing.T) {
	sv := newSettings(t, nil)
	h := New(testOptions(sv)).Handler()
	code, err := sv.SetupCode()
	if err != nil || code == "" {
		t.Fatalf("SetupCode() = %q（%v），期望一个设置码", code, err)
	}
	setup := func(username, password, code string) *httptest.ResponseRecorder {
		t.Helper()
		return postJSON(t, h, "/api/auth/setup", fmt.Sprintf(`{"username":%q,"password":%q,"code":%q}`, username, password, code), nil)
	}

	// 还没有账号：登录是关着的，管理接口不需要登录
	var state sessionState
	rec := get(t, h, "/api/auth/session")
	decodeJSON(t, rec, &state)
	if rec.Code != http.StatusOK || state.Enabled {
		t.Errorf("还没有账号时应返回 enabled=false，实际 %d %+v", rec.Code, state)
	}
	// 第一个账号不能从账号管理接口建：那样就用不着设置码了
	wantError(t, postJSON(t, h, usersPath, `{"username":"mallory","password":"`+testPassword+`"}`, nil), http.StatusBadRequest, "设置码")

	wantError(t, setup("alice", testPassword, "ABCD-EFGH"), http.StatusUnauthorized, "设置码不对")
	wantError(t, setup("alice", testPassword, code[:3]), http.StatusUnauthorized, "设置码不对")
	// 设置码对了但取值有问题：说明原因，不建账号
	wantError(t, setup("alice", "123", code), http.StatusBadRequest, "密码至少")
	wantError(t, setup("bad name", testPassword, code), http.StatusBadRequest, "账号只能由")
	wantError(t, postJSON(t, h, "/api/auth/setup", `{"username":}`, nil), http.StatusBadRequest, "JSON")
	if !sv.NeedsSetup() {
		t.Error("出错时不应创建账号")
	}

	// 设置码不分大小写、不看横线和空格；建好之后直接登录
	typed := strings.ToLower(strings.ReplaceAll(code, "-", " "))
	rec = setup(" alice ", testPassword, typed)
	if rec.Code != http.StatusOK {
		t.Fatalf("设置码正确时应创建成功，实际 %d %s", rec.Code, rec.Body)
	}
	decodeJSON(t, rec, &state)
	if !state.Enabled || state.Username != "alice" {
		t.Errorf("应返回已登录的状态，实际 %+v", state)
	}
	headers := map[string]string{"Cookie": sessionCookieOf(t, rec).String()}
	if sv.NeedsSetup() {
		t.Error("第一个账号建好之后不应再要求初始化")
	}
	// 这个会话马上就能访问管理接口；没有会话的访问被拦下
	wantStatus(t, send(t, h, http.MethodGet, systemInfoPath, "", headers), http.StatusOK)
	wantStatus(t, get(t, h, systemInfoPath), http.StatusUnauthorized)
	wantStatus(t, get(t, h, "/api/auth/session"), http.StatusUnauthorized)

	// 已经有账号：不能再走初始化，哪怕是原来那个设置码
	wantError(t, setup("mallory", testPassword, code), http.StatusConflict, "已经有登录账号")
}

// 猜设置码：同一个来源错满 5 次之后暂时拒绝，猜对了也不行。
func TestSetup_LocksOutGuessing(t *testing.T) {
	sv := newSettings(t, nil)
	h := New(testOptions(sv)).Handler()
	code, err := sv.SetupCode()
	if err != nil {
		t.Fatalf("SetupCode() 报错: %v", err)
	}
	for range 5 {
		wantError(t, postJSON(t, h, "/api/auth/setup", `{"username":"alice","password":"`+testPassword+`","code":"AAAAAAAA"}`, nil), http.StatusUnauthorized, "设置码不对")
	}
	wantError(t, postJSON(t, h, "/api/auth/setup", fmt.Sprintf(`{"username":"alice","password":%q,"code":%q}`, testPassword, code), nil), http.StatusTooManyRequests, "尝试次数过多")
	if !sv.NeedsSetup() {
		t.Error("被拒绝的尝试不应创建账号")
	}
}

// 没有打开数据库（只在测试里出现）：读到的是空的，改一律报错，不会把改动悄悄丢掉。
func TestManagement_WithoutDatabase(t *testing.T) {
	h := newServer(newDiscardLogger()).Handler()

	for _, target := range []string{upstreamsPath, routesPath, usersPath, apiKeysPath} {
		if rec := get(t, h, target); rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Errorf("没有数据库时 %s 应返回空数组，实际 %d %s", target, rec.Code, rec.Body)
		}
	}
	wantError(t, postJSON(t, h, "/api/auth/setup", `{"username":"a","password":"`+testPassword+`","code":"x"}`, nil), http.StatusServiceUnavailable, "没有打开数据库")
	wantError(t, postJSON(t, h, upstreamsPath, upstreamBody("a", "a", "http://127.0.0.1:11434"), nil), http.StatusServiceUnavailable, "没有打开数据库")
	wantError(t, postJSON(t, h, apiKeysPath, `{"name":"a"}`, nil), http.StatusServiceUnavailable, "没有打开数据库")
	wantError(t, put(t, h, rulesPath+"/system-first", `{"disabled":true}`, nil), http.StatusServiceUnavailable, "没有打开数据库")
	wantError(t, postJSON(t, h, routesPath, addRouteBody("chat", "a"), nil), http.StatusServiceUnavailable, "没有打开数据库")
}

// 数据库出了问题（这里直接把它关掉）：管理接口回 500，出错的细节只进日志，不透给调用方。
func TestManagement_DatabaseFailure(t *testing.T) {
	var logs bytes.Buffer
	var opened *store.Store
	h := handlerWith(t, func(st *store.Store) {
		opened = st
		// 路由的目标要先指向一个有的上游，才会走到写数据库那一步
		if _, err := st.InsertUpstream(upstream.Upstream{ID: "a", Type: upstream.TypeOllama, BaseURL: "http://127.0.0.1:11434"}); err != nil {
			t.Fatalf("放入上游: %v", err)
		}
	}, &logs)
	if opened == nil {
		t.Fatal("没拿到数据库")
	}
	_ = opened.Close()

	for _, target := range []string{upstreamsPath, routesPath, usersPath, apiKeysPath} {
		rec := get(t, h, target)
		wantStatus(t, rec, http.StatusInternalServerError)
		lacksDetails(t, target, rec)
	}
	for _, tt := range []struct{ method, target, body string }{
		{http.MethodPost, upstreamsPath, upstreamBody("b", "b", "http://127.0.0.1:11434")},
		{http.MethodPost, routesPath, addRouteBody("chat", "a")},
		{http.MethodPost, apiKeysPath, `{"name":"a"}`},
		{http.MethodPut, rulesPath + "/system-first", `{"disabled":true}`},
	} {
		rec := send(t, h, tt.method, tt.target, tt.body, jsonHeaders)
		wantStatus(t, rec, http.StatusInternalServerError)
		lacksDetails(t, tt.target, rec)
	}
	if !strings.Contains(logs.String(), "处理配置时出错") {
		t.Errorf("出错的细节应写进日志，实际:\n%s", logs.String())
	}
}

// lacksDetails 检查出错的响应里没有透出内部的细节（驱动的原始报错）。
func lacksDetails(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if strings.Contains(rec.Body.String(), "database is closed") {
		t.Errorf("%s：出错的细节不应透给调用方: %s", what, rec.Body)
	}
}

// 启用了登录之后，管理接口都要登录；浏览器从别的站点发起的写请求一律拒绝。
func TestManagement_RequiresLogin(t *testing.T) {
	h, headers := loggedInHandler(t, func(st *store.Store) {
		_, u := fakeOllama(t)
		if _, err := st.InsertUpstream(u); err != nil {
			t.Fatalf("放入上游: %v", err)
		}
	})

	writes := []struct {
		method, target, body string
	}{
		{http.MethodPut, "/api/auth/password", `{"current":"x","new":"yyyyyy"}`},
		{http.MethodPost, upstreamsPath, upstreamBody("new", "新的", "http://127.0.0.1:11434")},
		{http.MethodPut, upstreamsPath + "/fake-ollama", upstreamBody("fake-ollama", "假 Ollama", "http://127.0.0.1:11434")},
		{http.MethodDelete, upstreamsPath + "/fake-ollama", ""},
		{http.MethodPost, usersPath, `{"username":"bob","password":"bob-密码"}`},
		{http.MethodPut, usersPath + "/alice", `{"password":"new-password"}`},
		{http.MethodDelete, usersPath + "/alice", ""},
		{http.MethodPost, apiKeysPath, `{"name":"laptop"}`},
		{http.MethodDelete, apiKeysPath + "/1", ""},
		{http.MethodPost, routesPath, addRouteBody("chat", "fake-ollama")},
		{http.MethodPut, routesPath + "/chat", `{"targets":[{"upstream":"fake-ollama"}]}`},
		{http.MethodDelete, routesPath + "/chat", ""},
		{http.MethodPut, rulesPath + "/system-first", `{"disabled":true}`},
		{http.MethodPut, rulesPath + "/families/qwen", `{"models":["acme*"]}`},
	}
	for _, w := range writes {
		// 没有登录
		wantStatus(t, send(t, h, w.method, w.target, w.body, jsonHeaders), http.StatusUnauthorized)
		// 登录了，但请求是从别的站点发起的
		wantStatus(t, send(t, h, w.method, w.target, w.body, withHeaders(headers, map[string]string{"Origin": "http://evil.example.net", "Content-Type": "application/json"})), http.StatusForbidden)
	}
	for _, target := range []string{usersPath, apiKeysPath, upstreamsPath, routesPath, routesPath + "/lookup?model=chat", rulesPath} {
		wantStatus(t, get(t, h, target), http.StatusUnauthorized)
	}
	// 一项都没改成
	if got := upstreamIDs(t, h, headers); !reflect.DeepEqual(got, []string{"fake-ollama"}) {
		t.Errorf("被拒绝的请求不应改动配置，上游 = %v", got)
	}
}

// ---------- 登录账号 ----------

// 登录之后改自己的密码：要给出现在的密码。改完立即生效：这个账号在别处的登录失效，当前会话保留。
func TestChangePassword(t *testing.T) {
	h, headers := loggedInHandler(t, nil)
	elsewhere := loginAsUser(t, h, "alice", testPassword)

	change := func(body string, who map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		return send(t, h, http.MethodPut, "/api/auth/password", body, withHeaders(who, jsonHeaders))
	}

	// 现在的密码不对
	wantError(t, change(`{"current":"错的密码","new":"brand-new-password"}`, headers), http.StatusUnauthorized, "现在的密码不对")
	// 新密码不合规、请求体里带了不认识的字段
	wantError(t, change(`{"current":"`+testPassword+`","new":"123"}`, headers), http.StatusBadRequest, "密码至少")
	wantError(t, change(`{"current":"`+testPassword+`","new":"brand-new-password","extra":1}`, headers), http.StatusBadRequest, "JSON")

	wantStatus(t, change(`{"current":"`+testPassword+`","new":"brand-new-password"}`, headers), http.StatusOK)
	if canLogin(t, h, "alice", testPassword) {
		t.Error("旧密码不应再能登录")
	}
	if !canLogin(t, h, "alice", "brand-new-password") {
		t.Error("新密码应当马上能登录")
	}
	// 当前会话保留；在别处登录的那个失效
	wantStatus(t, send(t, h, http.MethodGet, systemInfoPath, "", headers), http.StatusOK)
	wantStatus(t, send(t, h, http.MethodGet, systemInfoPath, "", elsewhere), http.StatusUnauthorized)

	// 没有登录的人不能改
	wantStatus(t, change(`{"current":"x","new":"brand-new-password"}`, nil), http.StatusUnauthorized)
}

// 账号的管理：列表、添加、重置密码、删除。最后一个账号不能删。
func TestUserManagement(t *testing.T) {
	h, headers := loggedInHandler(t, nil)

	t.Run("列表", func(t *testing.T) {
		rec := send(t, h, http.MethodGet, usersPath, "", headers)
		var list []userInfo
		decodeJSON(t, rec, &list)
		if rec.Code != http.StatusOK || len(list) != 1 || list[0].Username != "alice" || list[0].CreatedAt.IsZero() {
			t.Errorf("账号列表不符合预期: %d %+v", rec.Code, list)
		}
		// 密码不在里面，连哈希也不在。字段名是前端要用的，写死下来
		if body := rec.Body.String(); strings.Contains(body, testPassword) || strings.Contains(body, "$2") ||
			!strings.Contains(body, `"createdAt":`) || !strings.Contains(body, `"updatedAt":`) {
			t.Errorf("账号列表里不应出现密码，并应带上创建和修改的时间: %s", body)
		}
	})

	t.Run("添加之后马上能登录", func(t *testing.T) {
		wantStatus(t, postJSON(t, h, usersPath, `{"username":"bob","password":"bob-密码"}`, headers), http.StatusOK)
		if !canLogin(t, h, "bob", "bob-密码") {
			t.Error("新账号应当马上能登录")
		}
	})

	t.Run("取值有问题或重复", func(t *testing.T) {
		for _, tt := range []struct {
			body   string
			status int
			inText string
		}{
			{`{"username":"bob","password":"another-pass"}`, http.StatusConflict, `账号 "bob" 已经存在`},
			{`{"username":"bad name","password":"another-pass"}`, http.StatusBadRequest, "账号只能由"},
			{`{"username":"carol","password":"123"}`, http.StatusBadRequest, "密码至少"},
		} {
			wantError(t, postJSON(t, h, usersPath, tt.body, headers), tt.status, tt.inText)
		}
	})

	t.Run("重置密码", func(t *testing.T) {
		bob := loginAsUser(t, h, "bob", "bob-密码")
		wantStatus(t, put(t, h, usersPath+"/bob", `{"password":"reset-password"}`, headers), http.StatusOK)
		if canLogin(t, h, "bob", "bob-密码") {
			t.Error("旧密码不应再能登录")
		}
		if !canLogin(t, h, "bob", "reset-password") {
			t.Error("重置后的密码应当马上能登录")
		}
		// bob 原来的会话随之失效
		wantStatus(t, send(t, h, http.MethodGet, systemInfoPath, "", bob), http.StatusUnauthorized)
		wantError(t, put(t, h, usersPath+"/ghost", `{"password":"reset-password"}`, headers), http.StatusNotFound, "账号不存在")
		// 重置的是自己：当前的会话保留
		wantStatus(t, put(t, h, usersPath+"/alice", `{"password":"alice-新密码"}`, headers), http.StatusOK)
		wantStatus(t, send(t, h, http.MethodGet, systemInfoPath, "", headers), http.StatusOK)
	})

	t.Run("删除", func(t *testing.T) {
		bob := loginAsUser(t, h, "bob", "reset-password")
		wantStatus(t, send(t, h, http.MethodDelete, usersPath+"/bob", "", headers), http.StatusOK)
		wantStatus(t, send(t, h, http.MethodGet, systemInfoPath, "", bob), http.StatusUnauthorized)
		wantError(t, send(t, h, http.MethodDelete, usersPath+"/bob", "", headers), http.StatusNotFound, "账号不存在")
		wantError(t, send(t, h, http.MethodDelete, usersPath+"/alice", "", headers), http.StatusBadRequest, "至少要保留一个账号")
	})
}

// ---------- 调用密钥 ----------

// 调用密钥的管理：创建之后马上能用，删除之后马上失效。密钥本身只在创建的那一次响应里出现。
func TestAPIKeyManagement(t *testing.T) {
	f := newFakeOllama(t)
	h, headers := loggedInHandler(t, func(st *store.Store) {
		if _, err := st.InsertUpstream(f.upstream()); err != nil {
			t.Fatalf("放入上游: %v", err)
		}
	})
	withKey := func(key string) map[string]string {
		return map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + key}
	}

	var created, other createdKey
	rec := postJSON(t, h, apiKeysPath, `{"name":"laptop"}`, headers)
	decodeJSON(t, rec, &created)
	if rec.Code != http.StatusOK {
		t.Fatalf("创建密钥应成功，实际 %d %s", rec.Code, rec.Body)
	}
	// 再建一个：删掉 laptop 之后还剩它，校验仍然开着，才看得出 laptop 已经不能用了
	decodeJSON(t, postJSON(t, h, apiKeysPath, `{"name":"ci"}`, headers), &other)
	if other.Key == "" {
		t.Fatalf("第二个密钥也应创建成功: %+v", other)
	}
	sum := sha256.Sum256([]byte(created.Key))
	if created.ID == 0 || created.Name != "laptop" || created.CreatedAt.IsZero() || !strings.HasPrefix(created.Key, auth.APIKeyPrefix) {
		t.Errorf("创建密钥的响应不符合预期: %+v", created)
	}

	// 有了密钥就启用了校验：不带的请求被拦下，带新密钥的马上能过
	wantUnauthorized(t, postChat(t, h, chatBody), "", "没有提供")
	wantStatus(t, send(t, h, http.MethodPost, chatCompletionsPath, chatBody, withKey(created.Key)), http.StatusOK)

	// 列表里只有名称和时间：没有密钥本身，也没有它的哈希
	rec = send(t, h, http.MethodGet, apiKeysPath, "", headers)
	var list []apiKeyInfo
	decodeJSON(t, rec, &list)
	if rec.Code != http.StatusOK || len(list) != 2 || list[0].ID != created.ID || list[0].Name != "laptop" ||
		list[1].ID != other.ID || list[1].Name != "ci" || list[1].CreatedAt.IsZero() {
		t.Errorf("密钥列表应按创建的先后排列: %d %+v", rec.Code, list)
	}
	for _, secret := range []string{created.Key, other.Key, hex.EncodeToString(sum[:]), "keyHash", "Hash"} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Errorf("列表里不应出现 %q: %s", secret, rec.Body)
		}
	}

	// 名字重复（两头的空白不算数）、名字为空
	wantError(t, postJSON(t, h, apiKeysPath, `{"name":" laptop "}`, headers), http.StatusConflict, `密钥名称 "laptop" 已经存在`)
	wantError(t, postJSON(t, h, apiKeysPath, `{"name":"   "}`, headers), http.StatusBadRequest, "密钥名称不能为空")

	// 删除之后马上失效；另一个密钥不受影响
	id := strconv.FormatInt(created.ID, 10)
	wantStatus(t, send(t, h, http.MethodDelete, apiKeysPath+"/"+id, "", headers), http.StatusOK)
	wantUnauthorized(t, send(t, h, http.MethodPost, chatCompletionsPath, chatBody, withKey(created.Key)), "invalid_api_key", "调用密钥不对")
	wantStatus(t, send(t, h, http.MethodPost, chatCompletionsPath, chatBody, withKey(other.Key)), http.StatusOK)
	if rec := send(t, h, http.MethodGet, systemInfoPath, "", headers); !strings.Contains(rec.Body.String(), `"apiKeys":1`) {
		t.Errorf("系统信息里的密钥个数应跟着变: %s", rec.Body)
	}
	wantError(t, send(t, h, http.MethodDelete, apiKeysPath+"/"+id, "", headers), http.StatusNotFound, "调用密钥不存在")
	wantError(t, send(t, h, http.MethodDelete, apiKeysPath+"/abc", "", headers), http.StatusNotFound, "调用密钥不存在")
	// 最后一个也删掉：回到不校验
	wantStatus(t, send(t, h, http.MethodDelete, apiKeysPath+"/"+strconv.FormatInt(other.ID, 10), "", headers), http.StatusOK)
	wantStatus(t, postChat(t, h, chatBody), http.StatusOK)
	if rec := send(t, h, http.MethodGet, systemInfoPath, "", headers); !strings.Contains(rec.Body.String(), `"apiKeys":0`) {
		t.Errorf("系统信息里的密钥个数应跟着变: %s", rec.Body)
	}
}

// ---------- 上游 ----------

// 空的网关：在控制台里添一个上游，转发的请求立刻有了去处。
func TestUpstreamAddedFromConsole_TakesEffectImmediately(t *testing.T) {
	b := newFakeOllama(t)
	h, headers := loggedInHandler(t, nil)

	wantStatus(t, postChat(t, h, chatBody), http.StatusServiceUnavailable)
	wantStatus(t, postJSON(t, h, upstreamsPath, upstreamBody("only", "唯一的", b.URL), headers), http.StatusOK)
	wantStatus(t, postChat(t, h, chatBody), http.StatusOK)
	if b.request() == nil {
		t.Error("添加上游之后，不重启，转发的请求应马上发给它")
	}
}

// 上游的管理：添加、修改、删除。改完立即生效，转发的请求立刻按新的上游走。
func TestUpstreamManagement(t *testing.T) {
	a := newFakeOllama(t)
	b := newFakeOllama(t)
	h, headers := loggedInHandler(t, func(st *store.Store) {
		if _, err := st.InsertUpstream(a.upstream()); err != nil {
			t.Fatalf("放入上游: %v", err)
		}
	})

	t.Run("列表", func(t *testing.T) {
		rec := send(t, h, http.MethodGet, upstreamsPath, "", headers)
		var list []upstreamInfo
		decodeJSON(t, rec, &list)
		if rec.Code != http.StatusOK || len(list) != 1 || list[0].ID != "fake" || list[0].Name != "假 Ollama" ||
			list[0].Type != "ollama" || list[0].BaseURL != a.URL || list[0].CreatedAt.IsZero() || list[0].UpdatedAt.IsZero() {
			t.Errorf("上游列表不符合预期: %d %+v", rec.Code, list)
		}
		// 字段名是前端要用的，写死下来
		for _, key := range []string{`"createdAt":`, `"updatedAt":`, `"baseUrl":`} {
			if !strings.Contains(rec.Body.String(), key) {
				t.Errorf("上游列表里应有字段 %s: %s", key, rec.Body)
			}
		}
	})

	t.Run("添加", func(t *testing.T) {
		rec := postJSON(t, h, upstreamsPath, upstreamBody("second", "第二个", b.URL), headers)
		var added upstreamInfo
		decodeJSON(t, rec, &added)
		if rec.Code != http.StatusOK || added.ID != "second" || added.Name != "第二个" || added.Type != "ollama" ||
			added.BaseURL != b.URL || added.CreatedAt.IsZero() {
			t.Errorf("添加上游的响应不符合预期: %d %+v", rec.Code, added)
		}
		// 新的排在最后
		if got := upstreamIDs(t, h, headers); !reflect.DeepEqual(got, []string{"fake", "second"}) {
			t.Errorf("添加之后上游 = %v", got)
		}
		// 不重启，新上游马上能探测（探测完成就回 200，连不上也是一种结论）
		wantStatus(t, send(t, h, http.MethodGet, upstreamsPath+"/second/status", "", headers), http.StatusOK)
	})

	t.Run("取值有问题或重复", func(t *testing.T) {
		for _, tt := range []struct {
			body   string
			status int
			inText string
		}{
			{upstreamBody("fake", "重复的 id", "http://127.0.0.1:11434"), http.StatusConflict, `上游 id "fake" 已经存在`},
			{upstreamBody("", "没有 id", "http://127.0.0.1:11434"), http.StatusBadRequest, "id 只能由"},
			{upstreamBody("bad id", "id 里有空格", "http://127.0.0.1:11434"), http.StatusBadRequest, "id 只能由"},
			{`{"id":"x","name":"类型不对","type":"openai","baseUrl":"http://127.0.0.1:11434"}`, http.StatusBadRequest, "type 必须是"},
			{upstreamBody("x", "地址不对", "127.0.0.1:11434"), http.StatusBadRequest, "baseUrl 必须是"},
		} {
			wantError(t, postJSON(t, h, upstreamsPath, tt.body, headers), tt.status, tt.inText)
		}
		// 不是 JSON 请求、请求体写坏了、带了不认识的字段
		wantError(t, send(t, h, http.MethodPost, upstreamsPath, `{"id":"x"}`, headers), http.StatusUnsupportedMediaType, "JSON")
		wantError(t, postJSON(t, h, upstreamsPath, `{"id":}`, headers), http.StatusBadRequest, "JSON")
		wantError(t, postJSON(t, h, upstreamsPath, `{"id":"x","extra":1}`, headers), http.StatusBadRequest, "JSON")
		// 出错时一项都没加上
		if got := upstreamIDs(t, h, headers); !reflect.DeepEqual(got, []string{"fake", "second"}) {
			t.Errorf("出错时不应留下上游，实际 %v", got)
		}
	})

	t.Run("修改之后请求转到新地址", func(t *testing.T) {
		// 请求体里的 id 不用管，以路径里的为准
		rec := put(t, h, upstreamsPath+"/fake", upstreamBody("ignored", "改过名的", b.URL), headers)
		var updated upstreamInfo
		decodeJSON(t, rec, &updated)
		if rec.Code != http.StatusOK || updated.ID != "fake" || updated.Name != "改过名的" || updated.BaseURL != b.URL || updated.UpdatedAt.IsZero() {
			t.Errorf("修改上游的响应不符合预期: %d %+v", rec.Code, updated)
		}
		wantStatus(t, postChat(t, h, chatBody), http.StatusOK)
		if b.request() == nil || a.request() != nil {
			t.Errorf("改了地址之后，转发的请求应马上发到新地址（新地址收到: %v，旧地址收到: %v）", b.request() != nil, a.request() != nil)
		}
		wantError(t, put(t, h, upstreamsPath+"/ghost", upstreamBody("ghost", "不存在", b.URL), headers), http.StatusNotFound, "上游不存在")
		wantError(t, put(t, h, upstreamsPath+"/fake", upstreamBody("fake", "改坏", "not-a-url"), headers), http.StatusBadRequest, "baseUrl 必须")
	})

	t.Run("删除", func(t *testing.T) {
		wantStatus(t, send(t, h, http.MethodDelete, upstreamsPath+"/second", "", headers), http.StatusOK)
		if got := upstreamIDs(t, h, headers); !reflect.DeepEqual(got, []string{"fake"}) {
			t.Errorf("删除之后上游 = %v", got)
		}
		wantError(t, send(t, h, http.MethodDelete, upstreamsPath+"/second", "", headers), http.StatusNotFound, "上游不存在")
		wantStatus(t, send(t, h, http.MethodDelete, upstreamsPath+"/fake", "", headers), http.StatusOK)
		// 上游都删了之后，对话接口没有可用的上游
		wantStatus(t, postChat(t, h, chatBody), http.StatusServiceUnavailable)
		wantError(t, send(t, h, http.MethodGet, upstreamsPath+"/fake/status", "", headers), http.StatusNotFound, "上游不存在")
	})
}

// ---------- 日志与持久化 ----------

// 日志里记下每一项改动是改了什么、是谁改的。
func TestManagement_LogsWhoChangedWhat(t *testing.T) {
	var logs bytes.Buffer
	// 还没有任何账号：控制台不需要登录，谁都能改，所以更要记下来
	h := handlerWith(t, nil, &logs)
	wantStatus(t, postJSON(t, h, upstreamsPath, upstreamBody("first", "第一个", "http://127.0.0.1:11434"), nil), http.StatusOK)
	if out := logs.String(); !strings.Contains(out, `action="新增上游 first"`) || !strings.Contains(out, "by=（没有启用登录）") {
		t.Errorf("没有启用登录时也要记下改了什么，实际:\n%s", out)
	}

	logs.Reset()
	h = handlerWith(t, func(st *store.Store) {
		if _, err := st.InsertUser(auth.User{Username: "alice", PasswordHash: testHash(t, testPassword)}); err != nil {
			t.Fatalf("放入账号: %v", err)
		}
	}, &logs)
	headers := loginAsUser(t, h, "alice", testPassword)
	logs.Reset()
	wantStatus(t, postJSON(t, h, apiKeysPath, `{"name":"laptop"}`, headers), http.StatusOK)
	if out := logs.String(); !strings.Contains(out, `action="新增调用密钥 laptop"`) || !strings.Contains(out, "by=alice") {
		t.Errorf("应记下是哪个账号改的，实际:\n%s", out)
	}
}

// 配置存在数据库里：在控制台里做的改动，网关重启之后还在。
func TestChanges_SurviveRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gw.db")
	// open 相当于启动一次网关：每次都重新打开同一个数据库
	open := func() (http.Handler, *settings.Service) {
		t.Helper()
		st, err := store.Open(path)
		if err != nil {
			t.Fatalf("打开数据库: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })
		sv, err := settings.Open(st, newDiscardLogger())
		if err != nil {
			t.Fatalf("读取配置: %v", err)
		}
		return New(testOptions(sv)).Handler(), sv
	}
	withKey := func(key string) map[string]string {
		return map[string]string{"Content-Type": "application/json", "Authorization": "Bearer " + key}
	}
	f := newFakeOllama(t)

	// 第一次运行：从零开始，全部通过管理接口来配置
	h, sv := open()
	code, err := sv.SetupCode()
	if err != nil || code == "" {
		t.Fatalf("SetupCode() = %q（%v），期望一个设置码", code, err)
	}
	wantStatus(t, put(t, h, rulesPath+"/system-first", `{"disabled":true}`, nil), http.StatusOK)
	wantStatus(t, postJSON(t, h, upstreamsPath, upstreamBody("main", "主力", f.URL), nil), http.StatusOK)
	var key createdKey
	decodeJSON(t, postJSON(t, h, apiKeysPath, `{"name":"laptop"}`, nil), &key)

	// 重启
	h, sv = open()
	if again, _ := sv.SetupCode(); again != code {
		t.Errorf("重启之后设置码应不变: %q → %q", code, again)
	}
	if got := upstreamIDs(t, h, nil); !reflect.DeepEqual(got, []string{"main"}) {
		t.Errorf("重启之后上游应还在: %v", got)
	}
	if rule := rulesByID(t, h)["system-first"]; rule.Enabled || !rule.Configured {
		t.Errorf("重启之后规则的覆盖应还在: %+v", rule)
	}
	var list []apiKeyInfo
	decodeJSON(t, send(t, h, http.MethodGet, apiKeysPath, "", nil), &list)
	if len(list) != 1 || list[0].ID != key.ID || list[0].Name != "laptop" {
		t.Errorf("重启之后密钥应还在: %+v", list)
	}
	// 之前生成的密钥照常能用，别的密钥照常被拒
	wantStatus(t, send(t, h, http.MethodPost, chatCompletionsPath, chatBody, withKey(key.Key)), http.StatusOK)
	wantUnauthorized(t, send(t, h, http.MethodPost, chatCompletionsPath, chatBody, withKey("sk-not-a-key")), "invalid_api_key", "")
	// 转发时也还按关闭了 system-first 的规则来：system 消息留在原处，没有被挪到最前面
	if roles := messageRoles(f.request()["messages"]); roles != "user, system" {
		t.Errorf("重启之后转发的请求应仍按覆盖后的规则转换，实际消息顺序 %q", roles)
	}

	// 用设置码建第一个账号，再重启：账号还在，登录是开着的
	wantStatus(t, postJSON(t, h, "/api/auth/setup", fmt.Sprintf(`{"username":"alice","password":%q,"code":%q}`, testPassword, code), nil), http.StatusOK)
	h, sv = open()
	if sv.NeedsSetup() {
		t.Error("重启之后不应再要求初始化")
	}
	if code, _ := sv.SetupCode(); code != "" {
		t.Errorf("已经有账号时用不上设置码，实际 %q", code)
	}
	wantStatus(t, get(t, h, "/api/auth/session"), http.StatusUnauthorized)
	var users []userInfo
	decodeJSON(t, send(t, h, http.MethodGet, usersPath, "", loginAsUser(t, h, "alice", testPassword)), &users)
	if len(users) != 1 || users[0].Username != "alice" {
		t.Errorf("重启之后账号应还在: %+v", users)
	}
}

// ---------- 转换规则的覆盖 ----------

// 在控制台里改转换规则的覆盖：规则列表、「试一试」和转发的请求都马上按新的来。
func TestRuleOverrides_ManagedFromConsole(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	override := func(id, body string) *httptest.ResponseRecorder {
		t.Helper()
		return put(t, h, rulesPath+"/"+id, body, nil)
	}
	twoUsers := `{"model":"acme-v2","messages":[{"role":"user","content":"一"},{"role":"user","content":"二"}]}`
	previewOf := func(body string) rulesPreview {
		t.Helper()
		var preview rulesPreview
		decodeJSON(t, postPreview(t, h, body), &preview)
		return preview
	}

	// 默认：认不出家族的模型不合并
	if preview := previewOf(twoUsers); preview.After != "user, user" || len(preview.Changes) != 0 {
		t.Errorf("默认不应改动: %+v", preview)
	}

	// 把 acme-* 追加进合并规则，acme-v1 除外
	var rule ruleInfo
	rec := override("merge-same-role", `{"models":["acme-*"],"except":["acme-v1"]}`)
	decodeJSON(t, rec, &rule)
	if rec.Code != http.StatusOK || !rule.Enabled || !rule.Configured || !reflect.DeepEqual(rule.Models, []string{"acme-*"}) || !reflect.DeepEqual(rule.Except, []string{"acme-v1"}) {
		t.Errorf("应返回这条规则现在的状态: %d %+v", rec.Code, rule)
	}
	if rule := rulesByID(t, h)["merge-same-role"]; !rule.Configured || !reflect.DeepEqual(rule.Models, []string{"acme-*"}) {
		t.Errorf("规则列表应反映覆盖: %+v", rule)
	}
	if preview := previewOf(twoUsers); preview.After != "user" || len(preview.Changes) != 1 {
		t.Errorf("models 里的模型应合并: %+v", preview)
	}
	excepted := strings.Replace(twoUsers, "acme-v2", "acme-v1", 1)
	if preview := previewOf(excepted); preview.After != "user, user" || len(preview.Changes) != 0 {
		t.Errorf("except 里的模型不应合并: %+v", preview)
	}
	// 转发的请求也是
	wantStatus(t, postChat(t, h, twoUsers), http.StatusOK)
	if roles := messageRoles(f.request()["messages"]); roles != "user" {
		t.Errorf("转发的请求里连续的 user 消息应已合并，实际发给上游的是 %q", roles)
	}

	// 关闭一条规则，再恢复默认
	decodeJSON(t, override("system-first", `{"disabled":true}`), &rule)
	if rule.Enabled || !rule.Configured {
		t.Errorf("关闭之后应显示为未启用、改写过: %+v", rule)
	}
	if preview := previewOf(chatBody); preview.After != "user, system" || len(preview.Changes) != 0 {
		t.Errorf("规则关闭之后不应再置顶 system: %+v", preview)
	}
	decodeJSON(t, override("system-first", `{}`), &rule)
	if rule.Configured || !rule.Enabled || rule.Models == nil || rule.Except == nil {
		t.Errorf("三项都和默认一样时等于恢复默认: %+v", rule)
	}

	// 归到某个家族名下的模型
	var family familyInfo
	decodeJSON(t, override("families/qwen", `{"models":["acme-chat*"]}`), &family)
	if family.ID != "qwen" || !reflect.DeepEqual(family.Custom, []string{"acme-chat*"}) {
		t.Errorf("应返回这个家族现在的状态: %+v", family)
	}
	if got := previewFamily(t, h, "acme-chat-v9"); got != "qwen" {
		t.Errorf("acme-chat-v9 应认作 qwen，实际 %q", got)
	}
	decodeJSON(t, override("families/qwen", `{"models":[]}`), &family)
	if len(family.Custom) != 0 || previewFamily(t, h, "acme-chat-v9") == "qwen" {
		t.Errorf("一个都不留时等于恢复默认: %+v", family)
	}

	// 引用了不存在的规则或家族：说明原因，不把错的东西写进去
	wantError(t, override("no-such-rule", `{"disabled":true}`), http.StatusBadRequest, `没有标识为 "no-such-rule" 的规则`)
	wantError(t, override("families/no-such-family", `{"models":["x"]}`), http.StatusBadRequest, `没有标识为 "no-such-family" 的模型家族`)
	if rule := rulesByID(t, h)["merge-same-role"]; !rule.Configured {
		t.Errorf("出错时不应改动已有的覆盖: %+v", rule)
	}
}
