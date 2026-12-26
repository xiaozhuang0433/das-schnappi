package gateway

import (
	"context"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// relayProviderFor 取这类上游的原样转发适配器。做成变量只是为了测试里能换成假的。
var relayProviderFor = upstream.RelayProviderFor

// Relay 把一次原样转发的请求（向量这类网关不解释正文的请求）发给上游，应答原样交给 emit：
// 非流式时是完整的应答体，交一次；流式时每读到一段交一次。emit 的第一个参数说明这一段输出来自哪个目标。
// 语音合成这类应答不是 JSON 的接口，上游应答的类型记在返回的 Call 的 ReplyType 上。
//
// 去处的选择和 Chat 一样：模型名命中路由时是路由的目标（有权重的抽过签，备用的排在最后），否则按模型名直接找上游。
// 故障转移也和 Chat 一样，只发生在开工之前：排在前的目标失败了——连不上、返回了错误、应答的格式不对——就换下一个，
// 每个目标最多试一次；已经给调用方写出过内容之后不换。非流式的请求（向量）结果一次性回来，任何失败都在交出结果之前，
// 所以只要失败就换。调用方断开不换目标。
//
// 全部目标都失败时，返回第一个目标的错误，说明里附上其余目标失败的原因。这时返回的 Call 不是 nil：
// 它的 Target 是第一个真正发出去过的尝试，用来在响应头和日志里说明请求发给了谁。选不出去处时 Call 为 nil。
//
// 这类请求没有网关要解释的消息结构：不做结构转换，也不留转换记录，返回的 Call 里只有 Target 有意义。
//
// 上游不支持这个接口时（这类上游没有这个能力，比如 Ollama 没有重排）回 501：请求没有发出去，所以排在它后面的目标照样会试。
func (s *Service) Relay(ctx context.Context, req *llm.RelayRequest, trace string, emit func(*Call, []byte) error) (*Call, error) {
	p, err := s.plan(ctx, req.Model, s.draw)
	if err != nil {
		return nil, err
	}
	return dispatch(ctx, s, p, trace, emit, func(target Target, emit func(*Call, []byte) error) (*Call, bool, error) {
		provider, ok := relayProviderFor(target.Upstream)
		if !ok || !provider.Supports(req.Endpoint) {
			// 这个目标用不上：它的上游类型没有原样转发的能力，或者没有这个接口（比如 Ollama 没有重排）。
			// 请求没有发出去，换下一个
			return nil, true, upstreamUnsupported(target, req.Endpoint.Name())
		}
		call := &Call{Target: target, relayer: provider}
		// 改的是副本上的模型名，不动调用方传进来的请求
		attempt := *req
		attempt.Model = target.Model
		emitted := false
		sink := upstream.Sink{
			Chunk: guarded(func(chunk []byte) error {
				emitted = true
				return emit(call, chunk)
			}),
			Type: func(contentType string) { call.ReplyType = contentType },
		}
		fromUpstream, err := call.relay(ctx, &attempt, sink)
		// 已经给调用方写出过内容（换了也没法从头再来），或者调用方断开了（换了也没人接收）：不换目标
		return call, fromUpstream && !emitted && ctx.Err() == nil, err
	})
}

// relay 把原样转发的请求发给这个目标的上游，应答交给 sink（应答的类型记在 Call.ReplyType 上）。
// 出错时返回的错误已经整理成可以交给调用方的；
// 第一个返回值说明是不是这个目标的上游出了问题（见 Call.chat）。
func (c *Call) relay(ctx context.Context, req *llm.RelayRequest, sink upstream.Sink) (bool, error) {
	return settle(c.relayer.Relay(ctx, c.Target.Upstream, req, sink), c.Target)
}
