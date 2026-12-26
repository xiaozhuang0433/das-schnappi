package llm

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
)

// Upload 是一个用 multipart/form-data 上传的请求体：转写这类要带文件的接口用的。
// 和 JSON 的请求一样，网关只看表单里的某几个字段（model、stream 这些），文件的内容不解释：
// 整个请求体的原文留在这里，转发时照抄，只换模型名那一个字段（见 Forward）。
type Upload struct {
	// boundary 是调用方用的分隔线，从请求的 Content-Type 里取出来的。
	boundary string
	// body 是请求体的原文。
	body []byte
	// values 是表单里不带文件名的字段：名字 → 第一次出现的值。同一个名字出现多次时 OpenAI 的接口认第一个，这里也一样。
	values map[string]string
	// names 是出现过的字段名，带不带文件名都算。
	names map[string]bool
}

// ParseUpload 解析一个 multipart/form-data 的请求体，contentType 是请求的 Content-Type。
// 不是 multipart/form-data、没给分隔线、格式不对时返回 *Error（400）。
func ParseUpload(body []byte, contentType string) (*Upload, error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return nil, NewError(400, TypeInvalidRequest, "invalid_request", "请求必须是 multipart/form-data 的上传（带一个文件）")
	}
	u := &Upload{boundary: params["boundary"], body: body, values: map[string]string{}, names: map[string]bool{}}
	reader := multipart.NewReader(bytes.NewReader(body), u.boundary)
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			return u, nil
		}
		if err != nil {
			return nil, NewError(400, TypeInvalidRequest, "invalid_request", "请求体不是合法的 multipart/form-data: "+err.Error())
		}
		name := part.FormName()
		u.names[name] = true
		if part.FileName() != "" {
			continue
		}
		value, err := io.ReadAll(part)
		if err != nil {
			return nil, NewError(400, TypeInvalidRequest, "invalid_request", "请求体不是合法的 multipart/form-data: "+err.Error())
		}
		if _, seen := u.values[name]; !seen {
			u.values[name] = string(value)
		}
	}
}

// Value 取一个表单字段的值（第一次出现的那个）。没有这个字段、或者它是一个文件时 ok 为 false。
func (u *Upload) Value(name string) (string, bool) {
	value, ok := u.values[name]
	return value, ok
}

// Has 报告表单里有没有这个名字的字段，是一个文件（比如 file）也算有。
func (u *Upload) Has(name string) bool {
	return u.names[name]
}

// Forward 把这个请求体还原成发给上游的样子：field 这一项的值换成 value（模型名换成上游那边的），
// 其余的照抄——字段和文件的先后、每一项的请求头、文件的内容都不变。分隔线换了一个新的。
// 返回请求体和它的 Content-Type。
func (u *Upload) Forward(field, value string) (body []byte, contentType string) {
	var out bytes.Buffer
	w := multipart.NewWriter(&out)
	reader := multipart.NewReader(bytes.NewReader(u.body), u.boundary)
	for {
		part, err := reader.NextRawPart()
		if err != nil {
			// 读到头了（io.EOF）。能解析的请求体走到这里不会出别的错
			break
		}
		target, err := w.CreatePart(part.Header)
		if err != nil {
			break
		}
		if part.FormName() == field && part.FileName() == "" {
			_, _ = io.WriteString(target, value)
			continue
		}
		_, _ = io.Copy(target, part)
	}
	_ = w.Close()
	return out.Bytes(), w.FormDataContentType()
}
