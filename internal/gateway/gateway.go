// Package gateway 是转发的编排：把对话、向量这类请求交给合适的上游。
//
// 它把几个部分串起来：按模型名选去处（命中路由时是路由的目标，否则直接按模型名找上游）
// → 消息体的结构转换（只有对话有）→ 调用上游的适配器。向量这类原样转发的请求见 Relay。
// 这几部分各自不知道对方的存在，换入口协议、加上游类型、加转换规则都只需要改自己那一块。
package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"strings"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// transformRecordCapacity 是最多保留多少条转换记录。记录存在内存里，网关重启后清空。
const transformRecordCapacity = 200

// failureBriefLen 是附在错误说明里的「其余目标为什么失败」每一条的最长长度（按字符数算）。
// 只是让人知道还试过谁，用不着带上游给出的全文。
const failureBriefLen = 200

// 去处的来路，见 Lookup 的 Via。
const (
	// ViaRoute 表示模型名命中了路由。
	ViaRoute = "route"
	// ViaUpstream 表示按模型名直接找到了上游。
	ViaUpstream = "upstream"
)

// Service 负责把请求转发给上游。
type Service struct {
	upstreams *upstream.Manager
	routes    *routing.Table
	models    *modelIndex
	transform *transform.Transformer
	records   *transform.Records
	// draw 在一条路由有权重的目标里抽签，返回一个小于 n 的数。测试里换成固定的数。
	draw func(n int) int
	// logger 记故障转移的过程。
	logger *slog.Logger
}

// New 建立转发服务。routes 是全部路由，为 nil 时没有路由，模型名一律直接找上游；
// transformer 为 nil 时只用内置规则、不带配置里的覆盖。
func New(upstreams *upstream.Manager, routes *routing.Table, transformer *transform.Transformer) *Service {
	if routes == nil {
		// 空的路由表不会出错
		routes, _ = routing.New(nil)
	}
	if transformer == nil {
		// 空的配置不会出错
		transformer, _ = transform.New(transform.Config{})
	}
	return &Service{
		upstreams: upstreams,
		routes:    routes,
		models:    newModelIndex(upstreams, modelCacheTTL),
		transform: transformer,
		records:   transform.NewRecords(transformRecordCapacity),
		draw:      rand.IntN,
		logger:    slog.Default(),
	}
}

// LogTo 指定记过程日志（故障转移）的 logger。在开始处理请求之前调用。
func (s *Service) LogTo(logger *slog.Logger) {
	if logger != nil {
		s.logger = logger
	}
}

// Target 是一次请求最终去的地方。
type Target struct {
	Upstream upstream.Upstream
	// Model 是在上游那边使用的模型名。
	Model string
}

// Call 是一次准备好的调用：去处已经选定，随时可以发出去。
// 对话请求在这时已经按那边的模型做过结构转换，Family、Before、After、Changes 说明转换的情况；
// 原样转发的请求（向量这些）没有这一步，这几个字段是空的。
type Call struct {
	Target Target
	// Family 是模型被认成的家族，认不出时为空。
	Family string
	// Before 与 After 是结构转换前、后的角色序列，如 "user, system, user"。
	Before string
	After  string
	// Changes 是转换规则对这次请求做的改动，用于转换记录。
	Changes []transform.Change
	// ReplyType 是上游应答的类型（Content-Type）。只有应答不是 JSON 对象、也不是事件流的接口有它——
	// 转写出来的文字（json、text、srt 这些格式不一样）、语音合成的音频：这些应答原样交回，类型也只能照上游的写。
	// 其余的接口为空，应答的类型由入口那一层按入口协议决定。适配器在交出第一段应答之前说明它。
	ReplyType string

	// provider 与 relayer 是发这次调用要用的适配器：对话用前者，原样转发的请求用后者。
	provider upstream.ChatProvider
	relayer  upstream.RelayProvider
}

