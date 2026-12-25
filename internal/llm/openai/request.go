package openai

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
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

// toolNamePattern 限定工具名的写法，和 OpenAI 的规定一致。
var toolNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// toolChoice 是 tool_choice 的取值。没有写和 auto 的处理办法一样，所以只分出「不许调用工具」这一种要额外处理的。
type toolChoice int

const (
	// choiceDefault 表示没写 tool_choice，或者写的是 auto：有工具时模型自己决定调不调用。
	choiceDefault toolChoice = iota
	// choiceNone 表示模型不许调用工具。
	choiceNone
)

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
	choice := choiceDefault
	// 按字段名排序处理，多个参数同时有问题时报出来的是同一个
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		raw := fields[key]
		if ignoredFields[key] {
			continue
		}
		if err := decodeField(key, raw, req, &choice); err != nil {
			return nil, err
		}
	}
	if req.Model == "" {
		return nil, llm.BadParameter("model", "必须提供 model")
	}
	if len(req.Messages) == 0 {
		return nil, llm.BadParameter("messages", "必须提供 messages，至少一条")
	}
	// tool_choice 排在 tools 前面处理，所以等两个字段都解析完再落实「不许调用工具」
	if choice == choiceNone {
		req.Tools = nil
	}
	if err := linkToolResults(req.Messages); err != nil {
		return nil, err
	}
	return req, nil
}

