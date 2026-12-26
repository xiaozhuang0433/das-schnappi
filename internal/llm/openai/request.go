package openai

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// DecodeChatRequest 把 OpenAI 格式的对话请求体解析成中间格式。
//
// 只解码网关自己要用的三样：model（选去处）、messages（过转换规则）、stream（决定怎么转发应答）。
// 其余的参数网关不认识也不必认识：原样留在 Fields 里，转发时带给上游，由上游决定支不支持。
// 请求体不是 JSON 对象、缺 model 或 messages、消息的写法不对时返回 *llm.Error，说明里带着是哪个参数。
func DecodeChatRequest(body []byte) (*llm.ChatRequest, error) {
	fields, err := decodeObject(body)
	if err != nil {
		return nil, err
	}
	req := &llm.ChatRequest{Fields: fields}

	model, err := requiredString(fields["model"], "model")
	if err != nil {
		return nil, err
	}
	req.Model = model

	messages, err := decodeMessages(fields["messages"])
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return nil, llm.BadParameter("messages", "必须提供 messages，至少一条")
	}
	req.Messages = messages
	// 消息的原样写法一条一条留在 Message.Raw 里就够了：整个数组的副本用不着，趁早放开
	delete(fields, "messages")

	// 没写就是非流式
	stream, err := decodeStream(fields["stream"])
	if err != nil {
		return nil, err
	}
	req.Stream = stream
	return req, nil
}

// EncodeChatRequest 把中间格式的对话请求还原成 OpenAI 格式的请求体，发给上游那边的模型 model。
//
// 顶层只动两处：model 换成上游那边的名字，messages 换成转换之后的样子；其余的字段原样带上。
// messages 里，规则没动过的消息原样保留；动过的只改被改的字段（角色，或者合并后的内容），这条消息里别的字段照旧。
// 原样的东西是照抄的，不再走一遍编码器：编码器会把 <、>、& 改写成转义的形式、去掉值里的空白，意思没变，但已经不是调用方给的原样。
func EncodeChatRequest(req *llm.ChatRequest, model string) []byte {
	fields := make(map[string]json.RawMessage, len(req.Fields)+3)
	maps.Copy(fields, req.Fields)
	fields["model"] = jsonString(model)
	if req.Stream {
		fields["stream"] = json.RawMessage("true")
	}
	var messages bytes.Buffer
	messages.WriteByte('[')
	for i, m := range req.Messages {
		if i > 0 {
			messages.WriteByte(',')
		}
		messages.Write(encodeMessage(m))
	}
	messages.WriteByte(']')
	fields["messages"] = messages.Bytes()
	return encodeObject(fields)
}

// encodeObject 把「字段名 → 原样的值」拼成一个 JSON 对象，字段按名字的先后排；值原样照抄。
func encodeObject(fields map[string]json.RawMessage) []byte {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, name := range slices.Sorted(maps.Keys(fields)) {
		if i > 0 {
			out.WriteByte(',')
		}
		out.WriteString(string(jsonString(name)))
		out.WriteByte(':')
		out.Write(fields[name])
	}
	out.WriteByte('}')
	return out.Bytes()
}

// decodeObject 把一个请求体解析成「字段名 → 原样的值」。语法错了和「是合法 JSON 但不是对象」分开说。
func decodeObject(body []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return nil, llm.NewError(400, llm.TypeInvalidRequest, "invalid_json", "请求体必须是一个 JSON 对象")
		}
		return nil, llm.NewError(400, llm.TypeInvalidRequest, "invalid_json", "请求体不是合法的 JSON: "+err.Error())
	}
	if fields == nil {
		return nil, llm.NewError(400, llm.TypeInvalidRequest, "invalid_json", "请求体必须是一个 JSON 对象")
	}
	return fields, nil
}

// decodeStream 取 stream：没写、或者写成 null 就是非流式；类型不对时返回错误。
func decodeStream(raw json.RawMessage) (bool, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return false, nil
	}
	var stream bool
	if err := json.Unmarshal(raw, &stream); err != nil {
		return false, llm.BadParameter("stream", "参数 stream 的类型不对")
	}
	return stream, nil
}

