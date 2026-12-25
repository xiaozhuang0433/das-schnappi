package server

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/settings"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// 在控制台里管理配置的接口。都在 /api/v1 下：需要登录，拒绝跨站的写请求。改完立即生效，不需要重启。
const (
	// usersPath 是登录账号的管理接口。
	usersPath = "/api/v1/users"
	// apiKeysPath 是调用密钥的管理接口。
	apiKeysPath = "/api/v1/api-keys"
)

// upstreams、users、keys 是运行时配置里的三个部分。它们的内容随配置变化，引用本身不换。
func (s *Server) upstreams() *upstream.Manager { return s.settings.Upstreams() }

func (s *Server) users() *auth.Manager { return s.settings.Users() }

func (s *Server) keys() *auth.Keys { return s.settings.Keys() }

// actor 返回这次请求是哪个登录账号发起的；没有启用登录时为空。只用来在日志里记下是谁改的配置。
func (s *Server) actor(r *http.Request) string {
	name, _ := s.currentUsername(r)
	return name
}

// writeSettingsError 把运行时配置返回的错误按它带的状态码回给调用方；别的一律按 500，细节只进日志。
func (s *Server) writeSettingsError(w http.ResponseWriter, r *http.Request, err error) {
	var e *settings.Error
	if errors.As(err, &e) {
		writeJSON(w, e.Status, errorBody{Message: e.Message})
		return
	}
	s.logger.Error("处理配置时出错", "method", r.Method, "path", r.URL.Path, "err", err.Error())
	writeJSON(w, http.StatusInternalServerError, errorBody{Message: "服务内部错误"})
}

// ---- 登录账号 ----

// userInfo 是账号列表里的一项。密码不在里面，连哈希也不在。
type userInfo struct {
	Username  string    `json:"username"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// handleUserList 是 GET /api/v1/users。
func (s *Server) handleUserList(w http.ResponseWriter, r *http.Request) {
	users, err := s.settings.UserList()
	if err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	out := make([]userInfo, 0, len(users))
	for _, u := range users {
		out = append(out, userInfo{Username: u.Username, CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt})
	}
	writeJSON(w, http.StatusOK, out)
}

// userBody 是添加账号、重置密码的请求体。
type userBody struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// handleUserAdd 是 POST /api/v1/users：添加一个登录账号，添加之后马上能登录。
func (s *Server) handleUserAdd(w http.ResponseWriter, r *http.Request) {
	// 没有任何账号时控制台不需要登录。这时要创建第一个账号，得走带设置码的初始化，不能从这里绕过去
	if !s.loginEnabled() {
		writeJSON(w, http.StatusBadRequest, errorBody{Message: "网关还没有任何账号：请先用启动日志里的设置码创建第一个账号"})
		return
	}
	var body userBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	if err := s.settings.AddUser(body.Username, body.Password, s.actor(r)); err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, okBody{OK: true})
}

// handleUserPassword 是 PUT /api/v1/users/{username}：重置这个账号的密码（忘了密码时用）。
// 重置之后，这个账号在别处的登录随之失效；重置的是自己时，当前的会话保留。
func (s *Server) handleUserPassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	username := r.PathValue("username")
	var keep string
	if current, ok := s.currentUsername(r); ok && current == username {
		keep = s.sessionToken(r)
	}
	if err := s.settings.SetPassword(username, body.Password, s.actor(r), keep); err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, okBody{OK: true})
}

// handleUserDelete 是 DELETE /api/v1/users/{username}：删除一个账号，它还没过期的会话随之失效。最后一个账号不能删。
func (s *Server) handleUserDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.settings.DeleteUser(r.PathValue("username"), s.actor(r)); err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, okBody{OK: true})
}

// ---- 调用密钥 ----

// apiKeyInfo 是密钥列表里的一项。不含密钥本身，也不含它的哈希。
type apiKeyInfo struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

// handleAPIKeyList 是 GET /api/v1/api-keys。
func (s *Server) handleAPIKeyList(w http.ResponseWriter, r *http.Request) {
	keys, err := s.settings.APIKeyList()
	if err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	out := make([]apiKeyInfo, 0, len(keys))
	for _, k := range keys {
		out = append(out, apiKeyInfo{ID: k.ID, Name: k.Name, CreatedAt: k.CreatedAt})
	}
	writeJSON(w, http.StatusOK, out)
}

// createdKey 是 POST /api/v1/api-keys 的响应。Key 是密钥本身，只在这一次响应里出现，之后无从找回。
type createdKey struct {
	apiKeyInfo
	Key string `json:"key"`
}

// handleAPIKeyCreate 是 POST /api/v1/api-keys：生成一个调用密钥，生成之后马上能用。
func (s *Server) handleAPIKeyCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if !decodeJSONBody(w, r, &body) {
		return
	}
	key, err := s.settings.CreateAPIKey(body.Name, s.actor(r))
	if err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, createdKey{
		apiKeyInfo: apiKeyInfo{ID: key.ID, Name: key.Name, CreatedAt: key.CreatedAt},
		Key:        key.Key,
	})
}

// handleAPIKeyDelete 是 DELETE /api/v1/api-keys/{id}：删除一个调用密钥。删除之后，用它发来的请求一律算密钥不对。
func (s *Server) handleAPIKeyDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusNotFound, errorBody{Message: "调用密钥不存在"})
		return
	}
	if err := s.settings.DeleteAPIKey(id, s.actor(r)); err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, okBody{OK: true})
}

// ---- 上游 ----

// upstreamInfo 是上游列表里的一项。
type upstreamInfo struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Type      string    `json:"type"`
	BaseURL   string    `json:"baseUrl"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func toUpstreamInfo(u store.Upstream) upstreamInfo {
	return upstreamInfo{ID: u.ID, Name: u.Name, Type: u.Type, BaseURL: u.BaseURL, CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt}
}

// handleUpstreamAdd 是 POST /api/v1/upstreams：添加一个上游，排在最后。添加之后马上能用来转发请求。
func (s *Server) handleUpstreamAdd(w http.ResponseWriter, r *http.Request) {
	var body settings.UpstreamInput
	if !decodeJSONBody(w, r, &body) {
		return
	}
	u, err := s.settings.AddUpstream(body, s.actor(r))
	if err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toUpstreamInfo(u))
}

