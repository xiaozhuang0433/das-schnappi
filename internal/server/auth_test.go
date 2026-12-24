package server

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"golang.org/x/crypto/bcrypt"
)

const testPassword = "secret-密码"

// newLoginServer 搭一个服务实例；enabled 为 true 时启用了登录，唯一的账号是 alice。
func newLoginServer(t *testing.T, enabled bool) *Server {
	t.Helper()
	s := newServer(newDiscardLogger())
	if !enabled {
		return s
	}
	// 用最低的计算成本，让测试跑得快
	hash, err := bcrypt.GenerateFromPassword([]byte(testPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("生成密码哈希: %v", err)
	}
	m, err := auth.New(auth.Config{Users: []auth.User{{Username: "alice", PasswordHash: string(hash)}}})
	if err != nil {
		t.Fatalf("登录账号: %v", err)
	}
	s.auth = m
	return s
}

// postJSON 发一个 JSON 的 POST 请求并返回响应；cookies 是要带上的 Cookie。
func postJSON(t *testing.T, h http.Handler, target, body string, headers map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// sessionCookieOf 取响应里设置（或清除）的会话 Cookie。
func sessionCookieOf(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	t.Fatalf("响应里没有设置会话 Cookie %s", sessionCookie)
	return nil
}

// loginAs 以 alice 的身份登录，返回会话 Cookie。
func loginAs(t *testing.T, h http.Handler) *http.Cookie {
	t.Helper()
	rec := postJSON(t, h, "/api/auth/login", `{"username":"alice","password":"`+testPassword+`"}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("登录失败: %d %s", rec.Code, rec.Body)
	}
	return sessionCookieOf(t, rec)
}

// getWithCookie 带着会话 Cookie 发一个 GET 请求。
func getWithCookie(h http.Handler, target string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestLogin_NotConfigured(t *testing.T) {
	h := newLoginServer(t, false).Handler()

	// 登录态接口告诉前端「没有启用登录」
	rec := get(t, h, "/api/auth/session")
	var state sessionState
	decodeJSON(t, rec, &state)
	if rec.Code != http.StatusOK || state.Enabled {
		t.Errorf("没有配置账号时应返回 enabled=false，实际 %d %+v", rec.Code, state)
	}

	// 管理接口照常开放
	if rec := get(t, h, upstreamsPath); rec.Code != http.StatusOK {
		t.Errorf("没有启用登录时管理接口应能直接访问，实际 %d %s", rec.Code, rec.Body)
	}

	// 登录接口说明原因，而不是报账号密码错误
	rec = postJSON(t, h, "/api/auth/login", `{"username":"alice","password":"x"}`, nil)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "没有启用登录") {
		t.Errorf("没有启用登录时调用登录接口应说明原因，实际 %d %s", rec.Code, rec.Body)
	}
}

func TestLogin_RequiredForManagementAPI(t *testing.T) {
	h := newLoginServer(t, true).Handler()

	tests := []struct {
		name   string
		target string
		want   int
	}{
		{"管理接口", upstreamsPath, http.StatusUnauthorized},
		{"系统信息", systemInfoPath, http.StatusUnauthorized},
		{"管理接口下没登记的路径", "/api/v1/nope", http.StatusUnauthorized},
		{"登录态接口", "/api/auth/session", http.StatusUnauthorized},
		{"存活探测保持公开", healthPath, http.StatusOK},
		{"控制台页面保持公开（由前端跳到登录页）", "/upstreams", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := get(t, h, tt.target)
			if rec.Code != tt.want {
				t.Fatalf("状态码 = %d，期望 %d；响应: %s", rec.Code, tt.want, rec.Body)
			}
			if tt.want != http.StatusOK {
				var body errorBody
				decodeJSON(t, rec, &body)
			}
		})
	}
}

func TestLogin_RejectsForgedCookie(t *testing.T) {
	h := newLoginServer(t, true).Handler()
	forged := &http.Cookie{Name: sessionCookie, Value: "forged-token"}

	if rec := getWithCookie(h, upstreamsPath, forged); rec.Code != http.StatusUnauthorized {
		t.Errorf("带着伪造的会话 Cookie 不应通过，实际 %d", rec.Code)
	}
}

func TestLogin_Success(t *testing.T) {
	h := newLoginServer(t, true).Handler()

	rec := postJSON(t, h, "/api/auth/login", `{"username":"  alice  ","password":"`+testPassword+`"}`, nil)

	if rec.Code != http.StatusOK {
		t.Fatalf("登录失败: %d %s", rec.Code, rec.Body)
	}
	var state sessionState
	decodeJSON(t, rec, &state)
	if state != (sessionState{Enabled: true, Username: "alice"}) {
		t.Errorf("响应不符合预期: %+v", state)
	}

	cookie := sessionCookieOf(t, rec)
	if cookie.Value == "" || cookie.Path != "/" || !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("会话 Cookie 的属性不符合预期: %+v", cookie)
	}
	if cookie.Secure {
		t.Error("明文 HTTP 请求下不应设置 Secure，否则浏览器不会保存这个 Cookie")
	}
	if cookie.MaxAge != int(auth.SessionTTL.Seconds()) {
		t.Errorf("Cookie 有效期 = %d 秒，期望 %d", cookie.MaxAge, int(auth.SessionTTL.Seconds()))
	}

	// 带上它就能访问管理接口
	if rec := getWithCookie(h, upstreamsPath, cookie); rec.Code != http.StatusOK {
		t.Errorf("登录后应能访问管理接口，实际 %d %s", rec.Code, rec.Body)
	}
	rec = getWithCookie(h, "/api/auth/session", cookie)
	decodeJSON(t, rec, &state)
	if rec.Code != http.StatusOK || state.Username != "alice" {
		t.Errorf("登录后登录态接口应返回账号，实际 %d %+v", rec.Code, state)
	}
}

func TestLogin_WrongCredentials(t *testing.T) {
	h := newLoginServer(t, true).Handler()

	for name, body := range map[string]string{
		"密码不对":  `{"username":"alice","password":"wrong"}`,
		"账号不存在": `{"username":"nobody","password":"` + testPassword + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := postJSON(t, h, "/api/auth/login", body, nil)
			if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "账号或密码错误") {
				t.Fatalf("应返回 401 和统一的错误说明，实际 %d %s", rec.Code, rec.Body)
			}
			if len(rec.Result().Cookies()) != 0 {
				t.Error("登录失败不应下发 Cookie")
			}
		})
	}
}