// Prepare 按请求里的模型名选出去处，对请求做结构转换（会就地修改 req），并记一条转换记录，返回随时可以发出去的调用。
// trace 是这次请求的追踪标识，写进转换记录，用来和访问日志对照。选不出去处时返回 *llm.Error。
//
// 命中路由时只准备排在第一位的那个目标（有权重的按原来的先后），也不做故障转移：真正转发走 Chat。
func (s *Service) Prepare(ctx context.Context, req *llm.ChatRequest, trace string) (*Call, error) {
	p, err := s.plan(ctx, req.Model, nil)
	if err != nil {
		return nil, err
	}
	return s.prepare(p.targets[0], p.route, req, trace, true)
}

// plan 是一次请求的去向。
type plan struct {
	// route 是命中的路由名；按模型名直接找上游时为空。
	route string
	// targets 是依次要尝试的目标：命中路由时按这一次抽签的先后排好，其余情况只有一个。
	targets []Target
}

// plan 决定一次请求去哪里。模型名命中路由时，是路由的目标：有权重的按权重抽签排先后，备用的排在最后；
// 没有命中时按模型名直接找上游，只有一个目标。一个去处都定不下来时返回 *llm.Error。
func (s *Service) plan(ctx context.Context, model string, draw func(n int) int) (plan, error) {
	if r, ok := s.routes.Lookup(model); ok {
		p := plan{route: r.Name}
		for _, t := range routing.Order(r.Targets, draw) {
			u, ok := s.upstreams.Get(t.Upstream)
			if !ok {
				continue
			}
			// 没写上游模型名的，就按路由名去要这个模型
			target := Target{Upstream: u, Model: t.Model}
			if target.Model == "" {
				target.Model = r.Name
			}
			p.targets = append(p.targets, target)
		}
		if len(p.targets) == 0 {
			// 路由在保存和删除上游时都对着检查过，走到这里说明配置被绕过接口改动了
			return plan{}, llm.NewError(http.StatusServiceUnavailable, llm.TypeServer, "route_unavailable",
				fmt.Sprintf("路由 %s 的目标都指向了不存在的上游", r.Name))
		}
		return p, nil
	}
	target, err := s.resolve(ctx, model)
	if err != nil {
		return plan{}, err
	}
	return plan{targets: []Target{target}}, nil
}

// chatProviderFor 取这类上游的对话适配器。做成变量只是为了测试里能换成假的。
var chatProviderFor = upstream.ChatProviderFor

// prepare 为一个目标准备一次调用：请求按这个目标那边的模型做结构转换（会就地修改 req），并记一条转换记录。
// countHits 为 false 时转换不计规则的命中次数。目标的上游类型不支持对话时返回 *llm.Error（501），这时请求还没有发出去。
func (s *Service) prepare(target Target, route string, req *llm.ChatRequest, trace string, countHits bool) (*Call, error) {
	provider, ok := chatProviderFor(target.Upstream)
	if !ok {
		return nil, upstreamUnsupported(target, "对话")
	}
	requested := req.Model
	req.Model = target.Model
	call := s.convert(target.Model, target.Upstream.Type, req, !countHits)
	call.Target, call.provider = target, provider
	s.records.Add(transform.Record{
		RequestID: trace, Requested: requested, Model: target.Model, Route: route,
		Family: call.Family, Upstream: target.Upstream.ID,
		Before: call.Before, After: call.After, Changes: call.Changes,
	})
	return call, nil
}

