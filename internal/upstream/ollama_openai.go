package upstream

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/openai"
)

// 数据面走 Ollama 的 OpenAI 兼容接口（/v1/chat/completions、/v1/completions、/v1/responses、/v1/embeddings、/v1/audio/… 这些）：
// 请求和应答都是 OpenAI 的格式（/v1/messages 是 Anthropic 的格式，也在那里）。
// 网关把请求原样发过去（只换模型名，对话还换成转换之后的消息），应答原样交回来，不解释它。
// Ollama 自己写法的那几个入口（/api/chat、/api/generate、/api/embed、/api/show）走它同名的接口，登记在同一张表里，做法完全一样。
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
	resp, err := p.post(ctx, u, chatTarget, openai.EncodeChatRequest(req, req.Model), "application/json", req.Stream)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return relayReply(ctx, resp, req.Stream, chatTarget, Sink{Chunk: emit})
}

// Supports 报告 Ollama 有没有 endpoint 这个接口：relayTargets 里登记了的才有（比如它有向量、没有重排）。
// Ollama 自己写法的四个接口（/api/chat 这些）只有 Ollama 有：别的类型的上游对它们一律是不支持（501）。
func (p *ollamaProvider) Supports(endpoint llm.Endpoint) bool {
	_, ok := relayTargets[endpoint]
	return ok
}

// Relay 把向量、文本补全、Responses、转写这类原样转发的请求发给上游：只把模型名换成上游那边的，其余的原样发过去；
// 应答交给 sink（入口协议的格式，原样），网关不解释它。出错的分类和 Chat 一样。
// Ollama 没有登记的接口（比如重排）不发请求，返回 ErrUnsupported；网关平时先问 Supports，走不到这里。
// 应答的类型要照上游的写的接口（语音合成的音频、Ollama 自己写法的事件流）在交出第一段之前调用 sink.Type 说明。
func (p *ollamaProvider) Relay(ctx context.Context, u Upstream, req *llm.RelayRequest, sink Sink) error {
	target, ok := relayTargets[req.Endpoint]
	if !ok {
		return &Error{Kind: ErrUnsupported, Message: "不支持" + req.Endpoint.Name()}
	}
	body, contentType := req.Forward(req.Model)
	resp, err := p.post(ctx, u, target, body, contentType, req.Stream)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return relayReply(ctx, resp, req.Stream, target, sink)
}

// upstreamTarget 是上游的一个数据面接口：地址、出错时对它的应答的叫法、非流式应答是什么写法，以及它的事件流是哪一种写法。
type upstreamTarget struct {
	path, what string
	// reply 是非流式应答的写法（见 replyKind）。零值是一个 JSON 对象。
	reply replyKind
	// format 是流式应答的写法。不是流式的接口用不到。
	format streamFormat
}

// replyKind 是上游一个接口的非流式应答是什么样子。
type replyKind int

const (
	// jsonReply：应答是一个 JSON 对象（向量、文本补全这些）。不是一个 JSON 对象、或者是一条错误时按出错处理。
	jsonReply replyKind = iota
	// textReply：应答是一段文字，也可能是一个 JSON 对象（转写的 text、srt 这些格式，和 json 格式）。
	// 类型照上游的写交回去；是一个带 error 的 JSON 对象时按上游出错处理。
	textReply
	// bytesReply：应答是二进制的内容（语音合成的音频），读到多少交多少，不去解释它。类型照上游的写。
	bytesReply
)

// chatPath 是对话接口的地址。
const chatPath = "/v1/chat/completions"

// chatTarget 是对话接口。
var chatTarget = upstreamTarget{path: chatPath, what: "对话响应", format: dataStream}

// relayTargets 是各个原样转发的接口。向量不是流式的，给它配的写法用不到。
// 重排（/v1/rerank）故意不登记：Ollama 没有这个接口。
var relayTargets = map[llm.Endpoint]upstreamTarget{
	llm.EndpointEmbeddings:    {path: "/v1/embeddings", what: "向量响应", format: dataStream},
	llm.EndpointCompletions:   {path: "/v1/completions", what: "补全响应", format: dataStream},
	llm.EndpointResponses:     {path: "/v1/responses", what: "Responses 应答", format: responseStream},
	llm.EndpointMessages:      {path: "/v1/messages", what: "Anthropic 格式的应答", format: messageStream},
	llm.EndpointSpeech:        {path: "/v1/audio/speech", what: "语音合成的应答", reply: bytesReply},
	llm.EndpointTranscription: {path: "/v1/audio/transcriptions", what: "转写的应答", reply: textReply, format: transcriptStream},
	llm.EndpointTranslation:   {path: "/v1/audio/translations", what: "翻译的应答", reply: textReply, format: transcriptStream},

	// Ollama 自己的写法：上游也是 Ollama，走它同名的接口。对话和生成的应答是一行一个 JSON 对象（见 ndjsonStream）。
	llm.EndpointOllamaChat:     {path: "/api/chat", what: "对话的应答", format: ndjsonStream},
	llm.EndpointOllamaGenerate: {path: "/api/generate", what: "生成的应答", format: ndjsonStream},
	llm.EndpointOllamaEmbed:    {path: "/api/embed", what: "向量的应答"},
	llm.EndpointOllamaShow:     {path: "/api/show", what: "模型详情的应答"},
}

