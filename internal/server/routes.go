package server

import (
	"net/http"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
)

// 路由的管理接口。都在 /api/v1 下：需要登录，拒绝跨站的写请求。改完立即生效，不需要重启。
const (
	// routesPath 是路由管理接口的前缀：其下有 /lookup（查一个模型名的去处）和 /{name...}（一条路由）。
	routesPath = "/api/v1/routes"
	// maxRoutesBody 是路由写接口请求体的上限。一条路由最多有 20 个目标，每个带着上游标识和模型名，
	// 写满时紧凑的请求体有 6 KB 左右，带上缩进排版的更大：所以比别的接口宽一些。
	maxRoutesBody = 32 << 10
)

// routeTarget 是路由的一个目标，用在接口的响应里。
type routeTarget struct {
	// Upstream 是上游的标识。
	Upstream string `json:"upstream"`
	// Model 是在上游那边使用的模型名。
	Model string `json:"model"`
	// Weight 是权重：有权重的目标按权重分担请求，为 0 的只做备用。
	Weight int `json:"weight"`
	// Share 是这个目标被第一个选中的比例（0 到 1）：只在有权重的目标之间分，备用的是 0。
	Share float64 `json:"share"`
}

// routeDetail 是一条路由的内容。
type routeDetail struct {
	Name    string        `json:"name"`
	Targets []routeTarget `json:"targets"`
}

// routeInfo 是路由列表里的一项，也是添加、修改路由的响应：路由的内容，加上创建和最后修改的时间。
type routeInfo struct {
	routeDetail
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// toRouteInfo 把数据库里的一条路由整理成接口给的样子。
func toRouteInfo(route store.Route) routeInfo {
	return routeInfo{
		routeDetail: routeDetail{Name: route.Name, Targets: routeTargets(route.Route)},
		CreatedAt:   route.CreatedAt,
		UpdatedAt:   route.UpdatedAt,
	}
}

// routeTargets 把路由的目标整理成接口给的样子，每个带上它被第一个选中的比例。
func routeTargets(r routing.Route) []routeTarget {
	shares := routing.Shares(r.Targets)
	targets := make([]routeTarget, 0, len(r.Targets))
	for i, t := range r.Targets {
		targets = append(targets, routeTarget{Upstream: t.Upstream, Model: t.Model, Weight: t.Weight, Share: shares[i]})
	}
	return targets
}

// handleRouteList 是 GET /api/v1/routes：全部路由，按添加的先后。
func (s *Server) handleRouteList(w http.ResponseWriter, r *http.Request) {
	list, err := s.settings.RouteList()
	if err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	out := make([]routeInfo, 0, len(list))
	for _, route := range list {
		out = append(out, toRouteInfo(route))
	}
	writeJSON(w, http.StatusOK, out)
}

// routeTargetInput 是添加、修改路由时提交的一个目标。
type routeTargetInput struct {
	Upstream string `json:"upstream"`
	Model    string `json:"model"`
	// Weight 是权重，不写时按 1 算。要一个只做备用的目标，得明确写 0。
	Weight *int `json:"weight"`
}

// defaultWeight 是提交时没写权重的目标的权重。
const defaultWeight = 1

// routeBody 是添加、修改路由时提交的内容。修改时以路径里的名字为准，这里的 Name 不用管。
type routeBody struct {
	Name    string             `json:"name"`
	Targets []routeTargetInput `json:"targets"`
}

func (b routeBody) route() routing.Route {
	targets := make([]routing.Target, 0, len(b.Targets))
	for _, t := range b.Targets {
		weight := defaultWeight
		if t.Weight != nil {
			weight = *t.Weight
		}
		targets = append(targets, routing.Target{Upstream: t.Upstream, Model: t.Model, Weight: weight})
	}
	return routing.Route{Name: b.Name, Targets: targets}
}

// handleRouteAdd 是 POST /api/v1/routes：添加一条路由。添加之后，用它的名字来的请求马上按它走。
func (s *Server) handleRouteAdd(w http.ResponseWriter, r *http.Request) {
	var body routeBody
	if !decodeJSONBodyLimit(w, r, &body, maxRoutesBody) {
		return
	}
	route, err := s.settings.AddRoute(body.route(), s.actor(r))
	if err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toRouteInfo(route))
}

// handleRouteUpdate 是 PUT /api/v1/routes/{name...}：修改一条路由的目标。名字是它的标识，不能改。
func (s *Server) handleRouteUpdate(w http.ResponseWriter, r *http.Request) {
	var body routeBody
	if !decodeJSONBodyLimit(w, r, &body, maxRoutesBody) {
		return
	}
	name := r.PathValue("name")
	route, err := s.settings.UpdateRoute(name, body.route().Targets, s.actor(r))
	if err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, toRouteInfo(route))
}

// handleRouteDelete 是 DELETE /api/v1/routes/{name...}：删除一条路由。
// 之后用这个模型名来的请求，按没有路由的办法找上游。
func (s *Server) handleRouteDelete(w http.ResponseWriter, r *http.Request) {
	if err := s.settings.DeleteRoute(r.PathValue("name"), s.actor(r)); err != nil {
		s.writeSettingsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, okBody{OK: true})
}

// routeLookup 是 GET /api/v1/routes/lookup?model=… 的响应：一个模型名的去处。
type routeLookup struct {
	// Model 是被查询的模型名。
	Model string `json:"model"`
	// Via 是去处的来路：route（命中了路由）或者 upstream（按模型名直接找到了上游）；哪里都去不了时没有这个字段。
	Via string `json:"via,omitempty"`
	// Route 是命中的路由，每个目标带着它被第一个选中的比例；没有命中时没有这个字段。
	Route *routeDetail `json:"route,omitempty"`
	// Upstream 是按模型名直接找上游时会交给哪个上游。
	Upstream string `json:"upstream,omitempty"`
	// Error 说明为什么哪里都去不了（没有上游、找不到模型、问不到模型列表）；能去时没有这个字段。
	Error string `json:"error,omitempty"`
}

// handleRouteLookup 是 GET /api/v1/routes/lookup?model=…：查一个模型名的去处，供控制台「查一查」。
// 查不到不算错误：原因写在响应的 error 里，照样回 200。
func (s *Server) handleRouteLookup(w http.ResponseWriter, r *http.Request) {
	model := r.URL.Query().Get("model")
	if model == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Message: "缺少参数 model"})
		return
	}
	got := s.gateway.Lookup(r.Context(), model)
	out := routeLookup{Model: got.Model, Via: got.Via, Upstream: got.Upstream, Error: got.Error}
	if got.Route.Name != "" {
		out.Route = &routeDetail{Name: got.Route.Name, Targets: routeTargets(got.Route)}
	}
	writeJSON(w, http.StatusOK, out)
}