func TestLogin_RejectsMalformedRequests(t *testing.T) {
	h := newLoginServer(t, true).Handler()
	tests := []struct {
		name    string
		body    string
		headers map[string]string
		want    int
	}{
		{"不是 JSON 请求", `{"username":"alice","password":"x"}`, map[string]string{"Content-Type": "text/plain"}, http.StatusUnsupportedMediaType},
		{"没有说明类型", `{"username":"alice","password":"x"}`, map[string]string{"Content-Type": ""}, http.StatusUnsupportedMediaType},
		{"不是合法的 JSON", `{username: alice}`, nil, http.StatusBadRequest},
		{"缺字段", `{}`, nil, http.StatusBadRequest},
		{"账号为空", `{"username":"   ","password":"x"}`, nil, http.StatusBadRequest},
		{"密码为空", `{"username":"alice","password":""}`, nil, http.StatusBadRequest},
		{"多出没见过的字段", `{"username":"alice","password":"x","admin":true}`, nil, http.StatusBadRequest},
		{"请求体太大", `{"username":"` + strings.Repeat("a", 5000) + `","password":"x"}`, nil, http.StatusRequestEntityTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postJSON(t, h, "/api/auth/login", tt.body, tt.headers)
			if rec.Code != tt.want {
				t.Fatalf("状态码 = %d，期望 %d；响应: %s", rec.Code, tt.want, rec.Body)
			}
		})
	}
}

