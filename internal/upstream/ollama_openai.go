package upstream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/openai"
)

// 数据面走 Ollama 的 OpenAI 兼容接口（/v1/chat/completions、/v1/completions、/v1/embeddings）：请求和应答都是 OpenAI 格式。
// 网关把请求原样发过去（只换模型名，对话还换成转换之后的消息），应答原样交回来，不解释它。
// 探测、列模型这些管理接口仍然走 Ollama 自己的接口（/api/version、/api/tags），拿得到版本号和模型的详细信息。

// modelClient 是数据面请求用的 client：要等模型加载、生成可能要几分钟，不设整体超时，由请求的 ctx 控制。
func (p *ollamaProvider) modelClient() *http.Client {
	if p.chatClient != nil {
		return p.chatClient
	}
	return p.client
}

// Chat 把对话请求发给上游。
//
// 非流式时把完整的应答体交给 emit 一次；流式时每读到一行就交给 emit，读到哪里交到哪里。
// 应答是上游的原样应答（入口协议的格式），网关不解释它。
// 上游在应答里报了错（状态码是 200，应答体却是 {"error": …}）时按上游出错处理，不把它当成应答交出去。
// emit 返回错误（调用方已经断开）时立即停止，并把这个错误原样返回。
// 请求没有完成时返回 *Error，可以按 ErrUnreachable、ErrUpstream、ErrBadResponse 分类。
func (p *ollamaProvider) Chat(ctx context.Context, u Upstream, req *llm.ChatRequest, emit func(chunk []byte) error) error {
	return p.post(ctx, u, chatPath, "对话响应", openai.EncodeChatRequest(req, req.Model), req.Stream, emit)
}

// Relay 把向量、文本补全这类原样转发的请求发给上游：只把模型名换成上游那边的，其余的原样发过去；
// 应答交给 emit（入口协议的格式，原样），网关不解释它。出错的分类和 Chat 一样。
func (p *ollamaProvider) Relay(ctx context.Context, u Upstream, req *llm.RelayRequest, emit func(chunk []byte) error) error {
	target, ok := relayPaths[req.Endpoint]
	if !ok {
		return fmt.Errorf("没有登记这个接口: %s", req.Endpoint)
	}
	return p.post(ctx, u, target.path, target.what, openai.EncodeRelayRequest(req, req.Model), req.Stream, emit)
}

// chatPath 是对话接口的地址；relayPaths 是各个原样转发的接口的地址，连同出错时对它的应答的叫法。
const chatPath = "/v1/chat/completions"

var relayPaths = map[llm.Endpoint]struct{ path, what string }{
	llm.EndpointEmbeddings:  {"/v1/embeddings", "向量响应"},
	llm.EndpointCompletions: {"/v1/completions", "补全响应"},
}

// post 把请求体发给上游的一个 OpenAI 格式接口，应答交给 emit：非流式是完整的应答体，交一次；流式每读到一行交一次。
func (p *ollamaProvider) post(ctx context.Context, u Upstream, path, what string, body []byte, stream bool, emit func(chunk []byte) error) error {
	accept := "application/json"
	if stream {
		accept = "text/event-stream"
	}
	resp, err := p.send(p.modelClient(), ctx, u, http.MethodPost, path, body, accept)
	if err != nil {
		return err
	}
	defer resp.Close()
	if !stream {
		out, err := readReply(resp, what)
		if err != nil {
			return readFailure(ctx, err)
		}
		return emit(out)
	}
	return relayStream(ctx, resp, emit)
}

