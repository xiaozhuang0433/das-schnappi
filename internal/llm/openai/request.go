// Package openai 是 OpenAI 对话补全协议（/v1/chat/completions）和中间格式之间的编解码。
// 它是网关的一种入口协议；之后 Anthropic、Gemini、Ollama 原生格式各有自己的入口协议包。
package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// ignoredFields 是认识、但和这次转发无关的字段：调用方的备注、服务等级之类，忽略它们不改变结果。
var ignoredFields = map[string]bool{
	"store": true, "metadata": true, "user": true, "service_tier": true,
	"moderation": true, "prompt_cache_key": true, "safety_identifier": true,
}

// unsupportedFields 是认识、但网关目前还做不到的字段。
// 不能如实实现的参数一律明确拒绝，不悄悄忽略：调用方要求的和拿到的必须一致。
var unsupportedFields = map[string]string{
	"tools":                "暂不支持工具调用（tools）",
	"tool_choice":          "暂不支持工具调用（tool_choice）",
	"parallel_tool_calls":  "暂不支持工具调用（parallel_tool_calls）",
	"functions":            "暂不支持函数调用（functions）",
	"function_call":        "暂不支持函数调用（function_call）",
	"logprobs":             "暂不支持 logprobs",
	"top_logprobs":         "暂不支持 top_logprobs",
	"logit_bias":           "暂不支持 logit_bias",
	"audio":                "暂不支持音频输出（audio）",
	"modalities":           "暂不支持多模态输出（modalities）",
	"prediction":           "暂不支持 predicted outputs（prediction）",
	"reasoning_effort":     "暂不支持 reasoning_effort",
	"verbosity":            "暂不支持 verbosity",
	"web_search_options":   "暂不支持联网搜索（web_search_options）",
	"prompt_cache_options": "暂不支持 prompt_cache_options",
}

// DecodeChatRequest 把 OpenAI 格式的请求体解析成中间格式。
// 请求有问题（缺字段、类型不对、用了还不支持的参数）时返回 *llm.Error，说明里带着参数名。
func DecodeChatRequest(body []byte) (*llm.ChatRequest, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		// 语法错了和「是合法 JSON 但不是对象」分开说
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return nil, llm.NewError(400, llm.TypeInvalidRequest, "invalid_json", "请求体必须是一个 JSON 对象")
		}
		return nil, llm.NewError(400, llm.TypeInvalidRequest, "invalid_json", "请求体不是合法的 JSON: "+err.Error())
	}
	if fields == nil {
		return nil, llm.NewError(400, llm.TypeInvalidRequest, "invalid_json", "请求体必须是一个 JSON 对象")
	}

	req := &llm.ChatRequest{}
	// 按字段名排序处理，多个参数同时有问题时报出来的是同一个
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		raw := fields[key]
		if ignoredFields[key] {
			continue
		}
		if err := decodeField(key, raw, req); err != nil {
			return nil, err
		}
	}
	if req.Model == "" {
		return nil, llm.BadParameter("model", "必须提供 model")
	}
	if len(req.Messages) == 0 {
		return nil, llm.BadParameter("messages", "必须提供 messages，至少一条")
	}
	return req, nil
}

// decodeField 把一个顶层字段解析进 req。
func decodeField(key string, raw json.RawMessage, req *llm.ChatRequest) error {
	switch key {
	case "model":
		return decode(raw, key, &req.Model)
	case "messages":
		msgs, err := decodeMessages(raw)
		req.Messages = msgs
		return err
	case "temperature":
		return decode(raw, key, &req.Temperature)
	case "top_p":
		return decode(raw, key, &req.TopP)
	case "frequency_penalty":
		return decode(raw, key, &req.FrequencyPenalty)
	case "presence_penalty":
		return decode(raw, key, &req.PresencePenalty)
	case "seed":
		return decode(raw, key, &req.Seed)
	case "max_tokens":
		return decodeLimit(raw, key, req)
	case "max_completion_tokens":
		return decodeLimit(raw, key, req)
	case "stop":
		return decodeStop(raw, req)
	case "response_format":
		return decodeResponseFormat(raw, req)
	case "stream":
		return decode(raw, key, &req.Stream)
	case "stream_options":
		var opts struct {
			IncludeUsage bool `json:"include_usage"`
		}
		if err := decode(raw, key, &opts); err != nil {
			return err
		}
		req.IncludeUsage = opts.IncludeUsage
		return nil
	case "n":
		var n int
		if err := decode(raw, key, &n); err != nil {
			return err
		}
		if n > 1 {
			return llm.Unsupported(key, "一次只能生成一个候选结果（n 只能是 1）")
		}
		return nil
	default:
		if reason, known := unsupportedFields[key]; known {
			return llm.Unsupported(key, reason)
		}
		return llm.BadParameter(key, "无法识别的参数: "+key)
	}
}

