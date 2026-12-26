package server

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/openai"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
)

// 结构转换相关的管理接口。都在 /api/v1 下，需要登录。
const (
	// rulesPath 是 GET /api/v1/rules：规则库与模型家族。
	rulesPath = "/api/v1/rules"
	// rulesPreviewPath 是 POST /api/v1/rules/preview：拿一个对话请求试一次转换，不调用上游。
	rulesPreviewPath = "/api/v1/rules/preview"
	// rulesRecordsPath 是 GET /api/v1/rules/records：最近的转换记录。
	rulesRecordsPath = "/api/v1/rules/records"
	// maxRulesPreviewBody 是「试一试」请求体的上限：里面只有几条消息，用不了多大。
	maxRulesPreviewBody = 1 << 20
)

// ruleInfo 是规则库里的一条规则。
type ruleInfo struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Why         string `json:"why"`
	// Families 限定规则生效的模型家族；空数组表示对全部模型生效。
	Families []string `json:"families"`
	Enabled  bool     `json:"enabled"`
	// Configured 表示在控制台里改写过这条规则（和内置的默认范围不一样）。
	Configured bool     `json:"configured"`
	Models     []string `json:"models"`
	Except     []string `json:"except"`
	// Hits 是启动以来这条规则实际改动过的请求数。
	Hits int64 `json:"hits"`
}

// familyInfo 是规则库里的一个模型家族。
type familyInfo struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Examples []string `json:"examples"`
	// Source 说明依据是什么：对照了哪些模型的对话模板。
	Source string `json:"source"`
	// Note 是这些对话模板对消息结构的要求。
	Note string `json:"note"`
	// Custom 是在控制台里归到这个家族名下的模型（不算从模型名认出来的那些）。
	Custom []string `json:"custom"`
	// Rules 是这个家族的模型会应用的规则，按应用的先后排列。
	Rules []string `json:"rules"`
}

type rulesBody struct {
	Rules    []ruleInfo   `json:"rules"`
	Families []familyInfo `json:"families"`
}

// handleRules 是 GET /api/v1/rules：有哪些规则、各自对哪些模型生效、现在的状态，以及模型家族的说明。
func (s *Server) handleRules(w http.ResponseWriter, _ *http.Request) {
	rules := s.gateway.Rules()
	families := s.gateway.Families()
	body := rulesBody{
		Rules:    make([]ruleInfo, 0, len(rules)),
		Families: make([]familyInfo, 0, len(families)),
	}
	for _, r := range rules {
		body.Rules = append(body.Rules, toRuleInfo(r))
	}
	for _, f := range families {
		body.Families = append(body.Families, toFamilyInfo(f))
	}
	writeJSON(w, http.StatusOK, body)
}

func toRuleInfo(r transform.RuleInfo) ruleInfo {
	return ruleInfo{
		ID: r.ID, Title: r.Title, Description: r.Description, Why: r.Why,
		Families: orEmpty(r.Families), Enabled: r.Enabled, Configured: r.Configured,
		Models: orEmpty(r.Models), Except: orEmpty(r.Except), Hits: r.Hits,
	}
}

func toFamilyInfo(f transform.FamilyInfo) familyInfo {
	return familyInfo{
		ID: f.ID, Title: f.Title, Examples: orEmpty(f.Examples), Source: f.Source, Note: f.Note,
		Custom: orEmpty(f.Custom), Rules: orEmpty(f.Rules),
	}
}

type transformChange struct {
	Rule   string `json:"rule"`
	Detail string `json:"detail"`
}

// previewMessage 是转换之后的一条消息。
type previewMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// ToolCalls 是模型在这一轮发起的工具调用，只有 assistant 消息有。
	ToolCalls []previewToolCall `json:"tool_calls,omitempty"`
	// ToolName 是被执行的工具名，只有工具结果（role 为 tool）有。
	ToolName string `json:"tool_name,omitempty"`
}

// previewToolCall 是预览里的一次工具调用。不带 id：那是调用方和网关之间对应结果用的，和结构转换无关。
type previewToolCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// rulesPreview 是 POST /api/v1/rules/preview 的响应。
type rulesPreview struct {
	// Model 是转换时依据的模型名：定得下去处时，是上游那边的模型名。
	Model string `json:"model"`
	// Family 是模型被认成的家族，认不出时为空。
	Family string `json:"family"`
	// Upstream 是这个请求会交给哪个上游；定不下去处时没有这个字段。
	Upstream string `json:"upstream,omitempty"`
	// Route 是命中的路由名；没有命中路由时没有这个字段。
	Route string `json:"route,omitempty"`
	// RouteTargets 是命中的路由一共有几个目标。试一试只看排在第一位的那个：各个目标可能是不同的模型，用到的规则也不同。
	RouteTargets int `json:"routeTargets,omitempty"`
	// Before 与 After 是结构转换前、后的角色序列。
	Before   string            `json:"before"`
	After    string            `json:"after"`
	Messages []previewMessage  `json:"messages"`
	Changes  []transformChange `json:"changes"`
}