// relayStream 一行一行地转交上游的流，不攒、不改。
// 下面几种情况不把读到的东西交出去，按失败处理：
//   - 第一行就不是事件流的写法（反向代理回的网页、一个普通的 JSON 应答）：按应答格式不对处理；它是一条错误时按上游出错处理；
//   - 流里的一条错误（data: {"error": …}）：按上游出错处理；
//   - 流在没有结束标记（data: [DONE]）的情况下就断了：按应答格式不对处理，之前交出去的行收不回来。
func relayStream(ctx context.Context, resp io.Reader, emit func(chunk []byte) error) error {
	reader := bufio.NewReader(resp)
	done := false
	first := true
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if first {
				first = false
				if failure := offStreamError(line); failure != nil {
					return failure
				}
			}
			if failure := streamError(line); failure != nil {
				return failure
			}
			if err := emit(line); err != nil {
				return err
			}
			if bytes.Equal(bytes.TrimSpace(line), []byte("data: [DONE]")) {
				done = true
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			if done {
				// 结束标记已经交出去了，之后的断开不影响结果
				return nil
			}
			return readFailure(ctx, err)
		}
	}
	if !done {
		return badResponse("上游的流在没有结束标记的情况下就断了")
	}
	return nil
}

// offStreamError 看流的第一行：它不是事件流的写法，说明上游没有按事件流应答。是一个 JSON 对象就是一条错误，按上游出错处理；
// 别的（网页之类）按应答格式不对处理。
func offStreamError(line []byte) error {
	if isEventLine(line) {
		return nil
	}
	if message, failed := errorIn(bytes.TrimSpace(line)); failed {
		return &Error{Kind: ErrUpstream, UpstreamMessage: message, Message: "上游没有按事件流应答，应答里是一条错误: " + message}
	}
	return badResponse("上游没有按事件流应答")
}

// isEventLine 判断流里的一行是不是事件流的写法：以 data: 这类字段名开头，或者是一行注释（以冒号开头）、一个空行。
func isEventLine(line []byte) bool {
	trimmed := bytes.TrimLeft(line, " \t\r\n")
	for _, field := range [][]byte{[]byte("data:"), []byte("event:"), []byte("id:"), []byte("retry:")} {
		if bytes.HasPrefix(trimmed, field) {
			return true
		}
	}
	return len(bytes.TrimSpace(trimmed)) == 0 || trimmed[0] == ':'
}

// streamError 看上游流里的一行是不是一条错误：data: 后面是一个顶层带 error 字段的 JSON 对象。
func streamError(line []byte) error {
	payload, ok := bytes.CutPrefix(bytes.TrimLeft(line, " \t"), []byte("data:"))
	if !ok {
		return nil
	}
	payload = bytes.TrimSpace(payload)
	// 先粗筛再解析：正常的行里多半没有 error 这个词
	if len(payload) == 0 || payload[0] != '{' || !bytes.Contains(payload, []byte(`"error"`)) {
		return nil
	}
	if message, failed := errorIn(payload); failed {
		return &Error{Kind: ErrUpstream, UpstreamMessage: message, Message: "上游的流里是一条错误: " + message}
	}
	return nil
}

// readReply 读完上游状态码为 200 的应答，确认它是一个正常的应答：是一个 JSON 对象，而且不是一条错误。
// 是就原样交出去（只去掉了两头的空白）；不是按应答格式不对处理，是一条错误按上游出错处理。
func readReply(resp io.Reader, what string) ([]byte, error) {
	out, err := io.ReadAll(resp)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(out)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, badResponse(what + "不是一个 JSON 对象")
	}
	if message, failed := errorIn(trimmed); failed {
		return nil, &Error{Kind: ErrUpstream, UpstreamMessage: message, Message: what + "里是一条错误: " + message}
	}
	return trimmed, nil
}

// errorIn 看一个 JSON 对象是不是一条错误：顶层带着 error 字段的就是。是的话返回里面写的说明。
// 上游出错时状态码一般不是 200，但流式应答已经开始后只能这样报错，个别情况下非流式的应答里也会这样。
func errorIn(object []byte) (string, bool) {
	var probe struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(object, &probe) != nil || len(probe.Error) == 0 || string(probe.Error) == "null" {
		return "", false
	}
	return errorMessage(object), true
}

// readFailure 把读上游应答时出的错归类：调用方已经断开的算连不上上游（请求确实没有完成），其余算应答格式不对。
func readFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return cancelled(ctx.Err())
	}
	var bad *Error
	if errors.As(err, &bad) {
		return bad
	}
	return badResponse("读上游的应答失败: " + err.Error())
}
