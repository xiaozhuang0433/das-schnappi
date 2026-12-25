package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// Chat 把中间格式的对话请求编码成 Ollama 的 POST /api/chat，再把应答解码成事件。
func (p *ollamaProvider) Chat(ctx context.Context, u Upstream, req *llm.ChatRequest, emit func(llm.StreamEvent) error) error {
	body, err := json.Marshal(encodeChatRequest(req))
	if err != nil {
		return badResponse("编码对话请求失败: " + err.Error())
	}
	client := p.chatClient
	if client == nil {
		client = p.client
	}
	resp, err := p.send(client, ctx, u, http.MethodPost, "/api/chat", body)
	if err != nil {
		return err
	}
	defer resp.Close()
	if !req.Stream {
		return readChatResponse(resp, emit)
	}
	return readChatStream(ctx, resp, emit)
}

// ollamaChatRequest 是 POST /api/chat 的请求体，格式取自 Ollama 官方文档的 api.md。
type ollamaChatRequest struct {
	Model    string              `json:"model"`
	Messages []ollamaChatMessage `json:"messages"`
	Stream   bool                `json:"stream"`
	// Format 为 json 时要求上游输出合法的 JSON。
	Format  string         `json:"format,omitempty"`
	Options map[string]any `json:"options,omitempty"`
	// Tools 是模型可以调用的工具；没有时不传。
	Tools []ollamaTool `json:"tools,omitempty"`
}

// ollamaTool 是一个工具定义：type 固定是 function，说明都在 function 里。
type ollamaTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
		// Parameters 是参数的 JSON Schema。
		Parameters json.RawMessage `json:"parameters"`
	} `json:"function"`
}

// ollamaChatMessage 是发给上游的一条消息。
type ollamaChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	// ToolCalls 是模型这一轮发起的工具调用，只有 assistant 消息有。
	// 上游的写法里调用没有 id，靠先后的顺序和工具结果对应（见 encodeChatMessages）。
	ToolCalls []ollamaToolCall `json:"tool_calls,omitempty"`
	// ToolName 是被执行的工具名，只有 tool 消息有：告诉上游这条结果是谁的。
	ToolName string `json:"tool_name,omitempty"`
}

