package llm

import (
	"encoding/json"
	"errors"
	"fmt"
)

// 下面三个是各入口协议解析请求时共用的小工具：网关只看请求里的某几个字段，其余的原样留着。

// DecodeObject 把一个 JSON 请求体解析成「字段名 → 原样的值」。语法错了和「是合法 JSON 但不是对象」分开说。
func DecodeObject(body []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			return nil, NewError(400, TypeInvalidRequest, "invalid_json", "请求体必须是一个 JSON 对象")
		}
		return nil, NewError(400, TypeInvalidRequest, "invalid_json", "请求体不是合法的 JSON: "+err.Error())
	}
	if fields == nil {
		return nil, NewError(400, TypeInvalidRequest, "invalid_json", "请求体必须是一个 JSON 对象")
	}
	return fields, nil
}

// RequiredString 取一个必须有、而且得是字符串的字段。
func RequiredString(raw json.RawMessage, name string) (string, error) {
	var text string
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", BadParameter(name, "参数 "+name+" 的类型不对")
		}
	}
	if text == "" {
		return "", BadParameter(name, "必须提供 "+name)
	}
	return text, nil
}

// OptionalBool 取一个布尔字段：没写、或者写成了 null 时是 missing；类型不对时返回错误。
func OptionalBool(raw json.RawMessage, name string, missing bool) (bool, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return missing, nil
	}
	var value bool
	if err := json.Unmarshal(raw, &value); err != nil {
		return false, BadParameter(name, fmt.Sprintf("参数 %s 的类型不对", name))
	}
	return value, nil
}