// Chat 把一次对话请求发给上游，应答原样交给 emit：非流式时是完整的应答体，交一次；流式时每读到一行交一次。
// emit 的第一个参数说明这一段输出来自哪个目标。
//
// 模型名命中路由时，这次请求有好几个可能的去处。先试排在第一位的；它在开工之前就失败了——连不上、返回了错误、
// 应答的格式不对——就换下一个，每个目标最多试一次。已经给调用方写出过内容之后不再换：流到一半的响应没法从头再来。
// 按模型名直接找上游时只有一个去处，失败就是失败，和没有路由时一样。
//
// 全部目标都失败时，返回第一个目标的错误，说明里附上其余目标失败的原因。请求本身的问题（不是哪个目标的错）
// 和调用方断开都不换目标。emit 自己返回的错误（调用方断开了）原样返回。
// req 不会被修改：每个目标拿到的是按它那边的模型转换过的副本。
//
// 返回的 Call 是应答的那一次；全部失败时是第一个真正发出去过的尝试，选不出去处时为 nil。
func (s *Service) Chat(ctx context.Context, req *llm.ChatRequest, trace string, emit func(*Call, []byte) error) (*Call, error) {
	p, err := s.plan(ctx, req.Model, s.draw)
	if err != nil {
		return nil, err
	}
	counted := false // 这次请求的规则命中记过没有
	return dispatch(ctx, s, p, trace, emit, func(target Target, emit func(*Call, []byte) error) (*Call, bool, error) {
		// 每个目标各拿一份副本：结构转换会就地修改请求，而各个目标那边的模型可能属于不同的家族
		attempt := req.Clone()
		call, err := s.prepare(target, p.route, attempt, trace, !counted)
		if err != nil {
			// 这个目标用不上（比如它的上游不支持对话）：换下一个
			return nil, true, err
		}
		// 规则的命中按请求记，不按尝试记：一次请求只记第一次
		counted = true
		emitted := false
		fromUpstream, err := call.chat(ctx, attempt, func(chunk []byte) error {
			emitted = true
			return emit(call, chunk)
		})
		if err != nil {
			s.records.Fail(trace, target.Upstream.ID, err.Error())
		}
		// 不怪这个目标（请求本身的问题，或者调用方断开了），或者已经给调用方写出过内容：换了目标也没用，或者没法换
		return call, fromUpstream && !emitted && ctx.Err() == nil, err
	})
}

// dispatch 依次试 plan 里的目标，直到有一个成功；对话和原样转发的请求共用这一段。
//
// run 对一个目标准备并发送一次尝试，应答交给 emit。失败时它用第二个返回值说明换下一个目标有没有用。
// 全部目标都失败时，返回第一个目标的错误，说明里附上其余目标失败的原因。
// 返回的 Call 是应答的那一次；全部失败时是第一个真正发出去过的尝试，选不出去处时为 nil。
func dispatch(ctx context.Context, s *Service, p plan, trace string, emit func(*Call, []byte) error,
	run func(target Target, emit func(*Call, []byte) error) (call *Call, retry bool, err error)) (*Call, error) {
	var (
		sent     *Call           // 第一个真正发出去过的尝试：全部失败时按它来说明
		failures []targetFailure // 失败过的尝试，按先后
	)
	for i, target := range p.targets {
		call, retry, err := run(target, emit)
		if err == nil {
			return call, nil
		}
		if sent == nil {
			sent = call
		}
		if !retry {
			return call, err
		}
		failures = append(failures, targetFailure{target: target, err: err})
		if i < len(p.targets)-1 {
			s.logger.Warn("目标失败，换下一个", "requestId", trace, "route", p.route,
				"upstream", target.Upstream.ID, "model", target.Model,
				"attempt", i+1, "of", len(p.targets), "err", err.Error())
		}
	}
	err := failures[0].err
	if len(failures) > 1 {
		err = withOtherFailures(err, failures[1:])
	}
	return sent, err
}

// targetFailure 是一次失败的尝试。
type targetFailure struct {
	target Target
	err    error
}

// withOtherFailures 在错误的说明后面附上其余目标失败的原因：调用方和看日志的人据此知道别的目标也试过、为什么不成。
// 只处理能直接交给调用方的 *llm.Error，别的错误原样返回。
func withOtherFailures(err error, rest []targetFailure) error {
	var e *llm.Error
	if !errors.As(err, &e) {
		return err
	}
	parts := make([]string, 0, len(rest))
	for _, f := range rest {
		parts = append(parts, f.target.label()+": "+brief(f.err.Error(), failureBriefLen))
	}
	out := *e
	out.Message = fmt.Sprintf("%s（这条路由的其它目标也试过了，同样失败：%s）", e.Message, strings.Join(parts, "；"))
	return &out
}