// post 把请求体发给上游的一个数据面接口，返回状态码为 200 的响应（调用方负责关闭）。contentType 是请求体的类型。
// 同时告诉上游要什么样的应答：流式请求要这种流（事件流，或者 Ollama 自己的一行一个 JSON 对象），
// 语音合成什么都要（应答是音频），其余的要 JSON。
func (p *ollamaProvider) post(ctx context.Context, u Upstream, target upstreamTarget, body []byte, contentType string, stream bool) (*http.Response, error) {
	accept := "application/json"
	switch {
	case stream:
		accept = target.format.accept
	case target.reply == bytesReply:
		accept = "*/*"
	}
	return p.do(p.modelClient(), ctx, u, http.MethodPost, target.path, body, contentType, accept)
}

// relayReply 把上游状态码为 200 的应答交给 sink。
// 流式的请求（stream 为 true）一行一行地交；非流式按 target.reply 的写法交（见 replyKind）。
// 读应答时出了错、应答的格式不对，返回 *Error；sink.Chunk 自己返回的错误原样返回。
func relayReply(ctx context.Context, resp *http.Response, stream bool, target upstreamTarget, sink Sink) error {
	// 状态码是 200、应答却是一个网页：多半是反向代理（或者认证门户）拦在前面，不是上游给的。
	// 应答该是 JSON 对象的接口不用单独看：网页本来就不是 JSON 对象
	if target.reply != jsonReply && !stream && mediaTypeOf(resp) == "text/html" {
		return badResponse(target.what + "是一个网页，不是预期的内容")
	}
	if target.reply == bytesReply && mediaTypeOf(resp) != "application/json" {
		// 应答是音频这类二进制的内容：读到多少交多少，不去解释它。
		// 上游应答的是 JSON 时走不到这里：多半是状态码 200 却报了错，交给下面按文字的应答处理
		sink.typed(replyTypeOf(resp))
		return relayBytes(ctx, resp.Body, sink.Chunk)
	}
	if stream {
		if target.format.upstreamType {
			// 这种流的类型照上游的写：Ollama 一般回 application/x-ndjson，
			// 只把模型加载起来的请求（不带消息的对话）回的是一个 JSON 对象，类型是 application/json
			sink.typed(replyTypeOf(resp))
		}
		return relayStream(ctx, resp.Body, sink.Chunk, target.format)
	}
	if target.reply == jsonReply {
		out, err := readReply(resp.Body, target.what)
		if err != nil {
			return readFailure(ctx, err)
		}
		return sink.Chunk(out)
	}
	// 应答不一定是 JSON 对象的接口：原样交出去（不去掉两头的空白——转写出来的文字，末尾有没有换行也是它的一部分），
	// 类型照上游的写。只认一种出错的情况——上游的状态码是 200，应答体却是一条错误
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		return readFailure(ctx, err)
	}
	if message, failed := errorIn(out); failed {
		return &Error{Kind: ErrUpstream, UpstreamMessage: message, Message: target.what + "里是一条错误: " + message}
	}
	sink.typed(replyTypeOf(resp))
	return sink.Chunk(out)
}

// relayBytes 把上游的应答一段一段地交出去，不攒、不看：读到多少交多少。
func relayBytes(ctx context.Context, body io.Reader, emit func(chunk []byte) error) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if emitErr := emit(buf[:n]); emitErr != nil {
				return emitErr
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return readFailure(ctx, err)
		}
	}
}

// replyTypeOf 取上游应答的类型。上游没有写时按二进制的内容算。
func replyTypeOf(resp *http.Response) string {
	if contentType := resp.Header.Get("Content-Type"); contentType != "" {
		return contentType
	}
	return "application/octet-stream"
}

// mediaTypeOf 取上游应答的类型（Content-Type 里分号前面的那一部分，小写）。写得不合规矩、或者没有写时为空。
func mediaTypeOf(resp *http.Response) string {
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		return ""
	}
	return mediaType
}