// requiredString 取一个必须有、而且得是字符串的字段。
func requiredString(raw json.RawMessage, name string) (string, error) {
	var text string
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", llm.BadParameter(name, "参数 "+name+" 的类型不对")
		}
	}
	if text == "" {
		return "", llm.BadParameter(name, "必须提供 "+name)
	}
	return text, nil
}

func decodeMessages(raw json.RawMessage) ([]llm.Message, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, llm.BadParameter("messages", "必须提供 messages，至少一条")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, llm.BadParameter("messages", "参数 messages 必须是消息组成的数组")
	}
	messages := make([]llm.Message, 0, len(items))
	// calls 是最近一条带工具调用的 assistant 消息发起的调用，用来给工具结果填上工具名
	var calls []llm.ToolCall
	for i, item := range items {
		m, err := decodeMessage(item)
		if err != nil {
			// 出错的位置补上是第几条消息
			var e *llm.Error
			if errors.As(err, &e) {
				e.Param = fmt.Sprintf("messages[%d]%s", i, strings.TrimPrefix(e.Param, "messages"))
			}
			return nil, err
		}
		switch m.Role {
		case llm.RoleAssistant:
			calls = m.ToolCalls
		case llm.RoleTool:
			for _, call := range calls {
				if call.ID == m.ToolCallID {
					m.Name = call.Name
				}
			}
		default:
			calls = nil
		}
		messages = append(messages, m)
	}
	return messages, nil
}

