package openai

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// 向量接口里 object 字段的取值。
const (
	ObjectList      = "list"
	ObjectEmbedding = "embedding"
)

// maxEmbedInputs 是一次请求最多带几条输入，和 OpenAI 的规定一致。
const maxEmbedInputs = 2048

// EncodingFormat 是向量接口应答里向量的写法。
type EncodingFormat int

const (
	// EncodingFloat 把向量写成 JSON 数组，是默认的写法。
	EncodingFloat EncodingFormat = iota
	// EncodingBase64 把向量写成 base64 字符串。
	EncodingBase64
)

// DecodeEmbedRequest 把 OpenAI 格式的向量请求体解析成中间格式，同时给出应答里向量该用的写法。
// 请求有问题（缺字段、类型不对、用了还不支持的写法）时返回 *llm.Error，说明里带着参数名。
func DecodeEmbedRequest(body []byte) (*llm.EmbedRequest, EncodingFormat, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		// 语法错了和「是合法 JSON 但不是对象」分开说
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return nil, 0, llm.NewError(400, llm.TypeInvalidRequest, "invalid_json", "请求体必须是一个 JSON 对象")
		}
		return nil, 0, llm.NewError(400, llm.TypeInvalidRequest, "invalid_json", "请求体不是合法的 JSON: "+err.Error())
	}
	if fields == nil {
		return nil, 0, llm.NewError(400, llm.TypeInvalidRequest, "invalid_json", "请求体必须是一个 JSON 对象")
	}

	req := &llm.EmbedRequest{}
	format := EncodingFloat
	// 按字段名排序处理，多个参数同时有问题时报出来的是同一个
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		raw := fields[key]
		if ignoredFields[key] {
			continue
		}
		switch key {
		case "model":
			if err := decode(raw, key, &req.Model); err != nil {
				return nil, 0, err
			}
		case "input":
			input, err := decodeEmbedInput(raw)
			if err != nil {
				return nil, 0, err
			}
			req.Input = input
		case "encoding_format":
			var err error
			if format, err = decodeEncodingFormat(raw); err != nil {
				return nil, 0, err
			}
		case "dimensions":
			if err := decode(raw, key, &req.Dimensions); err != nil {
				return nil, 0, err
			}
			if req.Dimensions != nil && *req.Dimensions < 1 {
				return nil, 0, llm.BadParameter(key, "参数 dimensions 必须是不小于 1 的整数")
			}
		default:
			if reason, known := unsupportedFields[key]; known {
				return nil, 0, llm.Unsupported(key, reason)
			}
			return nil, 0, llm.BadParameter(key, "无法识别的参数: "+key)
		}
	}
	if req.Model == "" {
		return nil, 0, llm.BadParameter("model", "必须提供 model")
	}
	if len(req.Input) == 0 {
		return nil, 0, llm.BadParameter("input", "必须提供 input")
	}
	return req, format, nil
}

// decodeEmbedInput 解析 input：一个字符串，或者字符串数组（一次最多 2048 条）。
// OpenAI 还允许 token 数组（整数数组，或者整数数组组成的数组）：上游没有对应的办法，明确拒绝。
func decodeEmbedInput(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, llm.BadParameter("input", "必须提供 input")
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, llm.BadParameter("input", "参数 input 的格式不对")
	}
	switch v := value.(type) {
	case string:
		return []string{v}, nil
	case []any:
		if len(v) == 0 {
			return nil, llm.BadParameter("input", "input 不能是空数组")
		}
		for i, item := range v {
			switch item.(type) {
			case string:
			case float64, []any:
				// 整数、整数数组：token 数组的写法
				return nil, llm.Unsupported("input", "暂不支持 token 数组形式的 input，请直接给文本")
			default:
				return nil, llm.BadParameter(fmt.Sprintf("input[%d]", i), "input 数组里的每一项必须是字符串")
			}
		}
		if len(v) > maxEmbedInputs {
			return nil, llm.BadParameter("input", fmt.Sprintf("一次最多 %d 条输入，当前是 %d 条", maxEmbedInputs, len(v)))
		}
		inputs := make([]string, 0, len(v))
		for _, item := range v {
			inputs = append(inputs, item.(string))
		}
		return inputs, nil
	}
	return nil, llm.BadParameter("input", "参数 input 必须是字符串或者字符串数组")
}

// decodeEncodingFormat 解析 encoding_format：float（默认）或者 base64。
func decodeEncodingFormat(raw json.RawMessage) (EncodingFormat, error) {
	if string(raw) == "null" {
		return EncodingFloat, nil
	}
	var name string
	if err := json.Unmarshal(raw, &name); err != nil {
		return 0, llm.BadParameter("encoding_format", "参数 encoding_format 的类型不对")
	}
	switch name {
	case "", "float":
		return EncodingFloat, nil
	case "base64":
		return EncodingBase64, nil
	}
	return 0, llm.BadParameter("encoding_format", "参数 encoding_format 必须是 float 或 base64")
}

// Embedding 是应答里的一个向量。
type Embedding struct {
	Object string `json:"object"`
	// Embedding 是向量本身：float 时是数值数组，base64 时是字符串。
	Embedding any `json:"embedding"`
	// Index 说明它对应第几条输入。
	Index int `json:"index"`
}

// EmbeddingList 是 POST /v1/embeddings 的响应。
type EmbeddingList struct {
	Object string         `json:"object"`
	Data   []Embedding    `json:"data"`
	Model  string         `json:"model"`
	Usage  EmbeddingUsage `json:"usage"`
}

// EmbeddingUsage 是向量接口应答里的用量。向量的应答只有输入的 token 数，没有对话应答里的 completion_tokens。
type EmbeddingUsage struct {
	PromptTokens int `json:"prompt_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

// NewEmbeddingList 把一次向量请求的结果编码成 OpenAI 格式。model 写回调用方请求的模型名，不是上游那边的：
// 请求的可能是路由名。没有结果时 data 是空数组。
func NewEmbeddingList(model string, res *llm.EmbedResponse, format EncodingFormat) *EmbeddingList {
	data := make([]Embedding, 0, len(res.Embeddings))
	for i, vector := range res.Embeddings {
		var value any = vector
		if format == EncodingBase64 {
			value = base64Embedding(vector)
		}
		data = append(data, Embedding{Object: ObjectEmbedding, Embedding: value, Index: i})
	}
	return &EmbeddingList{
		Object: ObjectList, Data: data, Model: model,
		Usage: EmbeddingUsage{PromptTokens: res.Usage.PromptTokens, TotalTokens: res.Usage.TotalTokens},
	}
}

// base64Embedding 把向量写成 base64：每个数按小端的 float32 排，占 4 个字节，先后就是维数的先后。写法照 OpenAI 的。
func base64Embedding(vector []float64) string {
	var buf bytes.Buffer
	var word [4]byte
	for _, v := range vector {
		binary.LittleEndian.PutUint32(word[:], math.Float32bits(float32(v)))
		buf.Write(word[:])
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}