// streamFormat 说明上游的一种事件流：怎么认出它的收尾，怎么认出上游在流里报的错。
type streamFormat struct {
	// inspect 看流里的一行。ended 为 true 表示它是流的收尾，之后断开不影响结果；
	// failure 不是 nil 表示上游在这一行里报了错，按上游出错处理。
	inspect func(line []byte) (ended bool, failure error)
	// missing 是流没有收尾就断了时的说明。
	missing string
	// namedEvents 为 true 表示每个事件带一行 event: <类型>（Responses 是这样）。这一行先攒着不交，
	// 等它的数据行看过、确认不是上游报的错，再一起交出去：上游一上来就在流里报错时，这样才什么都没交出去，路由可以换目标。
	namedEvents bool
	// offStream 看流的第一行，认出「上游根本没按这种流的写法应答」（网页、一个普通的 JSON 应答）；认出来了返回错误。
	// 每一行都同样看的写法（一行一个 JSON 对象）不需要单独看第一行，留空。
	offStream func(line []byte) error
	// accept 是请求这种流时在 Accept 里写的类型。
	accept string
	// upstreamType 为 true 表示流式应答的类型照上游的写（见 Sink.Type）。
	upstreamType bool
}

// sseAccept 是请求事件流时在 Accept 里写的类型。
const sseAccept = "text/event-stream"

// dataStream 是对话、文本补全的事件流：一行一行 data: {…}，以 data: [DONE] 收尾，错误是 data: {"error": …}。
var dataStream = streamFormat{
	inspect: func(line []byte) (bool, error) {
		return bytes.Equal(bytes.TrimSpace(line), []byte("data: [DONE]")), streamError(line)
	},
	missing:   "上游的流在没有结束标记的情况下就断了",
	offStream: offStreamError,
	accept:    sseAccept,
}

// namedEventStream 是「每个事件带一行 event: <类型>」的事件流：每个事件是 event: <类型> 加一行 data: {"type": <类型>, …}，
// 没有结束标记，以类型在 terminal 里的一个事件收尾。
// 上游出错时是一个 error 事件，或者一个失败的收尾事件（response.failed，原因写在 response.error 里）。
// 带 event: 行的流先把这一行攒一个事件（见 namedEvents），等数据行看过不是错误再一起交出去。
// 不带 event: 行、只有 data: 一行的写法（转写的事件流在 Ollama 上是这样）也认得。
func namedEventStream(missing string, terminal ...string) streamFormat {
	return streamFormat{
		inspect: func(line []byte) (bool, error) {
			payload, ok := dataObject(line)
			if !ok {
				return false, nil
			}
			var event struct {
				Type    string `json:"type"`
				Message string `json:"message"`
				Error   *struct {
					Message string `json:"message"`
				} `json:"error"`
				Response *struct {
					Error *struct {
						Message string `json:"message"`
					} `json:"error"`
				} `json:"response"`
			}
			if json.Unmarshal(payload, &event) != nil {
				return false, nil
			}
			if slices.Contains(terminal, event.Type) {
				return true, nil
			}
			nested := ""
			switch event.Type {
			case "response.failed":
				if event.Response != nil && event.Response.Error != nil {
					nested = event.Response.Error.Message
				}
				return false, upstreamSays("上游的流里是一个失败的收尾事件（response.failed）", nested)
			case "error":
				if event.Error != nil {
					nested = event.Error.Message
				}
				return false, upstreamSays("上游的流里是一个错误事件", firstText(nested, event.Message))
			}
			// 对话那一种写法的错误（顶层带 error 字段）也认
			return false, streamError(line)
		},
		missing:     missing,
		namedEvents: true,
		offStream:   offStreamError,
		accept:      sseAccept,
	}
}

// responseStream 是 Responses 的事件流，以 response.completed、response.incomplete 收尾。
var responseStream = namedEventStream("上游的流在没有收尾事件的情况下就断了", "response.completed", "response.incomplete")

// messageStream 是 Anthropic 的 Messages 的事件流，以 message_stop 收尾。
// 上游出错时是一个 error 事件，原因写在 error.message 里。
var messageStream = namedEventStream("上游的流在没有 message_stop 这个收尾事件的情况下就断了", "message_stop")

// transcriptStream 是转写、翻译的事件流：一行一个 data: {"type": "transcript.text.delta", …}，以 transcript.text.done 收尾
// （有的上游每个事件前面还带一行 event: <类型>）。上游出错时是一个 error 事件，或者一条带 error 字段的数据。
var transcriptStream = namedEventStream("上游的流在没有 transcript.text.done 这个收尾事件的情况下就断了", "transcript.text.done")

