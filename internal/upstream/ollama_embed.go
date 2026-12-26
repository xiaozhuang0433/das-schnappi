package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// Embed 把中间格式的向量请求编码成 Ollama 的 POST /api/embed，再把应答解码成中间格式。
// 一批输入放在同一个请求里发出去，上游按输入的先后返回每一条的向量。
func (p *ollamaProvider) Embed(ctx context.Context, u Upstream, req *llm.EmbedRequest) (llm.EmbedResponse, error) {
	body, err := json.Marshal(ollamaEmbedRequest{
		Model: req.Model,
		Input: req.Input,
		// 不悄悄截断：输入超出模型的上下文长度时让上游报错，交给调用方自己决定怎么办
		Truncate:   false,
		Dimensions: req.Dimensions,
	})
	if err != nil {
		return llm.EmbedResponse{}, badResponse("编码向量请求失败: " + err.Error())
	}
	client := p.chatClient
	if client == nil {
		client = p.client
	}
	resp, err := p.send(client, ctx, u, http.MethodPost, "/api/embed", body)
	if err != nil {
		return llm.EmbedResponse{}, err
	}
	defer resp.Close()

	var out struct {
		Embeddings [][]float64 `json:"embeddings"`
		Error      string      `json:"error"`
		// PromptEvalCount 是这批输入一共的 token 数。
		PromptEvalCount int `json:"prompt_eval_count"`
	}
	if err := json.NewDecoder(resp).Decode(&out); err != nil {
		if ctx.Err() != nil {
			return llm.EmbedResponse{}, cancelled(ctx.Err())
		}
		return llm.EmbedResponse{}, badResponse("向量响应不是预期的格式: " + err.Error())
	}
	if out.Error != "" {
		return llm.EmbedResponse{}, &Error{Kind: ErrUpstream, Message: "上游返回了错误: " + out.Error, UpstreamMessage: out.Error}
	}
	if len(out.Embeddings) != len(req.Input) {
		return llm.EmbedResponse{}, badResponse(fmt.Sprintf("输入 %d 条，上游返回了 %d 条向量", len(req.Input), len(out.Embeddings)))
	}
	for i, vector := range out.Embeddings {
		if len(vector) == 0 {
			return llm.EmbedResponse{}, badResponse(fmt.Sprintf("第 %d 条输入的向量是空的", i+1))
		}
		// 调用方要求了维数，上游却没有照办（比如这个版本还不认识 dimensions）：不能把没截短的向量当成截过的交出去
		if req.Dimensions != nil && len(vector) != *req.Dimensions {
			return llm.EmbedResponse{}, badResponse(fmt.Sprintf("要求 %d 维的向量，上游返回了 %d 维", *req.Dimensions, len(vector)))
		}
	}
	return llm.EmbedResponse{
		Embeddings: out.Embeddings,
		Usage:      llm.Usage{PromptTokens: out.PromptEvalCount, TotalTokens: out.PromptEvalCount},
	}, nil
}

// ollamaEmbedRequest 是 POST /api/embed 的请求体，格式取自 Ollama 官方文档的 api.md。
type ollamaEmbedRequest struct {
	Model string `json:"model"`
	// Input 是要转成向量的文本。上游也接受单个字符串，这里一律写成数组。
	Input []string `json:"input"`
	// Truncate 为 false 时，输入超出上下文长度就报错，而不是截掉后面的。
	Truncate bool `json:"truncate"`
	// Dimensions 是要求输出的向量维数；没有要求时不传。
	Dimensions *int `json:"dimensions,omitempty"`
}