// label 是目标在说明文字里的叫法，如「上游 gpu-1 上的模型 qwen2.5:7b」。
func (t Target) label() string {
	return fmt.Sprintf("上游 %s 上的模型 %s", t.Upstream.ID, t.Model)
}

// brief 把一段说明截到 n 个字符以内，超出的部分换成省略号。
func brief(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "…"
}

// convert 对请求做结构转换，记下转换前后的角色序列和改动。inspect 为 true 时不计规则的命中次数。
func (s *Service) convert(model, providerType string, req *llm.ChatRequest, inspect bool) *Call {
	call := &Call{Family: s.transform.Family(model), Before: transform.Roles(req.Messages)}
	ctx := transform.Context{ProviderType: providerType, Model: model, Family: call.Family}
	if inspect {
		call.Changes = s.transform.Inspect(ctx, req)
	} else {
		call.Changes = s.transform.Apply(ctx, req)
	}
	call.After = transform.Roles(req.Messages)
	return call
}

// Preview 是「试一试」的结果：一个请求发出去之前会被怎么转换。
type Preview struct {
	// Model 是转换时依据的模型名：定得下去处时，是那边使用的模型名。
	Model string
	// Family 是模型被认成的家族，认不出时为空。
	Family string
	// Upstream 是这个请求会交给哪个上游；定不下去处时为空。
	Upstream string
	// Route 是命中的路由名；没有命中时为空。
	Route string
	// RouteTargets 是这条路由一共有几个目标，没有命中路由时为 0。试一试只看排在第一位的那个。
	RouteTargets int
	// Before 与 After 是结构转换前、后的角色序列。
	Before string
	After  string
	// Messages 是转换之后的消息。
	Messages []llm.Message
	Changes  []transform.Change
}

// Preview 对请求做结构转换，但不发给上游、不记转换记录、不计命中次数，供控制台「试一试」。
// 定不下去处也不算错：按调用方给的模型名照常转换，只是没有上游信息。会就地修改 req。
// 模型名命中路由时，按排在第一位的那个目标转换：一个路由的各个目标可能是不同的模型，会用到不同的规则。
func (s *Service) Preview(ctx context.Context, req *llm.ChatRequest) Preview {
	out := Preview{}
	model, providerType, target := req.Model, "", ""
	if p, err := s.plan(ctx, req.Model, nil); err == nil {
		first := p.targets[0]
		model, providerType, target = first.Model, first.Upstream.Type, first.Upstream.ID
		out.Route = p.route
		if p.route != "" {
			out.RouteTargets = len(p.targets)
		}
	}
	req.Model = model
	call := s.convert(model, providerType, req, true)
	out.Model, out.Family, out.Upstream = model, call.Family, target
	out.Before, out.After, out.Messages, out.Changes = call.Before, call.After, req.Messages, call.Changes
	return out
}

// Records 返回最近的转换记录，最新的在前。只记结构，不记消息内容。
func (s *Service) Records() []transform.Record {
	return s.records.List()
}

// Chat 把已经准备好的请求发给上游，应答原样交给 emit：非流式时是完整的应答体，交一次；流式时每读到一行交一次。
// 返回的错已经整理成可以交给调用方的错误；emit 自己返回的错误（调用方断开了）原样返回。
func (c *Call) Chat(ctx context.Context, req *llm.ChatRequest, emit func(chunk []byte) error) error {
	_, err := c.chat(ctx, req, emit)
	return err
}

// chat 和 Chat 一样，另外说明出错的来源：upstreamFailure 为 true 表示是这个目标的上游出了问题——连不上、
// 返回了错误、应答的格式不对——换一个目标可能就成了；为 false 表示是请求本身的问题或者调用方断开了。
func (c *Call) chat(ctx context.Context, req *llm.ChatRequest, emit func(chunk []byte) error) (upstreamFailure bool, err error) {
	return settle(c.provider.Chat(ctx, c.Target.Upstream, req, guarded(emit)), c.Target)
}

