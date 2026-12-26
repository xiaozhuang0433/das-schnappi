package server

import (
	"encoding/json"
	"errors"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
)

const (
	// sessionCookie 是登录会话所在的 Cookie。
	sessionCookie = "schnappi_session"
	// protectedPrefix 下的管理接口必须登录后才能访问。
	protectedPrefix = "/api/v1/"
	// jsonBodyLimit 是 JSON 请求体的上限：里面只有名称、地址、密码和模型名的列表，用不了多大。
	jsonBodyLimit = 8 << 10
)

// sessionState 是 GET /api/auth/session 的响应，登录成功时也返回它。
type sessionState struct {
	// Enabled 表示服务端是否启用了登录（有至少一个账号才会启用）。
	Enabled bool `json:"enabled"`
	// Username 是当前登录的账号；没有启用登录或没有登录时为空。
	Username string `json:"username,omitempty"`
}

// loginEnabled 报告是否启用了登录。
func (s *Server) loginEnabled() bool {
	return s.users().Enabled()
}

// currentUsername 返回请求对应的登录账号；没有有效会话时 ok 为 false。
func (s *Server) currentUsername(r *http.Request) (string, bool) {
	if !s.loginEnabled() {
		return "", false
	}
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return "", false
	}
	return s.users().Lookup(cookie.Value)
}

// handleSession 报告当前的登录状态：没有启用登录时 enabled 为 false；
// 启用了但没登录时回 401；已登录时带上账号。
func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	if !s.loginEnabled() {
		writeJSON(w, http.StatusOK, sessionState{Enabled: false})
		return
	}
	username, ok := s.currentUsername(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, errorBody{Message: "未登录"})
		return
	}
	writeJSON(w, http.StatusOK, sessionState{Enabled: true, Username: username})
}

// handleLogin 校验账号密码，成功时把会话 Cookie 写进响应。
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.loginEnabled() {
		writeJSON(w, http.StatusBadRequest, errorBody{Message: "没有启用登录：网关还没有任何账号"})
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	username := strings.TrimSpace(body.Username)
	if username == "" || body.Password == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Message: "请输入账号和密码"})
		return
	}
	s.establishSession(w, r, username, body.Password)
}

// establishSession 校验账号密码，成功时下发会话 Cookie 并回当前的登录态；失败时回对应的错误。
func (s *Server) establishSession(w http.ResponseWriter, r *http.Request, username, password string) {
	token, err := s.users().Login(username, password, clientIP(r))
	switch {
	case errors.Is(err, auth.ErrTooManyAttempts):
		writeJSON(w, http.StatusTooManyRequests, errorBody{Message: err.Error()})
	case errors.Is(err, auth.ErrInvalidCredentials):
		writeJSON(w, http.StatusUnauthorized, errorBody{Message: err.Error()})
	case err != nil:
		s.logger.Error("登录时出错", "err", err.Error())
		writeJSON(w, http.StatusInternalServerError, errorBody{Message: "服务内部错误"})
	default:
		http.SetCookie(w, newSessionCookie(r, token, auth.SessionTTL))
		writeJSON(w, http.StatusOK, sessionState{Enabled: true, Username: username})
	}
}

// setupBody 是 POST /api/auth/setup 的请求体。
type setupBody struct {
	Username string `json:"username"`
	Password string `json:"password"`
	// Code 是网关第一次启动时写在启动日志里的设置码。
	Code string `json:"code"`
}

// handleSetup 是 POST /api/auth/setup：网关还没有任何登录账号时，用启动日志里的设置码创建第一个账号，并登录。
//
// 没有账号时控制台不需要登录，谁能打开它谁就能管理网关。创建第一个账号要求设置码，
// 就只有看得到网关启动日志的人（也就是管得了这台机器的人）能把它变成只有自己能进。
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if s.loginEnabled() {
		writeJSON(w, http.StatusConflict, errorBody{Message: "已经有登录账号了，请登录"})
		return
	}
	var body setupBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	username := strings.TrimSpace(body.Username)
	if err := s.settings.Setup(username, body.Password, body.Code, clientIP(r)); err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	s.establishSession(w, r, username, body.Password)
}