// decodeMessage 解出一条消息在网关眼里的样子，只看 role、content、tool_calls、tool_call_id 这几样；
// 其余的字段不解释，整条消息的原样写法留在 Raw 里。
// 出错时 Param 以 "messages" 开头，由调用方补上是第几条。
func decodeMessage(item json.RawMessage) (llm.Message, error) {
	var m struct {
		Role      string          `json:"role"`
		Content   json.RawMessage `json:"content"`
		ToolCalls []struct {
			ID       string `json:"id"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
		FunctionCall json.RawMessage `json:"function_call"`
		ToolCallID   string          `json:"tool_call_id"`
	}
	if err := json.Unmarshal(item, &m); err != nil {
		return llm.Message{}, llm.BadParameter("messages", "消息必须是 JSON 对象：role 是字符串，content 是字符串或者内容块数组")
	}
	if m.Role == "" {
		return llm.Message{}, llm.BadParameter("messages.role", "消息必须有 role")
	}
	message := llm.Message{Role: llm.Role(m.Role), ToolCallID: m.ToolCallID, Raw: slices.Clone(item)}
	content, opaque, err := decodeContent(m.Content)
	if err != nil {
		return llm.Message{}, err
	}
	message.Content, message.Opaque = content, opaque
	// 旧的函数调用网关也不解释
	if len(m.FunctionCall) > 0 && string(m.FunctionCall) != "null" {
		message.Opaque = true
	}
	for _, call := range m.ToolCalls {
		message.ToolCalls = append(message.ToolCalls, llm.ToolCall{ID: call.ID, Name: call.Function.Name, Arguments: call.Function.Arguments})
	}
	return message, nil
}

// decodeContent 取出消息里的文字。内容块数组里的文字按先后拼成一段。
// 有网关不解释的内容块（图片这类）时 opaque 为 true：这条消息只能挪位置，不能改写。
func decodeContent(raw json.RawMessage) (text string, opaque bool, err error) {
	if len(raw) == 0 || string(raw) == "null" {
		return "", false, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, false, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", false, llm.BadParameter("messages.content", "content 必须是字符串，或者内容块组成的数组")
	}
	var b strings.Builder
	for _, part := range parts {
		if part.Type == "" || part.Type == "text" {
			b.WriteString(part.Text)
			continue
		}
		opaque = true
	}
	return b.String(), opaque, nil
}

// encodeMessage 把一条消息还原成 OpenAI 的写法。
func encodeMessage(m llm.Message) json.RawMessage {
	if len(m.Raw) > 0 {
		if original, err := decodeMessage(m.Raw); err == nil {
			if sameMessage(original, m) {
				// 规则没动过这条消息：原样交出去
				return m.Raw
			}
			if patched, err := patchMessage(m.Raw, original, m); err == nil {
				return patched
			}
		}
	}
	return buildMessage(m)
}

// sameMessage 判断规则有没有动过这条消息：网关看的几个字段都和原样里的一样，就是没动过。
func sameMessage(a, b llm.Message) bool {
	return a.Role == b.Role && a.Content == b.Content && a.ToolCallID == b.ToolCallID && slices.Equal(a.ToolCalls, b.ToolCalls)
}

// patchMessage 在消息的原样写法上只改规则动过的字段，别的不碰。
func patchMessage(raw json.RawMessage, from, to llm.Message) (json.RawMessage, error) {
	replace := map[string]json.RawMessage{}
	if from.Role != to.Role {
		replace["role"] = jsonString(string(to.Role))
	}
	if from.Content != to.Content {
		replace["content"] = jsonString(to.Content)
	}
	return patchObject(raw, replace)
}

// patchObject 在一个 JSON 对象上改几个顶层字段：replace 里的字段换成给定的值，原来没有的就补在最后；
// 其余的成员原样保留，先后也不变。object 不是合法的 JSON 对象时返回错误。
func patchObject(object []byte, replace map[string]json.RawMessage) (json.RawMessage, error) {
	left := maps.Clone(replace)
	var out bytes.Buffer
	count, err := writeMembers(&out, object, func(name string, value json.RawMessage) json.RawMessage {
		if v, ok := left[name]; ok {
			delete(left, name)
			return v
		}
		return value
	})
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(left)) {
		if count > 0 {
			out.WriteByte(',')
		}
		count++
		out.WriteString(string(jsonString(name)))
		out.WriteByte(':')
		out.Write(left[name])
	}
	return append(append([]byte{'{'}, out.Bytes()...), '}'), nil
}

// writeMembers 把一个 JSON 对象的顶层成员按先后写进 out（只有成员，不含两边的花括号），每个成员的值先经 visit 换成要写出的值。
// 只看顶层，值里面原样照抄。返回写了几项。object 不是完整的 JSON 对象时返回错误。
func writeMembers(out *bytes.Buffer, object []byte, visit func(name string, value json.RawMessage) json.RawMessage) (int, error) {
	dec := json.NewDecoder(bytes.NewReader(object))
	if _, err := dec.Token(); err != nil {
		return 0, err
	}
	count := 0
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return 0, err
		}
		name, _ := token.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return 0, err
		}
		if count > 0 {
			out.WriteByte(',')
		}
		count++
		out.WriteString(string(jsonString(name)))
		out.WriteByte(':')
		out.Write(visit(name, value))
	}
	// 收尾的右花括号也要读到：读不到说明对象没有写完
	if _, err := dec.Token(); err != nil {
		return 0, err
	}
	return count, nil
}

// buildMessage 按字段拼出一条消息：这条消息不是从请求里解出来的，没有原样可依。
func buildMessage(m llm.Message) json.RawMessage {
	object := map[string]json.RawMessage{"role": jsonString(string(m.Role))}
	if len(m.ToolCalls) == 0 || m.Content != "" {
		object["content"] = jsonString(m.Content)
	}
	if len(m.ToolCalls) > 0 {
		calls := make([]json.RawMessage, 0, len(m.ToolCalls))
		for _, call := range m.ToolCalls {
			function, _ := json.Marshal(map[string]string{"name": call.Name, "arguments": call.Arguments})
			callJSON, _ := json.Marshal(map[string]json.RawMessage{
				"id": jsonString(call.ID), "type": jsonString("function"), "function": function,
			})
			calls = append(calls, callJSON)
		}
		callsJSON, _ := json.Marshal(calls)
		object["tool_calls"] = callsJSON
	}
	if m.ToolCallID != "" {
		object["tool_call_id"] = jsonString(m.ToolCallID)
	}
	out, _ := json.Marshal(object)
	return out
}

// jsonString 把一个字符串写成 JSON 的写法。不转义 <、>、&：转义了意思也一样，但那就不是原来的写法了。
func jsonString(text string) json.RawMessage {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(text)
	return bytes.TrimRight(out.Bytes(), "\n")
}
