package llm

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
)

// 下面两个是把「原样的值」写成 JSON 的小工具：各入口协议编码请求、各上游的适配器编码原样转发的请求时都用它。

// EncodeObject 把「字段名 → 原样的值」拼成一个 JSON 对象，字段按名字的先后排；值原样照抄。
func EncodeObject(fields map[string]json.RawMessage) []byte {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, name := range slices.Sorted(maps.Keys(fields)) {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(JSONString(name))
		out.WriteByte(':')
		out.Write(fields[name])
	}
	out.WriteByte('}')
	return out.Bytes()
}

// JSONString 把一个字符串写成 JSON 的写法。不转义 <、>、&：转义了意思也一样，但那就不是原来的写法了。
func JSONString(text string) json.RawMessage {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(text)
	return bytes.TrimRight(out.Bytes(), "\n")
}
