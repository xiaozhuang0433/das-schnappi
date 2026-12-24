package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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

// ollamaChatRequest 是 POST /api/chat 的请求体。
type ollamaChatRequest struct {
	Model    string              `json:"model"`
	Messages []ollamaChatMessage `json:"messages"`
	Stream   bool                `json:"stream"`
	// Format 为 json 时要求上游输出合法的 JSON。
	Format  string         `json:"format,omitempty"`
	Options map[string]any `json:"options,omitempty"`
}

type ollamaChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// encodeChatRequest 把中间格式编码成 Ollama 的对话请求。
// 没有设置的采样参数不传，让 Ollama 用模型自己的默认值。
func encodeChatRequest(req *llm.ChatRequest) ollamaChatRequest {
	out := ollamaChatRequest{Model: req.Model, Stream: req.Stream}
	out.Messages = make([]ollamaChatMessage, 0, len(req.Messages))
	for _, m := range req.Messages {
		out.Messages = append(out.Messages, ollamaChatMessage{Role: string(m.Role), Content: m.Content})
	}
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
	return out
}

// ollamaChatMessageIn 是上游返回的消息。content 先原样取出来：
// Ollama 的 content 通常是字符串，但在较新的版本里也可能是内容块数组，所以不能直接当成字符串解析。
type ollamaChatMessageIn struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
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
func (r ollamaChatResponse) finish() llm.FinishReason {
	if r.DoneReason == "length" {
		return llm.FinishLength
	}
	return llm.FinishStop
}

func (r ollamaChatResponse) upstreamError() error {
	return &Error{Kind: ErrUpstream, Message: "上游返回了错误: " + r.Error, UpstreamMessage: r.Error}
}

// readChatResponse 处理非流式响应：完整的回答是一个事件。
func readChatResponse(resp io.Reader, emit func(llm.StreamEvent) error) error {
	var out ollamaChatResponse
	if err := json.NewDecoder(resp).Decode(&out); err != nil {
		return badResponse("对话响应不是预期的格式: " + err.Error())
	}
	if out.Error != "" {
		return out.upstreamError()
	}
	text, err := out.Message.text()
	if err != nil {
		return badResponse("对话响应不是预期的格式: " + err.Error())
	}
	return emit(llm.StreamEvent{Delta: text, Done: true, FinishReason: out.finish(), Usage: out.usage()})
}

// readChatStream 处理流式响应：逐行读 JSON，每个分片的文本是一个事件，读到 done 为止。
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
		text, err := out.Message.text()
		if err != nil {
			return badResponse("上游的流里有一段不是预期的格式: " + err.Error())
		}
		if !out.Done {
			if text != "" {
				if err := emit(llm.StreamEvent{Delta: text}); err != nil {
					return err
				}
			}
			continue
		}
		return emit(llm.StreamEvent{Delta: text, Done: true, FinishReason: out.finish(), Usage: out.usage()})
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
