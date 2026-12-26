package llm

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"strings"
	"testing"
)

// formPart 是上传的表单里的一项：filename 为空时是普通的字段，否则是一个文件。
type formPart struct {
	name, filename string
	data           []byte
}

// buildForm 按先后的顺序拼一个 multipart/form-data 的请求体，返回请求体和它的 Content-Type。
func buildForm(t *testing.T, parts ...formPart) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for _, p := range parts {
		var out io.Writer
		if p.filename == "" {
			out, _ = w.CreateFormField(p.name)
		} else {
			out, _ = w.CreateFormFile(p.name, p.filename)
		}
		if _, err := out.Write(p.data); err != nil {
			t.Fatalf("写表单项: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("结束表单: %v", err)
	}
	return body.Bytes(), w.FormDataContentType()
}

// readForm 把一个 multipart/form-data 的请求体按先后的顺序读出来：每一项的名字、文件名和内容。
func readForm(t *testing.T, body []byte, contentType string) []formPart {
	t.Helper()
	r := multipart.NewReader(bytes.NewReader(body), boundaryOf(t, contentType))
	var parts []formPart
	for {
		part, err := r.NextRawPart()
		if errors.Is(err, io.EOF) {
			return parts
		}
		if err != nil {
			t.Fatalf("读表单项: %v", err)
		}
		data, err := io.ReadAll(part)
		if err != nil {
			t.Fatalf("读表单项的内容: %v", err)
		}
		parts = append(parts, formPart{name: part.FormName(), filename: part.FileName(), data: data})
	}
}

func boundaryOf(t *testing.T, contentType string) string {
	t.Helper()
	_, params, err := mime.ParseMediaType(contentType)
	if err != nil || params["boundary"] == "" {
		t.Fatalf("Content-Type 里没有分隔线: %q", contentType)
	}
	return params["boundary"]
}

var clip = []byte("RIFF\x24\x08\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x00")

func TestParseUpload(t *testing.T) {
	body, contentType := buildForm(t,
		formPart{name: "file", filename: "clip.wav", data: clip},
		formPart{name: "model", data: []byte("whisper")},
		formPart{name: "response_format", data: []byte("text")},
		formPart{name: "model", data: []byte("second")},
		formPart{name: "empty", data: nil},
	)

	u, err := ParseUpload(body, contentType)

	if err != nil {
		t.Fatalf("ParseUpload() 报错: %v", err)
	}
	for name, want := range map[string]string{"model": "whisper", "response_format": "text", "empty": ""} {
		if got, ok := u.Value(name); !ok || got != want {
			t.Errorf("Value(%q) = %q, %v，期望 %q", name, got, ok, want)
		}
	}
	// 同名的字段出现多次时认第一个，和 OpenAI 的接口一致
	// 文件不算普通的字段，但名字是有的
	if got, ok := u.Value("file"); ok {
		t.Errorf("文件不应算作普通的字段，实际 %q", got)
	}
	for _, name := range []string{"file", "model", "response_format", "empty"} {
		if !u.Has(name) {
			t.Errorf("Has(%q) 应为 true", name)
		}
	}
	if u.Has("nope") {
		t.Error("Has(\"nope\") 应为 false")
	}

	// Content-Type 的写法大小写不一、分隔线带着引号，都认
	weird := "MULTIPART/Form-Data; charset=utf-8; boundary=\"" + boundaryOf(t, contentType) + "\""
	if _, err := ParseUpload(body, weird); err != nil {
		t.Errorf("Content-Type 的写法不一样时也应认得，实际报错: %v", err)
	}
}

func TestParseUpload_Bad(t *testing.T) {
	good, contentType := buildForm(t, formPart{name: "file", filename: "a.wav", data: clip})
	boundary := boundaryOf(t, contentType)
	tests := []struct {
		name        string
		contentType string
		body        []byte
		inText      string
	}{
		{"不是 multipart", "application/json", []byte(`{"model":"m"}`), "必须是 multipart/form-data"},
		{"没给分隔线", "multipart/form-data", good, "必须是 multipart/form-data"},
		{"是别的 multipart", "multipart/mixed; boundary=" + boundary, good, "必须是 multipart/form-data"},
		{"请求体是空的", contentType, nil, "不是合法的 multipart/form-data"},
		{"分隔线对不上", "multipart/form-data; boundary=" + strings.Repeat("x", 40), good, "不是合法的 multipart/form-data"},
		{"一项没有写完", contentType, good[:len(good)-40], "不是合法的 multipart/form-data"},
		{"Content-Type 是空的", "", good, "必须是 multipart/form-data"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			u, err := ParseUpload(tt.body, tt.contentType)

			var e *Error
			if !errors.As(err, &e) || e.Status != 400 || e.Type != TypeInvalidRequest || !strings.Contains(e.Message, tt.inText) {
				t.Errorf("不符合预期: %v", err)
			}
			if u != nil {
				t.Errorf("出错时不应返回结果，实际 %+v", u)
			}
		})
	}
}

