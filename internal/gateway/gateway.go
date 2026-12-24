// Package gateway 是转发的编排：把一次对话请求交给合适的上游。
//
// 它把几个部分串起来：按模型名选上游 → 消息体的结构转换 → 调用上游的对话适配器。
// 这几部分各自不知道对方的存在，换入口协议、加上游类型、加转换规则都只需要改自己那一块。
package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// Service 负责把请求转发给上游。
type Service struct {
	upstreams *upstream.Manager
	models    *modelIndex
}

// New 建立转发服务。modelCacheTTL 小于等于 0 时用默认值。
func New(upstreams *upstream.Manager) *Service {
	return &Service{upstreams: upstreams, models: newModelIndex(upstreams, modelCacheTTL)}
}

// Target 是一次请求最终去的地方。
type Target struct {
	Upstream upstream.Upstream
	// Model 是在上游那边使用的模型名。
	Model string
}

// Call 是一次准备好的调用：上游已经选定，请求也已经转换过，随时可以发出去。
type Call struct {
	Target Target
	// Changes 是转换规则对这次请求做的改动，用于转换记录。
	Changes []transform.Change

	provider upstream.ChatProvider
}

// Prepare 按请求里的模型名选出上游，并对请求做结构转换（会就地修改 req）。
// 选不出上游时返回 *llm.Error。
func (s *Service) Prepare(ctx context.Context, req *llm.ChatRequest) (*Call, error) {
	target, err := s.resolve(ctx, req.Model)
	if err != nil {
		return nil, err
	}
	provider, ok := upstream.ChatProviderFor(target.Upstream)
	if !ok {
		return nil, llm.NewError(500, llm.TypeServer, "unsupported_upstream",
			fmt.Sprintf("上游 %s 的类型 %s 不支持对话", target.Upstream.ID, target.Upstream.Type))
	}
	req.Model = target.Model
	changes := transform.Apply(transform.Context{ProviderType: target.Upstream.Type, Model: target.Model}, req)
	return &Call{Target: target, Changes: changes, provider: provider}, nil
}

// Chat 把已经准备好的请求发给上游，结果以事件的形式交给 emit。
// 返回的错已经整理成可以交给调用方的错误；emit 自己返回的错误（调用方断开了）原样返回。
func (c *Call) Chat(ctx context.Context, req *llm.ChatRequest, emit func(llm.StreamEvent) error) error {
	err := c.provider.Chat(ctx, c.Target.Upstream, req, func(ev llm.StreamEvent) error {
		// 给 emit 的错误打上标记：它说明的是调用方的情况，不是上游的问题，不能和上游的错误混在一起处理
		if err := emit(ev); err != nil {
			return &emitError{err: err}
		}
		return nil
	})
	if err == nil {
		return nil
	}
	var fromCaller *emitError
	if errors.As(err, &fromCaller) {
		return fromCaller.err
	}
	var callerErr *llm.Error
	if errors.As(err, &callerErr) {
		return err
	}
	return c.translate(err)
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

// translate 把上游适配器返回的错误整理成给调用方的错误。
func (c *Call) translate(err error) error {
	var ue *upstream.Error
	if !errors.As(err, &ue) {
		// 不是上游适配器给的错误：网关内部的问题，不把细节透给调用方
		return llm.NewError(500, llm.TypeServer, "internal_error", "网关内部错误")
	}
	name := c.Target.Upstream.ID
	switch {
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
	switch ue.Status {
	case http.StatusBadRequest:
		return &llm.Error{
			Status: http.StatusBadRequest, Type: llm.TypeInvalidRequest,
			Message: fmt.Sprintf("上游拒绝了请求: %s", detail),
		}
	case http.StatusNotFound:
		return &llm.Error{
			Status: http.StatusNotFound, Type: llm.TypeInvalidRequest, Param: "model", Code: "model_not_found",
			Message: fmt.Sprintf("上游 %s 找不到模型 %s: %s", name, c.Target.Model, detail),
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

// resolve 按模型名选出处理这次请求的上游。
func (s *Service) resolve(ctx context.Context, model string) (Target, error) {
	list := s.upstreams.List()
	switch len(list) {
	case 0:
		return Target{}, llm.NewError(http.StatusServiceUnavailable, llm.TypeServer, "no_upstream", "网关还没有配置上游")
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
	return Target{}, &llm.Error{
		Status: http.StatusNotFound, Type: llm.TypeInvalidRequest, Param: "model", Code: "model_not_found",
		Message: fmt.Sprintf("模型不存在: %s", model),
	}
}
