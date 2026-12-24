package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ollamaProvider 通过 Ollama 的原生接口（/api/…）和 Ollama 通信。
// 接口格式见 Ollama 官方文档的 api.md。
type ollamaProvider struct {
	client *http.Client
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
		Models []struct {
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
		} `json:"models"`
	}
	if err := p.get(ctx, u, "/api/tags", &body); err != nil {
		return nil, err
	}

	models := make([]Model, 0, len(body.Models))
	for _, m := range body.Models {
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
		})
	}
	return models, nil
}

// get 请求上游的一个接口，并把 JSON 响应解析进 v。
func (p *ollamaProvider) get(ctx context.Context, u Upstream, path string, v any) error {
	url := strings.TrimRight(u.BaseURL, "/") + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("地址不合法: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("连接不上 %s: %w", u.BaseURL, unwrapURLError(err))
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s 返回了异常状态: %s", path, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
		return fmt.Errorf("%s 的响应不是预期的格式: %w", path, err)
	}
	return nil
}

// unwrapURLError 把 *url.Error 剥掉：它会再包一层 "Get \"http://…\": "，地址前面已经写过了。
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
