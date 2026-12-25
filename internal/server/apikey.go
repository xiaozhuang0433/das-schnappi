package server

import (
	"net/http"
	"strings"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/openai"
)

// dataPlanePrefix 下的接口是给调用方用的，和控制台的登录是两套鉴权：靠调用密钥。
const dataPlanePrefix = "/v1/"

// withAPIKey 要求 /v1/ 下的请求带着有效的调用密钥（Authorization: Bearer <密钥>）。
// 一个密钥都没有时不启用校验，直接放行。
func (s *Server) withAPIKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.keys().Enabled() && strings.HasPrefix(r.URL.Path, dataPlanePrefix) {
			token, form := bearerToken(r)
			name, ok := s.keys().Identify(token)
			if !ok {
				writeUnauthorized(w, form)
				return
			}
			// 访问日志里带上用的是哪个密钥
			setCaller(r.Context(), name)
		}
		next.ServeHTTP(w, r)
	})
}

// authHeader 描述请求的 Authorization 头长什么样。
type authHeader int

const (
	authNone      authHeader = iota // 没有这个头
	authNotBearer                   // 有这个头，但不是 Bearer <令牌> 的写法
	authBearer                      // Bearer <令牌>
)

// bearerToken 解析 Authorization: Bearer <令牌>，返回令牌和这个头的形态。
// 按 HTTP 的规定（RFC 7235），方案名不区分大小写，方案名和令牌之间的空白、整个值两头的空白都不算数。
func bearerToken(r *http.Request) (string, authHeader) {
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) == 0 {
		return "", authNone
	}
	if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") {
		return "", authNotBearer
	}
	return parts[1], authBearer
}

// writeUnauthorized 回应没通过密钥校验的请求，用 OpenAI 的错误格式。
// 没带请求头、带的写法不对、密钥不对，这三种情况的说明不一样：调用方接错的原因多半是前两种，
// 提示「密钥不对」会把人引去重新生成密钥。
func writeUnauthorized(w http.ResponseWriter, form authHeader) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	var err *llm.Error
	switch form {
	case authBearer:
		// 写法没问题，是密钥本身不对
		err = llm.NewError(http.StatusUnauthorized, llm.TypeInvalidRequest, "invalid_api_key", "调用密钥不对")
	case authNotBearer:
		err = llm.NewError(http.StatusUnauthorized, llm.TypeInvalidRequest, "", "Authorization 请求头的写法不对：应为 Authorization: Bearer <密钥>")
	default:
		err = llm.NewError(http.StatusUnauthorized, llm.TypeInvalidRequest, "", "没有提供调用密钥：请在 Authorization 请求头里带上 Bearer <密钥>")
	}
	status, body := openai.ErrorBody(err)
	writeJSON(w, status, body)
}
