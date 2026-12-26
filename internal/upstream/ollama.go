package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ollamaProvider 和 Ollama 通信。探测、列模型、查加载着的模型走它自己的接口（/api/version、/api/tags、/api/ps），
// 数据面（对话、向量）走它的 OpenAI 兼容接口（/v1/…），见 ollama_openai.go；Ollama 自己写法的那几个入口（/api/chat 这些）
// 走它同名的接口，登记在同一张表里。
type ollamaProvider struct {
	// client 用于探测、列模型这类很快的管理请求，带超时。
	client *http.Client
	// chatClient 用于数据面（对话、向量）的请求：要等模型加载、生成可能要几分钟，不设整体超时，由请求的 ctx 控制。
	chatClient *http.Client
}

func (p *ollamaProvider) Check(ctx context.Context, u Upstream) (Status, error) {
	var body struct {
		Version string `json:"version"`
	}
	start := time.Now()
	if err := p.get(ctx, u, "/api/version", &body); err != nil {
		return Status{}, err
	}
	return Status{Latency: time.Since(start), Version: body.Version}, nil
}

func (p *ollamaProvider) ListModels(ctx context.Context, u Upstream) ([]Model, error) {
	var body struct {
		Models []json.RawMessage `json:"models"`
	}
	if err := p.get(ctx, u, "/api/tags", &body); err != nil {
		return nil, err
	}

	models := make([]Model, 0, len(body.Models))
	for _, entry := range body.Models {
		var m struct {
			Name       string `json:"name"`
			Model      string `json:"model"`
			ModifiedAt string `json:"modified_at"`
			Size       int64  `json:"size"`
			Details    struct {
				Family            string   `json:"family"`
				Families          []string `json:"families"`
				ParameterSize     string   `json:"parameter_size"`
				QuantizationLevel string   `json:"quantization_level"`
			} `json:"details"`
		}
		// 条目逐个解析（不是整个应答一次解析完）：每个条目的原样写法要留着，见 Model.Raw。
		// 有条目不是对象的，说明应答不合规矩
		if err := json.Unmarshal(entry, &m); err != nil {
			return nil, badResponse(fmt.Sprintf("/api/tags 的响应不是预期的格式: %v", err))
		}
		// 新版本用 model，早期只有 name；两个都没有的条目没法调用，跳过
		name := m.Model
		if name == "" {
			name = m.Name
		}
		if name == "" {
			continue
		}
		models = append(models, Model{
			ID: name,
			// 家族优先取 family；个别模型只给了 families，取其中第一个
			Family:        firstNonEmpty(m.Details.Family, m.Details.Families),
			ParameterSize: m.Details.ParameterSize,
			Quantization:  m.Details.QuantizationLevel,
			SizeBytes:     m.Size,
			ModifiedAt:    parseTime(m.ModifiedAt),
			Raw:           string(entry),
		})
	}
	return models, nil
}

// LoadedModels 返回上游此刻加载在内存里的模型（GET /api/ps），每一项是上游原样的条目。一个都没加载时是空的切片。
func (p *ollamaProvider) LoadedModels(ctx context.Context, u Upstream) ([]json.RawMessage, error) {
	var body struct {
		Models []json.RawMessage `json:"models"`
	}
	if err := p.get(ctx, u, "/api/ps", &body); err != nil {
		return nil, err
	}
	return body.Models, nil
}

// get 请求上游的一个接口，并把 JSON 响应解析进 v。
func (p *ollamaProvider) get(ctx context.Context, u Upstream, path string, v any) error {
	resp, err := p.send(p.client, ctx, u, http.MethodGet, path, nil, "application/json")
	if err != nil {
		return err
	}
	defer resp.Close()
	if err := json.NewDecoder(resp).Decode(v); err != nil {
		if ctx.Err() != nil {
			return cancelled(ctx.Err())
		}
		return badResponse(fmt.Sprintf("%s 的响应不是预期的格式: %v", path, err))
	}
	return nil
}

// send 用 client 向上游发一个请求，返回状态码为 200 时的响应体（调用方负责关闭）。accept 是告诉上游要什么样的应答。
func (p *ollamaProvider) send(client *http.Client, ctx context.Context, u Upstream, method, path string, body []byte, accept string) (io.ReadCloser, error) {
	resp, err := p.do(client, ctx, u, method, path, body, "application/json", accept)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// do 和 send 一样，返回的是整个响应（应答的头和体都要用的时候，比如照上游的写交回应答的类型）。
// body 是请求体（为 nil 时不带），contentType 是它的类型。
func (p *ollamaProvider) do(client *http.Client, ctx context.Context, u Upstream, method, path string, body []byte, contentType, accept string) (*http.Response, error) {
	url := strings.TrimRight(u.BaseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
	if err != nil {
		return nil, &Error{Kind: ErrUnreachable, Message: "地址不合法: " + err.Error(), Err: err}
	}
	req.Header.Set("Accept", accept)
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}

	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, cancelled(ctx.Err())
		}
		return nil, &Error{
			Kind:    ErrUnreachable,
			Message: fmt.Sprintf("连接不上 %s: %v", u.BaseURL, unwrapURLError(err)),
			Err:     err,
		}
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		detail := readErrorMessage(resp.Body)
		message := fmt.Sprintf("%s 返回了异常状态: %s", path, resp.Status)
		if detail != "" {
			message += "（" + detail + "）"
		}
		return nil, &Error{Kind: ErrUpstream, Status: resp.StatusCode, UpstreamMessage: detail, Message: message}
	}
	return resp, nil
}

// cancelled 把「请求被取消」包装成连不上上游：请求确实没有完成。
func cancelled(err error) error {
	return &Error{Kind: ErrUnreachable, Message: "请求没有完成: " + err.Error(), Err: err}
}

func badResponse(message string) error {
	return &Error{Kind: ErrBadResponse, Message: message}
}

// readErrorMessage 取上游在出错响应体里给的说明。两种写法都认：
// Ollama 自己的接口是 {"error": "…"}，OpenAI 格式是 {"error": {"message": "…"}}；都不是时退回响应体开头的一小段。
func readErrorMessage(body io.Reader) string {
	data, err := io.ReadAll(io.LimitReader(body, 4096))
	if err != nil {
		return ""
	}
	return errorMessage(data)
}

// errorMessage 取一段应答体里的错误说明，写法见 readErrorMessage。
func errorMessage(data []byte) string {
	var plain struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &plain) == nil && plain.Error != "" {
		return plain.Error
	}
	var openaiStyle struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(data, &openaiStyle) == nil && openaiStyle.Error.Message != "" {
		return openaiStyle.Error.Message
	}
	return strings.TrimSpace(string(data))
}

// unwrapURLError 把 *url.Error 剥掉：它会再包一层 "Post \"http://…\": "，地址前面已经写过了。
func unwrapURLError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

// firstNonEmpty 取第一个非空的值：优先用 head，其次 tail 里的第一个。
func firstNonEmpty(head string, tail []string) string {
	if head != "" {
		return head
	}
	if len(tail) > 0 {
		return tail[0]
	}
	return ""
}

// parseTime 解析上游给的时间（RFC 3339）；解析不了就当没有，不因为一个展示字段让整个请求失败。
func parseTime(value string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return t
}