// handleUpstreamUpdate 是 PUT /api/v1/upstreams/{id}：修改一个上游的名称、类型和地址。id 不能改。
func (s *Server) handleUpstreamUpdate(w http.ResponseWriter, r *http.Request) {
	var body settings.UpstreamInput
	if !decodeJSONBody(w, r, &body) {
		return
	}
	u, err := s.settings.UpdateUpstream(r.PathValue("id"), body, s.actor(r))
	if err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toUpstreamInfo(u))
}

// handleUpstreamDelete 是 DELETE /api/v1/upstreams/{id}：删除一个上游。
func (s *Server) handleUpstreamDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.settings.DeleteUpstream(r.PathValue("id"), s.actor(r)); err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, okBody{OK: true})
}

// ---- 转换规则的覆盖 ----

// ruleOverrideBody 是 PUT /api/v1/rules/{ruleId} 的请求体：对这条规则的覆盖。
// 三项都和默认一样时，等于恢复默认。
type ruleOverrideBody struct {
	Disabled bool     `json:"disabled"`
	Models   []string `json:"models"`
	Except   []string `json:"except"`
}

// handleRuleOverride 是 PUT /api/v1/rules/{ruleId}：设置对一条规则的覆盖，返回这条规则现在的状态。
func (s *Server) handleRuleOverride(w http.ResponseWriter, r *http.Request) {
	var body ruleOverrideBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	ruleID := r.PathValue("ruleId")
	rc := transform.RuleConfig{Disabled: body.Disabled, Models: body.Models, Except: body.Except}
	if err := s.settings.SetRuleOverride(ruleID, rc, s.actor(r)); err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	for _, rule := range s.gateway.Rules() {
		if rule.ID == ruleID {
			writeJSON(w, http.StatusOK, toRuleInfo(rule))
			return
		}
	}
	writeJSON(w, http.StatusNotFound, errorBody{Message: "规则不存在: " + ruleID})
}

// familyBody 是 PUT /api/v1/rules/families/{familyId} 的请求体。
type familyBody struct {
	Models []string `json:"models"`
}

// handleFamilyModels 是 PUT /api/v1/rules/families/{familyId}：设置归到某个模型家族名下的模型。
// 一个都不给时，等于恢复默认。返回这个家族现在的状态。
func (s *Server) handleFamilyModels(w http.ResponseWriter, r *http.Request) {
	var body familyBody
	if !decodeJSONBody(w, r, &body) {
		return
	}
	familyID := r.PathValue("familyId")
	if err := s.settings.SetFamilyModels(familyID, body.Models, s.actor(r)); err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	for _, family := range s.gateway.Families() {
		if family.ID == familyID {
			writeJSON(w, http.StatusOK, toFamilyInfo(family))
			return
		}
	}
	writeJSON(w, http.StatusNotFound, errorBody{Message: "模型家族不存在: " + familyID})
}