// handleRulesPreview 是 POST /api/v1/rules/preview：按 /v1/chat/completions 的请求体做一次结构转换，
// 返回转换之后的消息和改动说明。不调用上游，选不出上游也能试。
// 模型名命中路由时按排在第一位的那个目标转换，响应里说明命中的是哪条路由。
func (s *Server) handleRulesPreview(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRulesPreviewBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, errorBody{Message: "请求体太大"})
		} else {
			writeJSON(w, http.StatusBadRequest, errorBody{Message: "读取请求体失败"})
		}
		return
	}
	req, err := openai.DecodeChatRequest(body)
	if err != nil {
		// 这里是管理接口，错误按管理接口的格式回；说明本身（哪个参数有什么问题）原样带上。
		// 出问题的位置在数组里时（如第几条消息的哪个字段）一并写进说明：请求里有好几条消息，光说「消息必须有 role」不知道是哪一条
		var e *llm.Error
		if errors.As(err, &e) {
			message := e.Message
			if strings.Contains(e.Param, "[") {
				message = e.Param + ": " + message
			}
			writeJSON(w, e.Status, errorBody{Message: message})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorBody{Message: "请求体不是合法的对话请求"})
		return
	}

	got := s.gateway.Preview(r.Context(), req)
	messages := make([]previewMessage, 0, len(got.Messages))
	for _, m := range got.Messages {
		item := previewMessage{Role: string(m.Role), Content: m.Content, ToolName: m.Name}
		for _, call := range m.ToolCalls {
			item.ToolCalls = append(item.ToolCalls, previewToolCall{Name: call.Name, Arguments: call.Arguments})
		}
		messages = append(messages, item)
	}
	writeJSON(w, http.StatusOK, rulesPreview{
		Model: got.Model, Family: got.Family, Upstream: got.Upstream, Route: got.Route, RouteTargets: got.RouteTargets,
		Before: got.Before, After: got.After, Messages: messages, Changes: toChanges(got.Changes),
	})
}

// rulesRecord 是一条转换记录。
type rulesRecord struct {
	Time time.Time `json:"time"`
	// RequestID 和访问日志、X-Request-Id 响应头里的是同一个请求 ID。
	RequestID string `json:"requestId"`
	// RequestedModel 是调用方请求的模型名；它和 Model 不同时，说明请求经路由转发。
	RequestedModel string `json:"requestedModel"`
	Model          string `json:"model"`
	// Route 是命中的路由名；按模型名直接找上游时为空。
	Route    string            `json:"route"`
	Family   string            `json:"family"`
	Upstream string            `json:"upstream"`
	Before   string            `json:"before"`
	After    string            `json:"after"`
	Changes  []transformChange `json:"changes"`
	// Error 是这次尝试失败的原因；成功时为空。经路由转发时一次请求有每个试过的目标各一条记录。
	Error string `json:"error,omitempty"`
}

// handleRulesRecords 是 GET /api/v1/rules/records：最近的转换记录，最新的在前。
// 只记结构（角色序列和改动说明），不记消息内容；存在内存里，网关重启后清空。
func (s *Server) handleRulesRecords(w http.ResponseWriter, _ *http.Request) {
	source := s.gateway.Records()
	records := make([]rulesRecord, 0, len(source))
	for _, rec := range source {
		records = append(records, rulesRecord{
			Time: rec.Time, RequestID: rec.RequestID, RequestedModel: rec.Requested, Model: rec.Model,
			Route: rec.Route, Family: rec.Family, Upstream: rec.Upstream,
			Before: rec.Before, After: rec.After, Changes: toChanges(rec.Changes), Error: rec.Error,
		})
	}
	writeJSON(w, http.StatusOK, struct {
		Records []rulesRecord `json:"records"`
	}{Records: records})
}

func toChanges(changes []transform.Change) []transformChange {
	out := make([]transformChange, 0, len(changes))
	for _, c := range changes {
		out = append(out, transformChange{Rule: c.Rule, Detail: c.Detail})
	}
	return out
}

// orEmpty 让空列表在 JSON 里是 [] 而不是 null，前端用起来省事。
func orEmpty(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}
