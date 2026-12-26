package server

import (
	"net/http"
	"strings"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// dataPlanePrefix 下的接口是给调用方用的，和控制台的登录是两套鉴权：靠调用密钥。
const dataPlanePrefix = "/v1/"

// withAPIKey 要求数据面的请求带着有效的调用密钥，数据面见 isDataPlane。
// 密钥放在 Authorization: Bearer <密钥> 里；Anthropic 写法的接口（/v1/messages…）也认 x-api-key，Anthropic 的 SDK 是这么放的。
// Ollama 自己不鉴权，它的客户端有配密钥的也是放在 Bearer 里，所以 Ollama 写法的几个接口没有别的写法。
// 一个密钥都没有时不启用校验，直接放行。
func (s *Server) withAPIKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.keys().Enabled() && isDataPlane(r.URL.Path) {
			token, form := dataPlaneToken(r)
			name, ok := s.keys().Identify(token)
			if !ok {
				writeUnauthorized(w, r, form)
				return
			}
			// 访问日志里带上用的是哪个密钥
			setCaller(r.Context(), name)
		}
		next.ServeHTTP(w, r)
	})
}

// isDataPlane 报告一个地址是不是数据面的接口：给调用方用的，靠调用密钥鉴权，和控制台的登录是两套。
// 是 /v1/ 下的全部（含 Anthropic 写法的 /v1/messages），和开放了的 Ollama 写法的那几个接口（/api/chat 这些，见 ollamaPaths）。
func isDataPlane(path string) bool {
	return strings.HasPrefix(path, dataPlanePrefix) || isOllamaPath(path)
}

// dataPlaneToken 取出调用方带的密钥：Authorization: Bearer <令牌>。Anthropic 写法的接口没有这个头时也看 x-api-key。
// 返回令牌和「带了密钥、但没用」的形态，没带密钥时形态是 authNone。
func dataPlaneToken(r *http.Request) (string, authHeader) {
	token, form := bearerToken(r)
	if form == authNone && strings.HasPrefix(r.URL.Path, messagesPath) {
		if key := strings.TrimSpace(r.Header.Get("x-api-key")); key != "" {
			return key, authBearer
		}
	}
	return token, form
}

// authHeader 描述调用方带的密钥是什么样的。
type authHeader int

const (
	authNone      authHeader = iota // 没带密钥
	authNotBearer                   // 带了 Authorization，但不是 Bearer <令牌> 的写法
	authBearer                      // 带了令牌：Authorization: Bearer <令牌>，或者 Anthropic 写法的 x-api-key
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

// writeUnauthorized 回应没通过密钥校验的请求，错误格式按这个地址的写法（OpenAI 的，/v1/messages… 是 Anthropic 的）。
// 没带密钥、带的写法不对、密钥不对，这三种情况的说明不一样：调用方接错的原因多半是前两种，
// 提示「密钥不对」会把人引去重新生成密钥。
func writeUnauthorized(w http.ResponseWriter, r *http.Request, form authHeader) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	anthropicStyle := strings.HasPrefix(r.URL.Path, messagesPath)
	var err *llm.Error
	switch form {
	case authBearer:
		// 写法没问题，是密钥本身不对
		err = llm.NewError(http.StatusUnauthorized, llm.TypeInvalidRequest, "invalid_api_key", "调用密钥不对")
	case authNotBearer:
		if anthropicStyle {
			err = llm.NewError(http.StatusUnauthorized, llm.TypeInvalidRequest, "", "Authorization 请求头的写法不对：应为 Authorization: Bearer <密钥>，或者把密钥放在 x-api-key 请求头里")
		} else {
			err = llm.NewError(http.StatusUnauthorized, llm.TypeInvalidRequest, "", "Authorization 请求头的写法不对：应为 Authorization: Bearer <密钥>")
		}
	default:
		if anthropicStyle {
			err = llm.NewError(http.StatusUnauthorized, llm.TypeInvalidRequest, "", "没有提供调用密钥：请把密钥放在 x-api-key 请求头里，或者在 Authorization 请求头里带上 Bearer <密钥>")
		} else {
			err = llm.NewError(http.StatusUnauthorized, llm.TypeInvalidRequest, "", "没有提供调用密钥：请在 Authorization 请求头里带上 Bearer <密钥>")
		}
	}
	status, body := formatForPath(r.URL.Path).errorBody(err)
	writeJSON(w, status, body)
}