// ollamaToolCall 是发给上游的一次工具调用。arguments 是一个 JSON 对象，不是字符串（OpenAI 的写法是字符串）。
type ollamaToolCall struct {
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

// encodeChatRequest 把中间格式编码成 Ollama 的对话请求。
// 没有设置的采样参数不传，让 Ollama 用模型自己的默认值。
func encodeChatRequest(req *llm.ChatRequest) ollamaChatRequest {
	out := ollamaChatRequest{Model: req.Model, Stream: req.Stream, Messages: encodeChatMessages(req.Messages)}
	if req.JSONMode {
		out.Format = "json"
	}

	// 参数名用的是 Ollama 模型文件里的名字（options）
	options := map[string]any{}
	if req.Temperature != nil {
		options["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		options["top_p"] = *req.TopP
	}
	if req.MaxTokens != nil {
		options["num_predict"] = *req.MaxTokens
	}
	if len(req.Stop) > 0 {
		options["stop"] = req.Stop
	}
	if req.Seed != nil {
		options["seed"] = *req.Seed
	}
	if req.FrequencyPenalty != nil {
		options["frequency_penalty"] = *req.FrequencyPenalty
	}
	if req.PresencePenalty != nil {
		options["presence_penalty"] = *req.PresencePenalty
	}
	if len(options) > 0 {
		out.Options = options
	}

	for _, tool := range req.Tools {
		var t ollamaTool
		t.Type = "function"
		t.Function.Name = tool.Name
		t.Function.Description = tool.Description
		// 参数的 schema 原样带给上游。调用方没给时按 OpenAI 的建议写成「一个没有参数的对象」，
		// 免得上游按空值处理，模型看到的工具说明不完整
		t.Function.Parameters = json.RawMessage(`{"type":"object","properties":{}}`)
		if given := strings.TrimSpace(string(tool.Parameters)); given != "" && given != "null" {
			t.Function.Parameters = json.RawMessage(given)
		}
		out.Tools = append(out.Tools, t)
	}
	return out
}

// encodeChatMessages 把中间格式的消息编码成 Ollama 的消息，不改动词调用方传进来的那一份。
//
// 上游的调用没有 id，工具结果靠先后的顺序和调用对应；而调用方给出结果的先后可以和调用的先后不一样（它靠 tool_call_id 对应）。
// 所以一轮工具结果按它们对应的调用在这一轮里的先后重新排一遍再发出去，并给每条结果带上被执行的工具名。
func encodeChatMessages(msgs []llm.Message) []ollamaChatMessage {
	out := make([]ollamaChatMessage, 0, len(msgs))
	var lastCalls []llm.ToolCall // 最近一条 assistant 消息发起的调用；不是 assistant 消息时为空
	for i := 0; i < len(msgs); {
		m := msgs[i]
		if m.Role != llm.RoleTool {
			encoded := ollamaChatMessage{Role: string(m.Role), Content: m.Content}
			for _, call := range m.ToolCalls {
				var c ollamaToolCall
				c.Function.Name = call.Name
				c.Function.Arguments = argumentsObject(call.Arguments)
				encoded.ToolCalls = append(encoded.ToolCalls, c)
			}
			out = append(out, encoded)
			lastCalls = m.ToolCalls
			i++
			continue
		}
		// 从这里到下一条不是 tool 的消息之前，是紧跟在 assistant 消息后面的一轮工具结果
		j := i
		for j+1 < len(msgs) && msgs[j+1].Role == llm.RoleTool {
			j++
		}
		results := slices.Clone(msgs[i : j+1])
		order := func(id string) int {
			// 对不上这一轮里哪一次调用的排在最后，彼此之间保持原来的先后
			if n := slices.IndexFunc(lastCalls, func(c llm.ToolCall) bool { return c.ID == id }); n >= 0 {
				return n
			}
			return len(lastCalls)
		}
		slices.SortStableFunc(results, func(a, b llm.Message) int { return order(a.ToolCallID) - order(b.ToolCallID) })
		for _, r := range results {
			out = append(out, ollamaChatMessage{Role: string(r.Role), Content: r.Content, ToolName: r.Name})
		}
		i = j + 1
	}
	return out
}

// argumentsObject 把参数的 JSON 文本变成可以直接嵌进请求体的样子；空的时候当作没有参数。
// 文本本身不改动：入口协议已经核对过它是一个 JSON 对象。
func argumentsObject(arguments string) json.RawMessage {
	arguments = strings.TrimSpace(arguments)
	if arguments == "" {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(arguments)
}

// ollamaChatMessageIn 是上游返回的消息。content 先原样取出来：
// Ollama 的 content 通常是字符串，但在较新的版本里也可能是内容块数组，所以不能直接当成字符串解析。
type ollamaChatMessageIn struct {
	Role      string             `json:"role"`
	Content   json.RawMessage    `json:"content"`
	ToolCalls []ollamaToolCallIn `json:"tool_calls"`
}

// ollamaToolCallIn 是上游返回的一次工具调用。arguments 按文档是 JSON 对象；个别版本给的是字符串，两种都认。
type ollamaToolCallIn struct {
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

// content 把这一段消息归一成中间格式：一段文本，和这一段里模型发起的工具调用。
// 上游不给工具调用的标识，留给入口协议去编。调用里没有工具名、或者参数不是 JSON 对象时报错：这样的调用没法交给调用方执行。
func (m ollamaChatMessageIn) content() (string, []llm.ToolCall, error) {
	text, err := m.text()
	if err != nil {
		return "", nil, err
	}
	if len(m.ToolCalls) == 0 {
		return text, nil, nil
	}
	calls := make([]llm.ToolCall, 0, len(m.ToolCalls))
	for i, call := range m.ToolCalls {
		name := strings.TrimSpace(call.Function.Name)
		if name == "" {
			return "", nil, fmt.Errorf("第 %d 个工具调用没有工具名", i+1)
		}
		arguments, err := argumentsText(call.Function.Arguments)
		if err != nil {
			return "", nil, fmt.Errorf("第 %d 个工具调用的 %w", i+1, err)
		}
		calls = append(calls, llm.ToolCall{Name: name, Arguments: arguments})
	}
	return text, calls, nil
}

// text 把 content 归一成一段文本。
func (m ollamaChatMessageIn) text() (string, error) {
	if len(m.Content) == 0 || string(m.Content) == "null" {
		return "", nil
	}
	var text string
	if json.Unmarshal(m.Content, &text) == nil {
		return text, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(m.Content, &parts); err != nil {
		return "", fmt.Errorf("content 既不是字符串也不是内容块数组: %s", truncate(string(m.Content), 80))
	}
	var b strings.Builder
	for _, part := range parts {
		if part.Type == "" || part.Type == "text" {
			b.WriteString(part.Text)
		}
	}
	return b.String(), nil
}

// argumentsText 把上游给的参数归一成 JSON 文本，没有参数时是 {}。
// 上游的写法是一个 JSON 对象（OpenAI 的写法是装着对象的字符串）；遇到字符串时取它的内容。
// 输出只是去掉了对象里的空白，字段的先后和上游给的一样。
func argumentsText(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "{}", nil
	}
	if strings.HasPrefix(strings.TrimLeft(string(raw), " \t\r\n"), `"`) {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", errors.New("arguments 不是合法的 JSON 字符串")
		}
		raw = json.RawMessage(strings.TrimSpace(text))
		if len(raw) == 0 {
			return "{}", nil
		}
	}
	if !strings.HasPrefix(strings.TrimLeft(string(raw), " \t\r\n"), "{") || !json.Valid(raw) {
		return "", errors.New("arguments 不是一个 JSON 对象: " + truncate(string(raw), 80))
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return "", err
	}
	return compact.String(), nil
}

// ollamaChatResponse 同时覆盖非流式的完整响应和流式响应里的一个分片。
type ollamaChatResponse struct {
	Message         ollamaChatMessageIn `json:"message"`
	Error           string              `json:"error"`
	Done            bool                `json:"done"`
	DoneReason      string              `json:"done_reason"`
	PromptEvalCount int                 `json:"prompt_eval_count"`
	EvalCount       int                 `json:"eval_count"`
}

func (r ollamaChatResponse) usage() llm.Usage {
	return llm.Usage{PromptTokens: r.PromptEvalCount, CompletionTokens: r.EvalCount, TotalTokens: r.PromptEvalCount + r.EvalCount}
}

// finish 把上游的结束原因归一：只有明确是长度不够才是 length，其余都算正常结束。
// 模型发起工具调用时上游给的也是 stop；这一轮算不算「要调用工具」由入口协议按有没有工具调用决定。
func (r ollamaChatResponse) finish() llm.FinishReason {
	if r.DoneReason == "length" {
		return llm.FinishLength
	}
	return llm.FinishStop
}

func (r ollamaChatResponse) upstreamError() error {
	return &Error{Kind: ErrUpstream, Message: "上游返回了错误: " + r.Error, UpstreamMessage: r.Error}
}

// readChatResponse 处理非流式响应：完整的回答（文本、工具调用）是一个事件。
func readChatResponse(resp io.Reader, emit func(llm.StreamEvent) error) error {
	var out ollamaChatResponse
	if err := json.NewDecoder(resp).Decode(&out); err != nil {
		return badResponse("对话响应不是预期的格式: " + err.Error())
	}
	if out.Error != "" {
		return out.upstreamError()
	}
	text, calls, err := out.Message.content()
	if err != nil {
		return badResponse("对话响应不是预期的格式: " + err.Error())
	}
	return emit(llm.StreamEvent{Delta: text, ToolCalls: calls, Done: true, FinishReason: out.finish(), Usage: out.usage()})
}

// readChatStream 处理流式响应：逐行读 JSON，每个分片里的文本和工具调用是一个事件，读到 done 为止。
//
// 工具调用不是一点点拼出来的：上游把它整段放在某一帧里（官方的例子里是 done 之前单独的一帧），之后不再重复给出。
// 结束那一帧照例带着用量。
func readChatStream(ctx context.Context, resp io.Reader, emit func(llm.StreamEvent) error) error {
	dec := json.NewDecoder(resp)
	for {
		var out ollamaChatResponse
		err := dec.Decode(&out)
		switch {
		case errors.Is(err, io.EOF):
			return badResponse("上游的流在没有结束标记的情况下就断了")
		case err != nil:
			if ctx.Err() != nil {
				return cancelled(ctx.Err())
			}
			return badResponse("上游的流里有一段不是预期的格式: " + err.Error())
		}
		if out.Error != "" {
			return out.upstreamError()
		}
		text, calls, err := out.Message.content()
		if err != nil {
			return badResponse("上游的流里有一段不是预期的格式: " + err.Error())
		}
		if !out.Done {
			if text != "" || len(calls) > 0 {
				if err := emit(llm.StreamEvent{Delta: text, ToolCalls: calls}); err != nil {
					return err
				}
			}
			continue
		}
		return emit(llm.StreamEvent{Delta: text, ToolCalls: calls, Done: true, FinishReason: out.finish(), Usage: out.usage()})
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
