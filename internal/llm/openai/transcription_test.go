package openai

import (
	"bytes"
	"errors"
	"mime/multipart"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

// formItem 是上传的表单里的一项：filename 为空时是普通的字段，否则是一个文件。
type formItem struct {
	name, filename string
	data           []byte
}

// formBody 按先后的顺序拼一个 multipart/form-data 的请求体，返回请求体和它的 Content-Type。
func formBody(t *testing.T, items ...formItem) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for _, item := range items {
		out, err := w.CreatePart(map[string][]string{
			"Content-Disposition": {formDisposition(item.name, item.filename)},
			"Content-Type":        {"application/octet-stream"},
		})
		if err != nil {
			t.Fatalf("写表单项: %v", err)
		}
		if _, err := out.Write(item.data); err != nil {
			t.Fatalf("写表单项的内容: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("结束表单: %v", err)
	}
	return body.Bytes(), w.FormDataContentType()
}

func formDisposition(name, filename string) string {
	if filename == "" {
		return `form-data; name="` + name + `"`
	}
	return `form-data; name="` + name + `"; filename="` + filename + `"`
}

func TestDecodeTranscription(t *testing.T) {
	for _, endpoint := range []llm.Endpoint{llm.EndpointTranscription, llm.EndpointTranslation} {
		body, contentType := formBody(t,
			formItem{name: "file", filename: "clip.wav", data: []byte("RIFF…")},
			formItem{name: "model", data: []byte("whisper")},
			formItem{name: "response_format", data: []byte("srt")},
			formItem{name: "temperature", data: []byte("0.2")},
			formItem{name: "language", data: []byte("zh")},
		)

		req, err := DecodeTranscription(body, contentType, endpoint)

		if err != nil {
			t.Fatalf("DecodeTranscription() 报错: %v", err)
		}
		// 网关只看 model、stream 和 file 在不在；上传的请求体整个留着，转发时照抄
		if req.Endpoint != endpoint || req.Model != "whisper" || req.Stream || req.Upload == nil || len(req.Fields) != 0 {
			t.Errorf("解析结果不符合预期: %+v", req)
		}
	}

	// stream 按表单的写法认：没写是非流式；1、t 这些写法也算
	for text, want := range map[string]bool{"true": true, "false": false, "1": true, "0": false, "T": true} {
		body, contentType := formBody(t, formItem{name: "file", filename: "a.wav", data: []byte("x")}, formItem{name: "model", data: []byte("m")}, formItem{name: "stream", data: []byte(text)})

		req, err := DecodeTranscription(body, contentType, llm.EndpointTranscription)

		if err != nil || req.Stream != want {
			t.Errorf("stream 写成 %q 时应是 %v，实际 %+v, %v", text, want, req, err)
		}
	}
}

func TestDecodeTranscription_Bad(t *testing.T) {
	file := formItem{name: "file", filename: "clip.wav", data: []byte("RIFF…")}
	model := formItem{name: "model", data: []byte("whisper")}
	tests := []struct {
		name   string
		items  []formItem
		param  string
		inText string
	}{
		{"缺 model", []formItem{file}, "model", "必须提供 model"},
		{"model 是空的", []formItem{formItem{name: "model"}, file}, "model", "必须提供 model"},
		{"model 是一个文件", []formItem{file, {name: "model", filename: "m.txt", data: []byte("whisper")}}, "model", "必须提供 model"},
		{"缺 file", []formItem{model}, "file", "必须提供 file"},
		{"stream 的类型不对", []formItem{model, file, {name: "stream", data: []byte("yes")}}, "stream", "参数 stream 的类型不对"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, contentType := formBody(t, tt.items...)

			req, err := DecodeTranscription(body, contentType, llm.EndpointTranscription)

			var e *llm.Error
			if !errors.As(err, &e) || e.Status != 400 || e.Param != tt.param || !strings.Contains(e.Message, tt.inText) {
				t.Errorf("错误不符合预期: %v", err)
			}
			if req != nil {
				t.Errorf("出错时不应返回结果，实际 %+v", req)
			}
		})
	}

	notUpload := []struct {
		name        string
		contentType string
		inText      string
	}{
		{"不是 multipart 的上传", "application/json", "必须是 multipart/form-data"},
		{"没给分隔线", "multipart/form-data", "必须是 multipart/form-data"},
		{"请求体是空的", "multipart/form-data; boundary=abc", "不是合法的 multipart/form-data"},
	}
	for _, tt := range notUpload {
		t.Run(tt.name, func(t *testing.T) {
			body, _ := formBody(t, file, model)
			if tt.name == "请求体是空的" {
				body = nil
			}
			req, err := DecodeTranscription(body, tt.contentType, llm.EndpointTranscription)
			var e *llm.Error
			if !errors.As(err, &e) || e.Status != 400 || !strings.Contains(e.Message, tt.inText) {
				t.Errorf("错误不符合预期: %v", err)
			}
			if req != nil {
				t.Errorf("出错时不应返回结果，实际 %+v", req)
			}
		})
	}

	// 字段的先后不要紧：model 排在文件后面也认得
	body, contentType := formBody(t, file, model)
	if req, err := DecodeTranscription(body, contentType, llm.EndpointTranscription); err != nil || req.Model != "whisper" {
		t.Errorf("model 排在 file 后面时也应认得，实际 %+v, %v", req, err)
	}
}

// 表单的普通字段可以没有 Content-Type 这一行，Content-Disposition 的大小写各种写法都有：解析不看这些。
func TestDecodeTranscription_HeaderVariants(t *testing.T) {
	var body strings.Builder
	body.WriteString("--a-boundary-of-mine\r\n")
	body.WriteString("content-disposition: form-data; name=\"model\"\r\n\r\nwhisper\r\n")
	body.WriteString("--a-boundary-of-mine\r\n")
	body.WriteString("Content-Disposition: form-data; name=\"file\"; filename=\"clip.wav\"\r\n")
	body.WriteString("Content-Type: audio/wav\r\n\r\nRIFF…\r\n")
	body.WriteString("--a-boundary-of-mine--\r\n")

	req, err := DecodeTranscription([]byte(body.String()), "multipart/form-data; boundary=a-boundary-of-mine", llm.EndpointTranslation)

	if err != nil || req.Model != "whisper" || !req.Upload.Has("file") {
		t.Errorf("不符合预期: %+v, %v", req, err)
	}
}