// decodeField 把一个顶层字段解析进 req。
func decodeField(key string, raw json.RawMessage, req *llm.ChatRequest, choice *toolChoice) error {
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
	case "tools":
		tools, err := decodeTools(raw)
		req.Tools = tools
		return err
	case "tool_choice":
		return decodeToolChoice(raw, choice)
	case "parallel_tool_calls":
		return decode(raw, key, &req.ParallelToolCalls)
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

// decodeTools 解析工具定义：每一个是「类型 + 函数的说明」。目前只有 function 一种类型。
// 空数组和 null 都当作没有工具。
func decodeTools(raw json.RawMessage) ([]llm.Tool, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	var items []struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
			Strict      *bool           `json:"strict"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, llm.BadParameter("tools", "参数 tools 必须是工具定义组成的数组")
	}
	if len(items) > 128 {
		return nil, llm.BadParameter("tools", "工具最多 128 个")
	}
	if len(items) == 0 {
		return nil, nil
	}
	tools := make([]llm.Tool, 0, len(items))
	for i, item := range items {
		field := fmt.Sprintf("tools[%d]", i)
		fn := item.Function
		switch item.Type {
		case "function":
		case "":
			return nil, llm.BadParameter(field+".type", "工具定义必须带 type，目前只有 function 一种")
		default:
			return nil, llm.Unsupported(field+".type", "暂不支持 function 之外的工具类型（当前是 "+item.Type+"）")
		}
		if !toolNamePattern.MatchString(fn.Name) {
			return nil, llm.BadParameter(field+".function.name", "工具名只能由字母、数字、_ 和 - 组成，1 到 64 个字符")
		}
		if fn.Strict != nil && *fn.Strict {
			// strict 要求模型严格按 schema 生成参数，上游没有这个保证，不能假装做到了
			return nil, llm.Unsupported(field+".function.strict", "暂不支持 strict 为 true 的工具")
		}
		if len(fn.Parameters) > 0 && string(fn.Parameters) != "null" && !isJSONObject(fn.Parameters) {
			return nil, llm.BadParameter(field+".function.parameters", "工具的 parameters 必须是一个 JSON 对象（JSON Schema）")
		}
		tools = append(tools, llm.Tool{Name: fn.Name, Description: fn.Description, Parameters: fn.Parameters})
	}
	return tools, nil
}

// decodeToolChoice 解析 tool_choice：none、auto，或者指定函数的对象。
// required 和指定函数都要求强制模型调用工具，网关做不到，明确拒绝。
func decodeToolChoice(raw json.RawMessage, choice *toolChoice) error {
	if string(raw) == "null" {
		return nil
	}
	var mode string
	if json.Unmarshal(raw, &mode) == nil {
		switch mode {
		case "none":
			*choice = choiceNone
		case "auto":
			*choice = choiceDefault
		case "required":
			return llm.Unsupported("tool_choice", "暂不支持 tool_choice 为 required：没有办法强制模型一定调用工具")
		default:
			return llm.BadParameter("tool_choice", "参数 tool_choice 必须是 none、auto、required，或者一个指定函数的对象")
		}
		return nil
	}
	var named struct {
		Type     string `json:"type"`
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &named) == nil && named.Type == "function" && named.Function.Name != "" {
		return llm.Unsupported("tool_choice", "暂不支持用 tool_choice 指定函数：没有办法强制模型一定调用某个工具")
	}
	return llm.BadParameter("tool_choice", "参数 tool_choice 必须是 none、auto、required，或者一个指定函数的对象")
}

func decodeMessages(raw json.RawMessage) ([]llm.Message, error) {
	var items []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		// ToolCalls 是模型这一轮发起的工具调用，只有 assistant 消息有。
		ToolCalls []struct {
			ID       string `json:"id"`
			Type     string `json:"type"`
			Function struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
		FunctionCall json.RawMessage `json:"function_call"`
		// ToolCallID 说明一条工具结果对应哪一次调用，只有 tool 消息有。
		ToolCallID string `json:"tool_call_id"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, llm.BadParameter("messages", "参数 messages 的格式不对")
	}

	msgs := make([]llm.Message, 0, len(items))
	for i, item := range items {
		field := fmt.Sprintf("messages[%d]", i)
		switch item.Role {
		case "tool", "assistant", "system", "developer", "user":
		default:
			return nil, llm.BadParameter(field+".role",
				"消息的角色只能是 system、developer、user、assistant、tool，当前是 \""+item.Role+"\"")
		}
		// 有的客户端把上一轮应答里的 assistant 消息原样带回来，里面带着 function_call: null，不算用了这个字段
		if string(item.FunctionCall) != "" && string(item.FunctionCall) != "null" {
			return nil, llm.Unsupported(field, "暂不支持函数调用相关的消息（function_call）")
		}
		content, err := decodeContent(item.Content, field)
		if err != nil {
			return nil, err
		}
		msg := llm.Message{Role: llm.Role(item.Role), Content: content}
		if item.Role != "assistant" && len(item.ToolCalls) > 0 {
			return nil, llm.BadParameter(field+".tool_calls", "只有 assistant 消息能带 tool_calls")
		}
		for j, call := range item.ToolCalls {
			callField := fmt.Sprintf("%s.tool_calls[%d]", field, j)
			if call.Type != "" && call.Type != "function" {
				return nil, llm.Unsupported(callField+".type", "暂不支持 function 之外的工具调用（当前是 "+call.Type+"）")
			}
			if strings.TrimSpace(call.ID) == "" {
				return nil, llm.BadParameter(callField+".id", "工具调用必须带 id")
			}
			if !toolNamePattern.MatchString(call.Function.Name) {
				return nil, llm.BadParameter(callField+".function.name", "工具名只能由字母、数字、_ 和 - 组成，1 到 64 个字符")
			}
			arguments, err := decodeToolArguments(call.Function.Arguments, callField)
			if err != nil {
				return nil, err
			}
			msg.ToolCalls = append(msg.ToolCalls, llm.ToolCall{ID: call.ID, Name: call.Function.Name, Arguments: arguments})
		}
		if item.Role == "tool" {
			if strings.TrimSpace(item.ToolCallID) == "" {
				return nil, llm.BadParameter(field+".tool_call_id", "工具结果必须带 tool_call_id，说明它对应哪一次工具调用")
			}
			msg.ToolCallID = item.ToolCallID
		}
		msgs = append(msgs, msg)
	}
	return msgs, nil
}