// decode 把字段的原始 JSON 解析进 v；类型不对时报参数错误。值为 null 时保持 v 不变。
func decode(raw json.RawMessage, key string, v any) error {
	if string(raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return llm.BadParameter(key, fmt.Sprintf("参数 %s 的类型不对", key))
	}
	return nil
}

// decodeLimit 解析生成长度上限。max_tokens 是旧名字，max_completion_tokens 是新名字，含义相同，不能同时设置。
func decodeLimit(raw json.RawMessage, key string, req *llm.ChatRequest) error {
	var limit *int
	if err := decode(raw, key, &limit); err != nil {
		return err
	}
	if limit == nil {
		return nil
	}
	if *limit < 0 {
		return llm.BadParameter(key, "生成长度的上限不能是负数")
	}
	if req.MaxTokens != nil {
		return llm.BadParameter(key, "max_tokens 和 max_completion_tokens 不能同时设置")
	}
	req.MaxTokens = limit
	return nil
}

// decodeStop 解析停止词：可以是一个字符串，也可以是字符串数组。
func decodeStop(raw json.RawMessage, req *llm.ChatRequest) error {
	if string(raw) == "null" {
		return nil
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		if single != "" {
			req.Stop = []string{single}
		}
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return llm.BadParameter("stop", "参数 stop 必须是字符串或者字符串数组")
	}
	if len(list) > 0 {
		req.Stop = list
	}
	return nil
}

// decodeResponseFormat 解析输出格式：目前只支持 text 和 json_object。
func decodeResponseFormat(raw json.RawMessage, req *llm.ChatRequest) error {
	if string(raw) == "null" {
		return nil
	}
	var format struct {
		Type string `json:"type"`
	}
	if err := decode(raw, "response_format", &format); err != nil {
		return err
	}
	switch format.Type {
	case "", "text":
		return nil
	case "json_object":
		req.JSONMode = true
		return nil
	default:
		return llm.Unsupported("response_format", "暂不支持 "+format.Type+" 类型的输出格式，目前只支持 text 和 json_object")
	}
}

func decodeMessages(raw json.RawMessage) ([]llm.Message, error) {
	var items []struct {
		Role         string          `json:"role"`
		Content      json.RawMessage `json:"content"`
		ToolCalls    json.RawMessage `json:"tool_calls"`
		FunctionCall json.RawMessage `json:"function_call"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, llm.BadParameter("messages", "参数 messages 的格式不对")
	}

	msgs := make([]llm.Message, 0, len(items))
	for i, item := range items {
		field := fmt.Sprintf("messages[%d]", i)
		switch item.Role {
		case "tool", "function":
			return nil, llm.Unsupported(field+".role", "暂不支持工具调用相关的消息（role 为 "+item.Role+"）")
		case "system", "developer", "user", "assistant":
		default:
			return nil, llm.BadParameter(field+".role",
				"消息的角色只能是 system、developer、user、assistant，当前是 \""+item.Role+"\"")
		}
		if len(item.ToolCalls) > 0 || len(item.FunctionCall) > 0 {
			return nil, llm.Unsupported(field, "暂不支持带工具调用的消息（tool_calls）")
		}
		content, err := decodeContent(item.Content, field)
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, llm.Message{Role: llm.Role(item.Role), Content: content})
	}
	return msgs, nil
}

// decodeContent 解析消息内容：字符串，或者由文本块组成的数组（拼成一段文本）。
func decodeContent(raw json.RawMessage, field string) (string, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", llm.BadParameter(field+".content", "内容必须是字符串，或者内容块组成的数组")
	}
	var b strings.Builder
	for _, part := range parts {
		if part.Type != "text" {
			return "", llm.Unsupported(field+".content", "暂不支持 "+part.Type+" 类型的内容块，目前只支持文本")
		}
		b.WriteString(part.Text)
	}
	return b.String(), nil
}