// guarded 包一层 emit：给它返回的错误打上标记，说明这是调用方的情况（断开了），不是上游的问题，
// 不能和上游的错误混在一起处理。
func guarded(emit func(chunk []byte) error) func(chunk []byte) error {
	return func(chunk []byte) error {
		if err := emit(chunk); err != nil {
			return &emitError{err: err}
		}
		return nil
	}
}

// settle 把适配器返回的错误整理成可以交给调用方的错误，并说明是不是这个目标的上游出了问题（换一个目标可能就好了）。
// emit 自己返回的错误（调用方断开了）原样返回；已经是给调用方的 *llm.Error 也原样返回。这两种都不怪目标。
func settle(err error, target Target) (upstreamFailure bool, out error) {
	if err == nil {
		return false, nil
	}
	var fromCaller *emitError
	if errors.As(err, &fromCaller) {
		return false, fromCaller.err
	}
	var callerErr *llm.Error
	if errors.As(err, &callerErr) {
		return false, err
	}
	var ue *upstream.Error
	return errors.As(err, &ue), translateUpstream(err, target)
}

// emitError 标记一个来自 emit 的错误。
type emitError struct {
	err error
}

func (e *emitError) Error() string {
	return "向调用方写出响应失败: " + e.err.Error()
}

func (e *emitError) Unwrap() error {
	return e.err
}

// translateUpstream 把上游适配器返回的错误整理成给调用方的错误；target 说明请求发给了谁。
// 对话和原样转发的请求共用这一套整理办法。
func translateUpstream(err error, target Target) error {
	var ue *upstream.Error
	if !errors.As(err, &ue) {
		// 不是上游适配器给的错误：网关内部的问题，不把细节透给调用方
		return llm.NewError(500, llm.TypeServer, "internal_error", "网关内部错误")
	}
	name := target.Upstream.ID
	switch {
	case errors.Is(err, upstream.ErrUnsupported):
		// 这类上游没有这个接口：请求没有发出去。说明的后半句由适配器给（「不支持重排接口」）
		return &llm.Error{
			Status: http.StatusNotImplemented, Type: llm.TypeServer, Code: "unsupported_upstream",
			Message: fmt.Sprintf("上游 %s 的类型 %s %s", name, target.Upstream.Type, ue.Message),
		}
	case errors.Is(err, upstream.ErrUnreachable):
		return &llm.Error{
			Status: http.StatusBadGateway, Type: llm.TypeUpstream, Code: "upstream_unreachable",
			Message: fmt.Sprintf("连不上上游 %s: %s", name, ue.Message),
		}
	case errors.Is(err, upstream.ErrBadResponse):
		// 适配器给的说明（比如「流在没有结束标记的情况下就断了」）对排查有用，原样带上
		return &llm.Error{
			Status: http.StatusBadGateway, Type: llm.TypeUpstream, Code: "upstream_bad_response",
			Message: fmt.Sprintf("上游 %s 的响应不是预期的格式: %s", name, ue.Message),
		}
	}

	// 上游收到了请求，但返回了错误
	detail := ue.UpstreamMessage
	if ue.Status == 0 {
		// 没有状态码：上游答应了请求，却在应答里报了错
		return &llm.Error{
			Status: http.StatusBadGateway, Type: llm.TypeUpstream, Code: "upstream_error",
			Message: fmt.Sprintf("上游 %s 在应答里返回了错误: %s", name, detail),
		}
	}
	switch ue.Status {
	case http.StatusBadRequest:
		return &llm.Error{
			Status: http.StatusBadRequest, Type: llm.TypeInvalidRequest,
			Message: fmt.Sprintf("上游拒绝了请求: %s", detail),
		}
	case http.StatusNotFound:
		return &llm.Error{
			Status: http.StatusNotFound, Type: llm.TypeInvalidRequest, Param: "model", Code: "model_not_found",
			Message: fmt.Sprintf("上游 %s 找不到模型 %s: %s", name, target.Model, detail),
		}
	case http.StatusUnauthorized, http.StatusForbidden:
		return &llm.Error{
			Status: http.StatusBadGateway, Type: llm.TypeUpstream, Code: "upstream_forbidden",
			Message: fmt.Sprintf("上游 %s 拒绝了网关的访问（HTTP %d）", name, ue.Status),
		}
	}
	return &llm.Error{
		Status: http.StatusBadGateway, Type: llm.TypeUpstream, Code: "upstream_error",
		Message: fmt.Sprintf("上游 %s 出错（HTTP %d）: %s", name, ue.Status, detail),
	}
}