// decodeToolArguments 解析历史里一次工具调用的参数。OpenAI 的写法是一个装着 JSON 对象的字符串；
// 留空当作没有参数（记作 {}）。返回的文本就是调用方给的那一段，只去掉了两头的空白。
func decodeToolArguments(raw json.RawMessage, field string) (string, error) {
	field += ".function.arguments"
	if len(raw) == 0 || string(raw) == "null" {
		return "{}", nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return "", llm.BadParameter(field, "工具调用的 arguments 必须是字符串，里面是一个 JSON 对象")
	}
	if text = strings.TrimSpace(text); text == "" {
		return "{}", nil
	}
	if !isJSONObject(json.RawMessage(text)) {
		return "", llm.BadParameter(field, "工具调用的 arguments 必须是一个 JSON 对象")
	}
	return text, nil
}

// isJSONObject 判断一段 JSON 是不是一个合法的对象。
func isJSONObject(raw json.RawMessage) bool {
	trimmed := strings.TrimLeft(string(raw), " \t\r\n")
	return strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed))
}

// linkToolResults 核对对话里工具调用和工具结果对得上，并给每条工具结果填上被执行的工具名（之后发给上游时要用）。
//
// 带 tool_calls 的 assistant 消息之后必须紧跟着它的工具结果：每一次调用都要有、也只能有一条，tool_call_id 得是这一轮调用里的。
// 这也是 OpenAI 的规定。结果给出的先后可以和调用的先后不一样，按 tool_call_id 对应。
func linkToolResults(msgs []llm.Message) error {
	var calls []llm.ToolCall      // 最近的那条带工具调用的 assistant 消息发起的调用
	answered := map[string]bool{} // 这些调用里哪些已经有了结果
	for i, m := range msgs {
		switch {
		case m.Role == llm.RoleAssistant && len(m.ToolCalls) > 0:
			seen := make(map[string]bool, len(m.ToolCalls))
			for j, call := range m.ToolCalls {
				if seen[call.ID] {
					return llm.BadParameter(fmt.Sprintf("messages[%d].tool_calls[%d].id", i, j), "同一条 assistant 消息里，工具调用的 id 不能重复")
				}
				seen[call.ID] = true
			}
			calls, answered = m.ToolCalls, make(map[string]bool, len(m.ToolCalls))
		case m.Role == llm.RoleTool:
			if len(calls) == 0 {
				return llm.BadParameter(fmt.Sprintf("messages[%d]", i), "role 为 tool 的消息必须紧跟在带 tool_calls 的 assistant 消息后面")
			}
			index := slices.IndexFunc(calls, func(c llm.ToolCall) bool { return c.ID == m.ToolCallID })
			if index < 0 {
				return llm.BadParameter(fmt.Sprintf("messages[%d].tool_call_id", i), "这条工具结果对应的调用不在前一条 assistant 消息的 tool_calls 里")
			}
			if answered[m.ToolCallID] {
				return llm.BadParameter(fmt.Sprintf("messages[%d].tool_call_id", i), "同一次工具调用只能回一条结果")
			}
			answered[m.ToolCallID] = true
			msgs[i].Name = calls[index].Name
		default:
			if err := unanswered(calls, answered, fmt.Sprintf("messages[%d]", i)); err != nil {
				return err
			}
			calls = nil
		}
	}
	return unanswered(calls, answered, "messages")
}

// unanswered 检查一轮工具调用是不是每一次都有了结果；有缺的时返回错误，说明缺的是哪些调用。calls 为空时不算。
func unanswered(calls []llm.ToolCall, answered map[string]bool, field string) error {
	var missing []string
	for _, call := range calls {
		if !answered[call.ID] {
			missing = append(missing, call.Name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return llm.BadParameter(field, "前面带 tool_calls 的 assistant 消息里，这些工具调用还没有结果："+
		strings.Join(missing, "、")+"。必须给每一次调用都回一条 role 为 tool 的消息")
}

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