func TestUpload_Forward(t *testing.T) {
	body, contentType := buildForm(t,
		formPart{name: "file", filename: "录音.wav", data: clip},
		formPart{name: "model", data: []byte("whisper")},
		formPart{name: "response_format", data: []byte("verbose_json")},
		formPart{name: "prompt", data: []byte("以下是普通话。<>&")},
	)

	got, gotType := (&Upload{boundary: boundaryOf(t, contentType), body: body}).Forward("model", "real-model")

	// 只有 model 那一项的值换了；各项的先后、名字、文件名、别的内容都不变
	want := []formPart{
		{name: "file", filename: "录音.wav", data: clip},
		{name: "model", data: []byte("real-model")},
		{name: "response_format", data: []byte("verbose_json")},
		{name: "prompt", data: []byte("以下是普通话。<>&")},
	}
	if parts := readForm(t, got, gotType); len(parts) != len(want) {
		t.Errorf("转发的请求体里有 %d 项，期望 %d 项: %+v", len(parts), len(want), parts)
	} else {
		for i := range want {
			if parts[i].name != want[i].name || parts[i].filename != want[i].filename || !bytes.Equal(parts[i].data, want[i].data) {
				t.Errorf("第 %d 项 = %q %q %q，期望 %q %q %q", i+1, parts[i].name, parts[i].filename, parts[i].data, want[i].name, want[i].filename, want[i].data)
			}
		}
	}
	if newBoundary := boundaryOf(t, gotType); newBoundary == boundaryOf(t, contentType) || !strings.HasPrefix(gotType, "multipart/form-data; boundary=") {
		t.Errorf("分隔线应换一个新的，Content-Type 跟着它走，实际 %q（原来是 %q）", gotType, contentType)
	}
	// 文件那一项的请求头留着：Content-Disposition 带着文件名，Content-Type 说明它是什么
	headerOf := func(part formPart) string {
		r := multipart.NewReader(bytes.NewReader(got), boundaryOf(t, gotType))
		for {
			p, err := r.NextRawPart()
			if err != nil {
				t.Fatalf("读表单项: %v", err)
			}
			if p.FormName() == part.name {
				return p.Header.Get("Content-Type") + " | " + p.Header.Get("Content-Disposition")
			}
		}
	}
	if got := headerOf(want[0]); !strings.Contains(got, "application/octet-stream") || !strings.Contains(got, `filename="录音.wav"`) {
		t.Errorf("文件那一项的请求头不符合预期: %s", got)
	}
}

func TestUpload_Forward_KeepsWhatItDoesNotReplace(t *testing.T) {
	// 同名的字段都换；名字叫 model 的文件不是模型名那一项，不换
	body, contentType := buildForm(t,
		formPart{name: "model", data: []byte("a")},
		formPart{name: "model", filename: "model.bin", data: []byte("file-bytes")},
		formPart{name: "model", data: []byte("b")},
	)

	got, gotType := (&Upload{boundary: boundaryOf(t, contentType), body: body}).Forward("model", "real")

	want := []formPart{
		{name: "model", data: []byte("real")},
		{name: "model", filename: "model.bin", data: []byte("file-bytes")},
		{name: "model", data: []byte("real")},
	}
	parts := readForm(t, got, gotType)
	for i := range want {
		if i >= len(parts) || parts[i].name != want[i].name || parts[i].filename != want[i].filename || !bytes.Equal(parts[i].data, want[i].data) {
			t.Errorf("第 %d 项不符合预期:\n实际 %+v\n期望 %+v", i+1, parts, want)
		}
	}
}