// upstreamUnsupported 是「这个目标的上游不支持某个接口」的错误：这类上游的适配器压根没有这个能力，请求没有发出去。
// what 是接口在说明文字里的叫法，如「对话」「重排接口」。
func upstreamUnsupported(target Target, what string) *llm.Error {
	return llm.NewError(http.StatusNotImplemented, llm.TypeServer, "unsupported_upstream",
		fmt.Sprintf("上游 %s 的类型 %s 不支持%s", target.Upstream.ID, target.Upstream.Type, what))
}

// resolve 在模型名没有命中路由时，按模型名选出处理这次请求的上游。
func (s *Service) resolve(ctx context.Context, model string) (Target, error) {
	list := s.upstreams.List()
	switch len(list) {
	case 0:
		return Target{}, llm.NewError(http.StatusServiceUnavailable, llm.TypeServer, "no_upstream", "网关还没有添加上游")
	case 1:
		// 只有一个上游时直接交给它，模型名原样传过去：模型存不存在由上游自己说了算
		return Target{Upstream: list[0], Model: model}, nil
	}

	// 有多个上游时，按配置顺序找第一个有这个模型的上游
	reachable := 0
	for _, u := range list {
		models, err := s.models.List(ctx, u.ID)
		if err != nil {
			continue
		}
		reachable++
		for _, m := range models {
			if m.ID == model {
				return Target{Upstream: u, Model: model}, nil
			}
		}
	}
	if reachable == 0 {
		return Target{}, llm.NewError(http.StatusBadGateway, llm.TypeUpstream, "upstream_unreachable",
			"有多个上游，但一个都问不到模型列表，没法判断该把请求发给谁")
	}
	return Target{}, modelNotFound(model)
}

// Rules 返回全部内置规则的说明和当前状态（含命中次数）。
func (s *Service) Rules() []transform.RuleInfo {
	return s.transform.Rules()
}

// Families 返回全部内置的模型家族，连同各自会用上的规则。
func (s *Service) Families() []transform.FamilyInfo {
	return s.transform.Families()
}

// Lookup 是一个模型名的去处，供控制台「查一查」：用这个模型名来的请求会交给谁。
type Lookup struct {
	// Model 是被查询的模型名。
	Model string
	// Via 是去处的来路：ViaRoute（命中了路由）或者 ViaUpstream（按模型名直接找到了上游）；哪里都去不了时为空。
	Via string
	// Route 是命中的路由；Shares 是它的每个目标被第一个选中的比例，和 Route.Targets 一一对应。没有命中路由时 Route 是零值。
	Route  routing.Route
	Shares []float64
	// Upstream 是按模型名直接找上游时会交给哪个上游；命中的是路由、或者哪里都去不了时为空。
	Upstream string
	// Error 说明为什么哪里都去不了；能去时为空。
	Error string
}

// Lookup 查一个模型名的去处。直接找上游时要对照各上游的模型列表（短时间内重复查用缓存）；
// 问不到、找不到都不算这里的错误，原因写在结果的 Error 里。
func (s *Service) Lookup(ctx context.Context, model string) Lookup {
	if r, ok := s.routes.Lookup(model); ok {
		return Lookup{Model: model, Via: ViaRoute, Route: r, Shares: routing.Shares(r.Targets)}
	}
	target, err := s.resolve(ctx, model)
	if err != nil {
		// resolve 给的说明本来就是写给使用者看的，原样带上
		return Lookup{Model: model, Error: err.Error()}
	}
	return Lookup{Model: model, Via: ViaUpstream, Upstream: target.Upstream.ID}
}