func TestLogin_LocksOutAfterRepeatedFailures(t *testing.T) {
	h := newLoginServer(t, true).Handler()
	for i := 0; i < 5; i++ {
		postJSON(t, h, "/api/auth/login", `{"username":"alice","password":"wrong"}`, nil)
	}

	rec := postJSON(t, h, "/api/auth/login", `{"username":"alice","password":"`+testPassword+`"}`, nil)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("连续失败后即使密码对了也应暂时拒绝，实际 %d %s", rec.Code, rec.Body)
	}
}

func TestLogout(t *testing.T) {
	h := newLoginServer(t, true).Handler()
	cookie := loginAs(t, h)

	rec := postJSON(t, h, "/api/auth/logout", `{}`, map[string]string{"Origin": "http://example.com"}, cookie)

	if rec.Code != http.StatusOK {
		t.Fatalf("退出登录: %d %s", rec.Code, rec.Body)
	}
	cleared := sessionCookieOf(t, rec)
	if cleared.Value != "" || cleared.MaxAge >= 0 {
		t.Errorf("应要求浏览器删掉 Cookie，实际 %+v", cleared)
	}
	if rec := getWithCookie(h, upstreamsPath, cookie); rec.Code != http.StatusUnauthorized {
		t.Errorf("退出后旧 Cookie 不应再有效，实际 %d", rec.Code)
	}

	// 没有登录时退出也不算错
	if rec := postJSON(t, h, "/api/auth/logout", `{}`, nil); rec.Code != http.StatusOK {
		t.Errorf("没有登录时退出应返回 200，实际 %d", rec.Code)
	}
}

func TestSessionCookie_SecureFlag(t *testing.T) {
	h := newLoginServer(t, true).Handler()
	tests := []struct {
		name    string
		headers map[string]string
		tls     bool
		secure  bool
	}{
		{"明文直连", nil, false, false},
		{"HTTPS 直连", nil, true, true},
		{"反向代理转发的 HTTPS", map[string]string{"X-Forwarded-Proto": "https"}, false, true},
		{"反向代理转发的明文", map[string]string{"X-Forwarded-Proto": "http"}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"alice","password":"`+testPassword+`"}`))
			req.Header.Set("Content-Type", "application/json")
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			if tt.tls {
				// 只需要非空，表示这条连接是 TLS
				req.TLS = &tls.ConnectionState{}
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("登录: %d %s", rec.Code, rec.Body)
			}
			if cookie := sessionCookieOf(t, rec); cookie.Secure != tt.secure {
				t.Errorf("Secure = %v，期望 %v", cookie.Secure, tt.secure)
			}
		})
	}
}

func TestCSRF_RejectsCrossSiteWrites(t *testing.T) {
	h := newLoginServer(t, true).Handler()
	// httptest 的请求 Host 是 example.com
	body := `{"username":"alice","password":"` + testPassword + `"}`

	tests := []struct {
		name   string
		origin string
		want   int
	}{
		{"本站发起", "http://example.com", http.StatusOK},
		{"本站、端口大小写不同", "HTTP://EXAMPLE.COM", http.StatusOK},
		{"非浏览器客户端不带 Origin", "", http.StatusOK},
		{"别的站点", "http://evil.example.net", http.StatusForbidden},
		{"本站的另一个端口", "http://example.com:8080", http.StatusForbidden},
		{"Origin 写坏了", "::not a url", http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			headers := map[string]string{}
			if tt.origin != "" {
				headers["Origin"] = tt.origin
			}
			rec := postJSON(t, h, "/api/auth/login", body, headers)
			if rec.Code != tt.want {
				t.Fatalf("状态码 = %d，期望 %d；响应: %s", rec.Code, tt.want, rec.Body)
			}
		})
	}

	// 读请求不受影响：跨站读本来就拿不到响应
	req := httptest.NewRequest(http.MethodGet, "/api/auth/session", nil)
	req.Header.Set("Origin", "http://evil.example.net")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("跨站的读请求不应被拦（这里的 401 是因为没有登录），实际 %d", rec.Code)
	}
}