// ndjsonStream 是 Ollama 自己的写法（/api/chat、/api/generate）：一行一个 JSON 对象，前面没有 data:，
// 以带 done: true 的一行收尾，没有别的结束标记。上游在流里报错是其中一行带着顶层的 error 字段。
// 每一行都同样看（没有单独的第一行检查）：流式请求的应答也可能就是一个 JSON 对象——只把模型加载起来的对话请求就是这样，
// 它带着 done: true，也是一行。
var ndjsonStream = streamFormat{
	inspect: func(line []byte) (bool, error) {
		object := bytes.TrimSpace(line)
		if len(object) == 0 {
			// 空行：原样交出去，不看
			return false, nil
		}
		if object[0] != '{' || !json.Valid(object) {
			return false, badResponse("上游没有按一行一个 JSON 对象应答")
		}
		if message, failed := errorIn(object); failed {
			return false, &Error{Kind: ErrUpstream, UpstreamMessage: message, Message: "上游的流里是一条错误: " + message}
		}
		var probe struct {
			Done *bool `json:"done"`
		}
		if json.Unmarshal(object, &probe) == nil && probe.Done != nil && *probe.Done {
			return true, nil
		}
		return false, nil
	},
	missing:      "上游的流在没有 done 为 true 的那一行的情况下就断了",
	accept:       "application/x-ndjson",
	upstreamType: true,
}

// upstreamSays 构造一个「上游在流里报了错」的错误；message 是上游给的说明，没有时说它没给。
func upstreamSays(prefix, message string) error {
	if message == "" {
		message = "上游没有说明原因"
	}
	return &Error{Kind: ErrUpstream, UpstreamMessage: message, Message: prefix + ": " + message}
}

// firstText 返回几个说明里第一段不空的。
func firstText(texts ...string) string {
	for _, text := range texts {
		if text != "" {
			return text
		}
	}
	return ""
}

// relayStream 一行一行地转交上游的流，不攒、不改（带 event: 行的事件流只攒一个事件，见 namedEvents）。
// 下面几种情况不把读到的东西交出去，按失败处理：
//   - 第一行就不是事件流的写法（反向代理回的网页、一个普通的 JSON 应答）：按应答格式不对处理；它是一条错误时按上游出错处理；
//   - 流里的一条错误（见各种事件的写法）：按上游出错处理；
//   - 流在没有收尾的情况下就断了：按应答格式不对处理，之前交出去的行收不回来。
func relayStream(ctx context.Context, resp io.Reader, emit func(chunk []byte) error, format streamFormat) error {
	reader := bufio.NewReader(resp)
	done := false
	first := true
	var held []byte // 攒着的 event: 行，连同它后面的数据行一起交出去
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if first {
				first = false
				if format.offStream != nil {
					if failure := format.offStream(line); failure != nil {
						return failure
					}
				}
			}
			ended, failure := format.inspect(line)
			if failure != nil {
				return failure
			}
			out := line
			if format.namedEvents && bytes.HasPrefix(bytes.TrimLeft(line, " \t"), []byte("event:")) {
				held = append(held, line...)
				continue
			}
			if len(held) > 0 {
				out = append(held, line...)
				held = nil
			}
			if err := emit(out); err != nil {
				return err
			}
			done = done || ended
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			if done {
				// 收尾已经交出去了，之后的断开不影响结果
				return nil
			}
			return readFailure(ctx, err)
		}
	}
	// 流在一个事件读到一半时断了：攒着的那一行也交出去，之后按没有收尾处理
	if len(held) > 0 {
		if err := emit(held); err != nil {
			return err
		}
	}
	if !done {
		return badResponse(format.missing)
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
	payload, ok := dataObject(line)
	// 先粗筛再解析：正常的行里多半没有 error 这个词
	if !ok || !bytes.Contains(payload, []byte(`"error"`)) {
		return nil
	}
	if message, failed := errorIn(payload); failed {
		return &Error{Kind: ErrUpstream, UpstreamMessage: message, Message: "上游的流里是一条错误: " + message}
	}
	return nil
}

// dataObject 取出流里一行 data 的内容：一个 JSON 对象。不是数据行、或者内容不是 JSON 对象时 ok 为 false。
func dataObject(line []byte) ([]byte, bool) {
	payload, ok := bytes.CutPrefix(bytes.TrimLeft(line, " \t"), []byte("data:"))
	payload = bytes.TrimSpace(payload)
	if !ok || len(payload) == 0 || payload[0] != '{' {
		return nil, false
	}
	return payload, true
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