// passwordBody 是 PUT /api/auth/password 的请求体。
type passwordBody struct {
	Current string `json:"current"`
	New     string `json:"new"`
}

// handleChangePassword 是 PUT /api/auth/password：改当前登录账号的密码，要先给出现在的密码。改完立即生效：
// 这个账号在别处的登录随之失效，当前这个会话保留。
func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	username, ok := s.currentUsername(r)
	if !ok {
		writeJSON(w, http.StatusUnauthorized, errorBody{Message: "未登录或登录已失效"})
		return
	}
	var body passwordBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	if err := s.users().Verify(username, body.Current, clientIP(r)); err != nil {
		if errors.Is(err, auth.ErrTooManyAttempts) {
			writeJSON(w, http.StatusTooManyRequests, errorBody{Message: err.Error()})
		} else {
			writeJSON(w, http.StatusUnauthorized, errorBody{Message: "现在的密码不对"})
		}
		return
	}
	if err := s.settings.SetPassword(username, body.New, username, s.sessionToken(r)); err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, okBody{OK: true})
}

// sessionToken 返回请求带来的会话令牌；没有时为空。
func (s *Server) sessionToken(r *http.Request) string {
	cookie, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

// handleLogout 让当前会话失效，并让浏览器删掉 Cookie。没有登录时调用它也不算错。
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if token := s.sessionToken(r); token != "" {
		s.users().Logout(token)
	}
	http.SetCookie(w, newSessionCookie(r, "", -time.Second))
	writeJSON(w, http.StatusOK, okBody{OK: true})
}

// withLogin 要求受保护的管理接口带着有效的登录会话；没有启用登录时直接放行。
func (s *Server) withLogin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.loginEnabled() && strings.HasPrefix(r.URL.Path, protectedPrefix) {
			if _, ok := s.currentUsername(r); !ok {
				writeJSON(w, http.StatusUnauthorized, errorBody{Message: "未登录或登录已失效"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// withSameOrigin 拒绝浏览器从别的站点发起的写请求（CSRF）。
// 登录靠 Cookie，浏览器会自动带上，所以写接口要确认发起请求的页面是本站的。
// 非浏览器客户端不带 Origin，不受影响。
// 只管管理接口（/api/ 下除了数据面的那几个）：数据面接口靠调用密钥，不靠 Cookie，浏览器里的客户端带上密钥从别的站点来调是正常的用法，
// /v1/ 下的本来就不在这条规则里。
func withSameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		isRead := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
		if !isRead && strings.HasPrefix(r.URL.Path, "/api/") && !isDataPlane(r.URL.Path) {
			if origin := r.Header.Get("Origin"); origin != "" && !sameOrigin(origin, r.Host) {
				writeJSON(w, http.StatusForbidden, errorBody{Message: "不接受跨站请求"})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func sameOrigin(origin, host string) bool {
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, host)
}

// decodeJSONBody 把 JSON 请求体解析进 v，请求体最大 jsonBodyLimit。见 decodeJSONBodyLimit。
func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeJSONBodyLimit(w, r, v, jsonBodyLimit)
}

// decodeJSONBodyLimit 把 JSON 请求体解析进 v，请求体最大 limit 个字节。请求体不是 JSON 请求、不是合法的 JSON
// （包括带有不认识的字段）或者超过上限时，写好错误响应并返回 false。
func decodeJSONBodyLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, errorBody{Message: "请求必须是 JSON（Content-Type: application/json）"})
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorBody{Message: "请求体太大"})
		} else {
			writeJSON(w, http.StatusBadRequest, errorBody{Message: "请求体不是合法的 JSON"})
		}
		return false
	}
	return true
}

// newSessionCookie 构造会话 Cookie。maxAge 为负表示让浏览器把它删掉。
func newSessionCookie(r *http.Request, token string, maxAge time.Duration) *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   int(maxAge / time.Second),
		HttpOnly: true,
		Secure:   requestOverHTTPS(r),
		SameSite: http.SameSiteLaxMode,
	}
}

// requestOverHTTPS 判断浏览器到网关这一段是不是 HTTPS：直连看 TLS，经反向代理时看它转发的协议头。
func requestOverHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// clientIP 取发起请求的 IP，用来统计登录失败次数。
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
