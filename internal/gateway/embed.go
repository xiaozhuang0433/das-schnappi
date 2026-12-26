package gateway

import (
	"context"
	"fmt"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// embedProviderFor 取这类上游的向量适配器。做成变量只是为了测试里能换成假的。
var embedProviderFor = upstream.EmbedProviderFor

// Embedding 是一次向量请求的结果，连同应答它的目标。
type Embedding struct {
	// Target 是应答这次请求的上游，和它那边的模型名。
	Target Target
	// Body 是上游的应答体，原样（入口协议的格式），网关不解释它。
	Body []byte
}

// Embed 把一次向量请求发给上游。
//
// 去处的选择和 Chat 一样：模型名命中路由时是路由的目标（有权重的抽过签，备用的排在最后），否则按模型名直接找上游。
// 向量不是流式的，结果一次性回来，所以任何失败都发生在交出结果之前：排在前的目标失败了——连不上、返回了错误、
// 应答的格式不对——就换下一个，每个目标最多试一次。调用方断开不换目标。
//
// 全部目标都失败时，返回第一个目标的错误，说明里附上其余目标失败的原因。这时返回的 Embedding 不是 nil：
// 它的 Target 是第一个试过的目标，Body 是空的，用来在响应头和日志里说明请求发给了谁。选不出去处时 Embedding 为 nil。
//
// 向量请求没有消息结构，不做结构转换，也不留转换记录。
func (s *Service) Embed(ctx context.Context, req *llm.EmbedRequest, trace string) (*Embedding, error) {
	p, err := s.plan(ctx, req.Model, s.draw)
	if err != nil {
		return nil, err
	}
	var (
		first    *Embedding      // 第一个真正发出去过的尝试：全部失败时按它来说明
		failures []targetFailure // 失败过的尝试，按先后
	)
	for i, target := range p.targets {
		provider, ok := embedProviderFor(target.Upstream)
		if !ok {
			err = llm.NewError(500, llm.TypeServer, "unsupported_upstream",
				fmt.Sprintf("上游 %s 的类型 %s 不支持向量", target.Upstream.ID, target.Upstream.Type))
		} else {
			// 改的是副本上的模型名，不动调用方传进来的请求
			attempt := *req
			attempt.Model = target.Model
			var body []byte
			body, err = provider.Embed(ctx, target.Upstream, &attempt)
			if err == nil {
				return &Embedding{Target: target, Body: body}, nil
			}
			if first == nil {
				first = &Embedding{Target: target}
			}
			if ctx.Err() != nil {
				// 调用方断开了：换了目标也没用
				return first, translateUpstream(err, target)
			}
			err = translateUpstream(err, target)
		}
		failures = append(failures, targetFailure{target: target, err: err})
		if i < len(p.targets)-1 {
			s.logger.Warn("目标失败，换下一个", "requestId", trace, "route", p.route,
				"upstream", target.Upstream.ID, "model", target.Model,
				"attempt", i+1, "of", len(p.targets), "err", err.Error())
		}
	}
	err = failures[0].err
	if len(failures) > 1 {
		err = withOtherFailures(err, failures[1:])
	}
	return first, err
}
