package server

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/config"
)

// ---- 音频：语音合成、转写、翻译 ----

// audioBytes 是假上游的语音合成应答（一段 WAV 文件的内容，不是文字）。够长，分几次写才看得出是读到多少交多少。
var audioBytes = bytes.Repeat([]byte("RIFF\x00\x01WAVEfmt \x10\x00data"), 2000)

// transcriptLines 是假上游的转写流式应答（Ollama 的写法：只有 data: 行，没有 event: 行），
// 以 transcript.text.done 收尾，没有结束标记。每一项是流里的一行。
var transcriptLines = []string{
	`data: {"type":"transcript.text.delta","delta":"你好"}`,
	``,
	`data: {"type":"transcript.text.delta","delta":"世界"}`,
	``,
	`data: {"type":"transcript.text.done","text":"你好世界"}`,
	``,
}

// transcriptText 是假上游的转写应答：response_format 是 text、srt、vtt 时交回的文字，其余的格式见 transcriptJSON。
const (
	transcriptText = "你好世界\n"
	transcriptJSON = `{"text":"你好世界"}`
)

// seenUpload 是假上游收到的一个上传：请求的 Content-Type，和按先后的每一项。
type seenUpload struct {
	path        string
	contentType string
	parts       []uploadPart
}

// uploadPart 是上传里的一项。filename 为空时是普通的字段，否则是一个文件。
type uploadPart struct {
	name        string
	filename    string
	contentType string
	data        []byte
}

// field 取上传里一个表单字段的值（第一次出现的那个）。
func (u seenUpload) field(name string) string {
	for _, p := range u.parts {
		if p.name == name && p.filename == "" {
			return string(p.data)
		}
	}
	return ""
}

// file 取上传里 file 那一项的内容。没有时为 nil。
func (u seenUpload) file() []byte {
	for _, p := range u.parts {
		if p.name == "file" && p.filename != "" {
			return p.data
		}
	}
	return nil
}

// speechModelReply 是假上游的 /v1/audio/speech。应答是音频：Content-Type 是 audio/<response_format>（默认 wav），
// 分几次写出去。按模型名区分：missing 不存在（404）；no-speech 不支持语音合成（400）；html 回一个网页；
// error-object 状态码 200、应答体却是一条错误；cut-stream 写了一段之后连接突然断开。
func speechModelReply(w http.ResponseWriter, req map[string]any) {
	switch req["model"] {
	case "missing":
		replyError(w, http.StatusNotFound, `model "missing" not found, try pulling it first`)
		return
	case "no-speech":
		replyError(w, http.StatusBadRequest, `"no-speech" does not support speech`)
		return
	case "html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!DOCTYPE html>\n<html>登录页</html>\n"))
		return
	case "error-object":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(`{"error":{"message":"speech model produced no audio","type":"api_error","param":null,"code":null}}`))
		return
	}
	format := "wav"
	if v, ok := req["response_format"].(string); ok {
		format = v
	}
	w.Header().Set("Content-Type", "audio/"+format)
	content := audioBytes
	if req["model"] == "cut-stream" {
		content = content[:5000]
	}
	for start := 0; start < len(content); start += 7000 {
		end := min(start+7000, len(content))
		_, _ = w.Write(content[start:end])
		w.(http.Flusher).Flush()
	}
	if req["model"] == "cut-stream" {
		panic(http.ErrAbortHandler)
	}
}

// rememberUpload 读出转写、翻译接口收到的上传并记下，然后按其中的字段应答（见 transcriptionReply）。
func (f *chatOllama) rememberUpload(w http.ResponseWriter, r *http.Request) {
	u := seenUpload{path: r.URL.Path, contentType: r.Header.Get("Content-Type")}
	if _, params, err := mime.ParseMediaType(u.contentType); err == nil {
		reader := multipart.NewReader(r.Body, params["boundary"])
		for {
			part, err := reader.NextRawPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				u.parts = nil
				break
			}
			data, _ := io.ReadAll(part)
			u.parts = append(u.parts, uploadPart{name: part.FormName(), filename: part.FileName(), contentType: part.Header.Get("Content-Type"), data: data})
		}
	}
	f.mu.Lock()
	f.uploads = append(f.uploads, u)
	f.mu.Unlock()
	transcriptionReply(w, u)
}

// allUploads 取上游收到过的全部上传，按先后。
func (f *chatOllama) allUploads() []seenUpload {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]seenUpload(nil), f.uploads...)
}

// transcriptionReply 是假上游的 /v1/audio/transcriptions、/v1/audio/translations。
// 表单字段决定它怎么应答：
//   - model：missing 不存在（404）；no-audio 不支持音频输入（400）；html 回一个网页；
//     error-object 状态码 200、应答体却是一条错误
//   - stream 为真时是事件流（见 transcriptLines）：broken-stream 输出过内容之后没有收尾就断了；
//     cut-stream 输出过一段之后连接突然断开；error-first 的第一行就是一条错误；error-mid 输出过一段之后是一条错误；
//     model 是 named 时每个事件前面带一行 event:（OpenAI 的写法）
//   - response_format 是 text、srt、vtt 时交回纯文字，其余的（json、verbose_json）交回 JSON
func transcriptionReply(w http.ResponseWriter, u seenUpload) {
	if u.parts == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	model := u.field("model")
	stream, _ := strconv.ParseBool(u.field("stream"))
	if !stream {
		switch model {
		case "missing":
			replyError(w, http.StatusNotFound, `model "missing" not found, try pulling it first`)
			return
		case "no-audio":
			replyError(w, http.StatusBadRequest, `"qwen3.5:9b" does not support audio input`)
			return
		case "html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<!DOCTYPE html>\n<html>登录页</html>\n"))
			return
		case "error-object":
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(`{"error":{"message":"模型加载失败","type":"api_error","param":null,"code":null}}`))
			return
		}
		switch u.field("response_format") {
		case "text", "srt", "vtt":
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(transcriptText))
		default:
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = w.Write([]byte(transcriptJSON))
		}
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	lines := transcriptLines
	if model == "named" {
		// OpenAI 的写法：每个事件前面带一行 event:，最后有一个结束标记
		lines = []string{
			"event: transcript.text.delta",
			transcriptLines[0], ``,
			"event: transcript.text.done",
			transcriptLines[4], ``,
			`data: [DONE]`, ``,
		}
	}
	said := strings.Join(lines[:3], "\n") + "\n"
	switch model {
	case "missing":
		replyError(w, http.StatusNotFound, `model "missing" not found, try pulling it first`)
		return
	case "html":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!DOCTYPE html>\n<html>登录页</html>\n"))
		return
	case "broken-stream":
		_, _ = w.Write([]byte(said))
		return
	case "cut-stream":
		_, _ = w.Write([]byte(said))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	case "error-first":
		_, _ = w.Write([]byte(`data: {"error":{"message":"模型加载失败","type":"api_error","param":null,"code":null}}` + "\n\n"))
		return
	case "error-mid":
		_, _ = w.Write([]byte(said + `data: {"error":{"message":"context canceled","type":"api_error","param":null,"code":null}}` + "\n\n"))
		return
	}
	var out strings.Builder
	for _, line := range lines {
		out.WriteString(line + "\n")
	}
	_, _ = w.Write([]byte(out.String()))
}

// uploadItem 是拼一份上传时的一项：filename 为空时是普通的字段，否则是一个文件。
type uploadItem struct {
	name, filename string
	data           []byte
}

// buildUpload 按先后的顺序拼一份转写（或者翻译）的请求，返回请求体和它的 Content-Type。
func buildUpload(t *testing.T, items ...uploadItem) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for _, item := range items {
		var out io.Writer
		if item.filename == "" {
			out, _ = w.CreateFormField(item.name)
		} else {
			out, _ = w.CreateFormFile(item.name, item.filename)
		}
		if _, err := out.Write(item.data); err != nil {
			t.Fatalf("写上传的内容: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("结束上传: %v", err)
	}
	return body.Bytes(), w.FormDataContentType()
}

// clip 是一份音频文件的内容。
var clip = bytes.Repeat([]byte("RIFF\x00WAVEfmt "), 2000)

// postUpload 发一个上传的请求并返回响应。
func postUpload(t *testing.T, h http.Handler, path string, body []byte, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// ---- 语音合成 ----

func TestSpeech_Audio(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	rec := postJSON(t, h, speechPath, `{"model":"tts","input":"你好","voice":"alloy","response_format":"wav"}`, nil)

	if rec.Code != http.StatusOK || !rec.Flushed {
		t.Fatalf("状态码 = %d，已刷新 = %v；响应: %q", rec.Code, rec.Flushed, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); got != "audio/wav" {
		t.Errorf("Content-Type 应照上游的写，实际 %q", got)
	}
	// 音频原样交回，一个字节都不差
	if !bytes.Equal(rec.Body.Bytes(), audioBytes) {
		t.Errorf("音频应原样交回，实际 %d 个字节，期望 %d 个", rec.Body.Len(), len(audioBytes))
	}
	for header, want := range map[string]string{upstreamHeader: "fake", modelHeader: "tts", transformHeader: ""} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q，期望 %q", header, got, want)
		}
	}
	// 音频不是事件流：不带头 event-stream 的那几个响应头
	if got := rec.Header().Get("X-Accel-Buffering"); got != "" {
		t.Errorf("音频的应答不应带 X-Accel-Buffering，实际 %q", got)
	}
}

func TestSpeech_FormatIsUpToUpstream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	// 网关不看 response_format、speed、stream_format 这些：原样带给上游，上游认哪个是上游的事
	rec := postJSON(t, h, speechPath, `{"model":"tts","input":"你好","response_format": "pcm","speed": 1.0,"stream_format":"sse","some_future_param":[1]}`, nil)

	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "audio/pcm" || !bytes.Equal(rec.Body.Bytes(), audioBytes) {
		t.Errorf("不符合预期: %d %s %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	want := `{"input":"你好","model":"tts","response_format":"pcm","some_future_param":[1],"speed":1.0,"stream_format":"sse"}`
	if got := f.rawRequest(); got != want {
		t.Errorf("上游收到的请求不符合预期:\n实际 %s\n期望 %s", got, want)
	}
}

// 经路由时请求里的模型名换成上游那边的；音频里没有模型名可换，原样交回。
func TestSpeech_RouteAlias(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	added := postJSON(t, h, routesPath, `{"name":"tts","targets":[{"upstream":"fake","model":"real-tts","weight":1}]}`, nil)
	if added.Code != http.StatusOK {
		t.Fatalf("添加路由: %d %s", added.Code, added.Body)
	}

	rec := postJSON(t, h, speechPath, `{"model":"tts","input":"你好"}`, nil)

	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), audioBytes) {
		t.Errorf("音频应原样交回，实际 %d", rec.Code)
	}
	if got := f.request()["model"]; got != "real-tts" {
		t.Errorf("上游那边的模型名 = %v，期望 real-tts", got)
	}
	if got := rec.Header().Get(modelHeader); got != "real-tts" {
		t.Errorf("%s = %q，期望 real-tts（上游那边的名字）", modelHeader, got)
	}
}

func TestSpeech_UpstreamErrors(t *testing.T) {
	f := newFakeOllama(t)
	s := newProxyServer(t, f)
	h := s.Handler()
	tests := []struct {
		name   string
		model  string
		status int
		code   string
		inText string
	}{
		{"模型不存在", "missing", http.StatusNotFound, "model_not_found", `model "missing" not found`},
		{"模型不支持语音合成", "no-speech", http.StatusBadRequest, "", "does not support speech"},
		// 状态码是 200、应答却是一个网页（反向代理回的登录页）：按应答格式不对处理，不把它当成音频交出去
		{"应答是一个网页", "html", http.StatusBadGateway, "upstream_bad_response", "是一个网页"},
		{"状态码 200、应答却是一条错误", "error-object", http.StatusBadGateway, "upstream_error", "produced no audio"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postJSON(t, h, speechPath, `{"model":"`+tt.model+`","input":"你好"}`, nil)

			var got chatError
			decodeJSON(t, rec, &got)
			if rec.Code != tt.status || !strings.Contains(got.Error.Message, tt.inText) {
				t.Errorf("状态码 = %d，期望 %d；响应: %s", rec.Code, tt.status, rec.Body)
			}
			if (got.Error.Code == nil) != (tt.code == "") || (tt.code != "" && *got.Error.Code != tt.code) {
				t.Errorf("code 不符合预期: %s", rec.Body)
			}
			// 出错时不应开始写音频
			if rec.Flushed || strings.HasPrefix(rec.Header().Get("Content-Type"), "audio/") {
				t.Errorf("出错时流不应开始: Content-Type=%q flushed=%v", rec.Header().Get("Content-Type"), rec.Flushed)
			}
			if upstream := rec.Header().Get(upstreamHeader); upstream != "fake" {
				t.Errorf("%s = %q，期望 fake", upstreamHeader, upstream)
			}
		})
	}

	f.Close()
	rec := postJSON(t, h, speechPath, `{"model":"tts","input":"你好"}`, nil)
	if got := decodeChatError(t, rec); rec.Code != http.StatusBadGateway || !strings.Contains(got.Error.Message, "连不上上游") {
		t.Errorf("连不上上游：状态码 = %d，期望 502；响应: %s", rec.Code, rec.Body)
	}
}

// 音频写到一半上游断了：已经交出去的收不回来，流里也写不进错误，网关直接断开和调用方的连接，
// 让调用方知道这段音频不完整（读响应体时报错），而不是拿到一个看着完整的 200。
func TestSpeech_StreamBreaks(t *testing.T) {
	var logs bytes.Buffer
	s := newProxyServer(t, newFakeOllama(t))
	s.logger = slog.New(slog.NewTextHandler(&logs, nil))
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	resp, err := srv.Client().Post(srv.URL+speechPath, "application/json", strings.NewReader(`{"model":"cut-stream","input":"你好"}`))
	if err != nil {
		t.Fatalf("发请求: %v", err)
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)

	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "audio/wav" {
		t.Errorf("流已经开始，应为 200 audio/wav，实际 %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if readErr == nil {
		t.Errorf("连接应被网关断开（读到一半报错），实际顺顺当当读完了 %d 个字节", len(body))
	}
	if !bytes.Equal(body, audioBytes[:5000]) {
		t.Errorf("断之前交出去的应是前 5000 个字节，实际 %d 个", len(body))
	}

	// 日志是处理请求的那个 goroutine 写的：等它退出来再读（Close 会等在途的请求处理完），不然两边没有先后关系
	srv.Close()

	// 日志：一条转发失败（原因里带着断开的来历），一条访问日志（响应头已经发出去了，状态码仍是 200）
	var failed, request string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "msg=转发失败") {
			failed = line
		}
		if strings.Contains(line, `msg="HTTP 请求"`) && strings.Contains(line, "path="+speechPath) {
			request = line
		}
	}
	if !strings.Contains(failed, "level=ERROR") || !strings.Contains(failed, "unexpected EOF") {
		t.Errorf("应记一条转发失败的日志，带着断开的来历，实际:\n%s", failed)
	}
	// 响应是中途中止的（panic(http.ErrAbortHandler)），访问日志不能跟着丢
	if !strings.Contains(request, "status=200") || !strings.Contains(request, "requestId="+resp.Header.Get("X-Request-Id")) {
		t.Errorf("中止的响应也要留下访问日志（状态码仍是 200，带着请求 ID），实际:\n%s", request)
	}
}

func TestSpeech_NoUpstream(t *testing.T) {
	s := New(Options{Config: config.Default(), Logger: newDiscardLogger(), Web: testWeb})

	rec := postJSON(t, s.Handler(), speechPath, `{"model":"tts","input":"你好"}`, nil)

	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"no_upstream"`) {
		t.Errorf("没有上游时应返回 503 no_upstream，实际 %d %s", rec.Code, rec.Body)
	}
}

func TestSpeech_BadRequests(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	tests := []struct {
		name   string
		body   string
		code   string
		param  string
		inText string
	}{
		{"不是 JSON", `{model: m}`, "invalid_json", "", "不是合法的 JSON"},
		{"缺 model", `{"input":"你好"}`, "", "model", "必须提供 model"},
		{"缺 input", `{"model":"tts"}`, "", "input", "必须提供 input"},
		{"input 是空字符串", `{"model":"tts","input":""}`, "", "input", "必须提供 input"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := postJSON(t, h, speechPath, tt.body, nil)

			var got chatError
			decodeJSON(t, rec, &got)
			if rec.Code != http.StatusBadRequest || got.Error.Type != "invalid_request_error" || !strings.Contains(got.Error.Message, tt.inText) {
				t.Errorf("状态码 = %d，期望 400 的 JSON 错误；响应: %s", rec.Code, rec.Body)
			}
			if (got.Error.Param == nil) != (tt.param == "") || (tt.param != "" && *got.Error.Param != tt.param) {
				t.Errorf("param 不符合预期: %s", rec.Body)
			}
			if tt.code == "" && got.Error.Code != nil {
				t.Errorf("没有代码时 code 应为 null: %s", rec.Body)
			}
		})
	}
	if f.request() != nil {
		t.Errorf("有问题的请求不应发给上游，实际上游收到: %v", f.request())
	}

	// 语音合成不看 stream：写了也原样带给上游（它自己的写法是 stream_format），由上游决定认不认
	if rec := postJSON(t, h, speechPath, `{"model":"tts","input":"你好","stream":true}`, nil); rec.Code != http.StatusOK {
		t.Errorf("stream 不是这个接口的参数，不应因此报错，实际 %d %s", rec.Code, rec.Body)
	} else if f.request()["stream"] != true {
		t.Errorf("stream 应原样带给上游，实际上游收到 %v", f.request())
	}
}

func TestSpeech_TooLarge(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	rec := postJSON(t, h, speechPath, `{"model":"tts","input":"`+strings.Repeat("a", 33<<20)+`"}`, nil)

	var got chatError
	decodeJSON(t, rec, &got)
	if rec.Code != http.StatusRequestEntityTooLarge || got.Error.Code == nil || *got.Error.Code != "request_too_large" {
		t.Errorf("状态码 = %d，期望 413 request_too_large；响应: %.120s", rec.Code, rec.Body)
	}
}

// ---- 转写、翻译 ----

// 上传原样带到上游：只换模型名那一项，各项的先后、文件名、文件的内容、别的字段都不变。
func TestTranscription_ForwardsUpload(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	body, contentType := buildUpload(t,
		uploadItem{name: "file", filename: "clip.wav", data: clip},
		uploadItem{name: "model", data: []byte("whisper")},
		uploadItem{name: "language", data: []byte("zh")},
		uploadItem{name: "response_format", data: []byte("verbose_json")},
		uploadItem{name: "temperature", data: []byte("0.2")},
		uploadItem{name: "some_future_field", data: []byte("<>&\"")},
	)

	rec := postUpload(t, h, transcriptionsPath, body, contentType)

	if rec.Code != http.StatusOK || rec.Body.String() != transcriptJSON {
		t.Fatalf("状态码 = %d，应答应原样交回；响应: %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
	for header, want := range map[string]string{upstreamHeader: "fake", modelHeader: "whisper", transformHeader: ""} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q，期望 %q", header, got, want)
		}
	}
	uploads := f.allUploads()
	if len(uploads) != 1 {
		t.Fatalf("上游应收到 1 个上传，实际 %d 个", len(uploads))
	}
	got := uploads[0]
	if got.path != transcriptionsPath || !strings.HasPrefix(got.contentType, "multipart/form-data; boundary=") {
		t.Errorf("上游收到的请求应符合预期，实际 %s %q", got.path, got.contentType)
	}
	// 调用方的分隔线和转发的不是同一个：转发的请求体是重新拼的
	if got.contentType == contentType {
		t.Errorf("转发时应换一个新的分隔线，实际和调用方的一样: %s", got.contentType)
	}
	want := []uploadPart{
		{name: "file", filename: "clip.wav", data: clip},
		{name: "model", data: []byte("whisper")},
		{name: "language", data: []byte("zh")},
		{name: "response_format", data: []byte("verbose_json")},
		{name: "temperature", data: []byte("0.2")},
		{name: "some_future_field", data: []byte("<>&\"")},
	}
	if len(got.parts) != len(want) {
		t.Fatalf("上游收到的上传有 %d 项，期望 %d 项: %+v", len(got.parts), len(want), got.parts)
	}
	for i := range want {
		if got.parts[i].name != want[i].name || got.parts[i].filename != want[i].filename || !bytes.Equal(got.parts[i].data, want[i].data) {
			t.Errorf("第 %d 项 = %q %q %q，期望 %q %q %q", i+1, got.parts[i].name, got.parts[i].filename, got.parts[i].data, want[i].name, want[i].filename, want[i].data)
		}
	}
	// 文件那一项的请求头照抄
	if got.parts[0].contentType != "application/octet-stream" {
		t.Errorf("文件那一项的 Content-Type = %q", got.parts[0].contentType)
	}
}

// 转写的应答有好几种格式：文字的几种原样交回（末尾的换行也留着），类型照上游的写。
func TestTranscription_ReplyFormats(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	for _, format := range []string{"text", "srt", "vtt", "json", "verbose_json"} {
		body, contentType := buildUpload(t, uploadItem{name: "model", data: []byte("whisper")}, uploadItem{name: "file", filename: "a.wav", data: clip},
			uploadItem{name: "response_format", data: []byte(format)})

		rec := postUpload(t, h, transcriptionsPath, body, contentType)

		wantBody, wantType := transcriptText, "text/plain; charset=utf-8"
		if format == "json" || format == "verbose_json" {
			wantBody, wantType = transcriptJSON, "application/json; charset=utf-8"
		}
		if rec.Code != http.StatusOK || rec.Body.String() != wantBody || rec.Header().Get("Content-Type") != wantType {
			t.Errorf("response_format 为 %s：实际 %d %s %q，期望 200 %s %q", format, rec.Code, rec.Header().Get("Content-Type"), rec.Body, wantType, wantBody)
		}
		if rec.Flushed {
			t.Errorf("response_format 为 %s：非流式的应答不应一段一段地交", format)
		}
	}
}

func TestTranscription_Stream(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	send := func(stream string) *httptest.ResponseRecorder {
		body, contentType := buildUpload(t, uploadItem{name: "file", filename: "a.wav", data: clip},
			uploadItem{name: "model", data: []byte("whisper")}, uploadItem{name: "stream", data: []byte(stream)})
		return postUpload(t, h, transcriptionsPath, body, contentType)
	}

	rec := send("true")

	if rec.Code != http.StatusOK || !rec.Flushed {
		t.Fatalf("状态码 = %d，已刷新 = %v；响应: %q", rec.Code, rec.Flushed, rec.Body)
	}
	for header, want := range map[string]string{"Content-Type": "text/event-stream; charset=utf-8", "Cache-Control": "no-cache", "X-Accel-Buffering": "no", upstreamHeader: "fake"} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q，期望 %q", header, got, want)
		}
	}
	if rec.Body.String() != strings.Join(transcriptLines, "\n")+"\n" {
		t.Errorf("流应原样交回:\n实际 %q\n期望 %q", rec.Body.String(), strings.Join(transcriptLines, "\n")+"\n")
	}
	if got := f.allUploads()[0].field("stream"); got != "true" {
		t.Errorf("上游收到的 stream = %q，期望 true", got)
	}

	// 每个事件前面带 event: 行的写法（OpenAI 的）也原样交回
	body, contentType := buildUpload(t, uploadItem{name: "file", filename: "a.wav", data: clip},
		uploadItem{name: "model", data: []byte("named")}, uploadItem{name: "stream", data: []byte("true")})
	rec = postUpload(t, h, transcriptionsPath, body, contentType)
	if events := events(rec); strings.Join(events, " ") != "transcript.text.delta transcript.text.done" {
		t.Errorf("带 event: 行的写法应原样交回，实际事件 %v；响应: %q", events, rec.Body)
	}

	// stream 按表单的写法认：1 也算
	if rec := send("1"); rec.Code != http.StatusOK || !rec.Flushed {
		t.Errorf("stream 写成 1 时也应流式应答，实际 %d", rec.Code)
	}
}

// 经路由时上传里的模型名换成上游那边的；转写的应答里没有模型名，原样交回。
func TestTranscription_RouteAlias(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	added := postJSON(t, h, routesPath, `{"name":"asr","targets":[{"upstream":"fake","model":"real-whisper","weight":1}]}`, nil)
	if added.Code != http.StatusOK {
		t.Fatalf("添加路由: %d %s", added.Code, added.Body)
	}
	body, contentType := buildUpload(t, uploadItem{name: "file", filename: "a.wav", data: clip}, uploadItem{name: "model", data: []byte("asr")})

	rec := postUpload(t, h, transcriptionsPath, body, contentType)

	if rec.Code != http.StatusOK || rec.Body.String() != transcriptJSON {
		t.Errorf("应答应原样交回，实际 %d %s", rec.Code, rec.Body)
	}
	uploads := f.allUploads()
	if len(uploads) != 1 || uploads[0].field("model") != "real-whisper" || !bytes.Equal(uploads[0].file(), clip) {
		t.Errorf("上游收到的上传不符合预期: %+v", uploads)
	}
	if got := rec.Header().Get(modelHeader); got != "real-whisper" {
		t.Errorf("%s = %q，期望 real-whisper（上游那边的名字）", modelHeader, got)
	}
}

func TestTranscription_UpstreamErrors(t *testing.T) {
	f := newFakeOllama(t)
	s := newProxyServer(t, f)
	h := s.Handler()
	tests := []struct {
		name   string
		model  string
		status int
		code   string
		inText string
	}{
		{"模型不存在", "missing", http.StatusNotFound, "model_not_found", `model "missing" not found`},
		{"模型不支持音频输入", "no-audio", http.StatusBadRequest, "", "does not support audio input"},
		{"应答是一个网页", "html", http.StatusBadGateway, "upstream_bad_response", "是一个网页"},
		{"状态码 200、应答却是一条错误", "error-object", http.StatusBadGateway, "upstream_error", "模型加载失败"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, contentType := buildUpload(t, uploadItem{name: "file", filename: "a.wav", data: clip}, uploadItem{name: "model", data: []byte(tt.model)})
			rec := postUpload(t, h, transcriptionsPath, body, contentType)

			var got chatError
			decodeJSON(t, rec, &got)
			if rec.Code != tt.status || !strings.Contains(got.Error.Message, tt.inText) {
				t.Errorf("状态码 = %d，期望 %d；响应: %s", rec.Code, tt.status, rec.Body)
			}
			if (got.Error.Code == nil) != (tt.code == "") || (tt.code != "" && *got.Error.Code != tt.code) {
				t.Errorf("code 不符合预期: %s", rec.Body)
			}
		})
	}

	f.Close()
	body, contentType := buildUpload(t, uploadItem{name: "file", filename: "a.wav", data: clip}, uploadItem{name: "model", data: []byte("whisper")})
	rec := postUpload(t, s.Handler(), transcriptionsPath, body, contentType)
	if got := decodeChatError(t, rec); rec.Code != http.StatusBadGateway || !strings.Contains(got.Error.Message, "连不上上游") {
		t.Errorf("连不上上游：状态码 = %d，期望 502；响应: %s", rec.Code, rec.Body)
	}
}

// 流式请求里上游出错的几种情况，和 Responses、Anthropic 格式的对话是同一套规矩。
func TestTranscription_StreamErrors(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()
	said := strings.Join(transcriptLines[:3], "\n") + "\n"
	send := func(model string) *httptest.ResponseRecorder {
		body, contentType := buildUpload(t, uploadItem{name: "file", filename: "a.wav", data: clip},
			uploadItem{name: "model", data: []byte(model)}, uploadItem{name: "stream", data: []byte("true")})
		return postUpload(t, h, transcriptionsPath, body, contentType)
	}

	// 开工之前就出错的：带正常状态码的 JSON 错误，流没有开始
	for _, tt := range []struct {
		model  string
		status int
		code   string
	}{
		{"missing", http.StatusNotFound, "model_not_found"},
		{"html", http.StatusBadGateway, "upstream_bad_response"},
		{"error-first", http.StatusBadGateway, "upstream_error"},
	} {
		rec := send(tt.model)

		var got chatError
		decodeJSON(t, rec, &got)
		if rec.Code != tt.status || got.Error.Code == nil || *got.Error.Code != tt.code {
			t.Errorf("%s：状态码 = %d，期望 %d %s；响应: %s", tt.model, rec.Code, tt.status, tt.code, rec.Body)
		}
		if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/event-stream") || rec.Flushed {
			t.Errorf("%s：流不应开始: Content-Type=%q flushed=%v", tt.model, rec.Header().Get("Content-Type"), rec.Flushed)
		}
	}
	if rec := send("error-first"); !strings.Contains(rec.Body.String(), "模型加载失败") {
		t.Errorf("说明里应带上上游的原话，实际: %s", rec.Body)
	}

	// 输出过一段之后是一条错误：流里写一条错误，上游报错的那一条不交出去
	rec := send("error-mid")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), said) {
		t.Fatalf("状态码 = %d，响应: %q", rec.Code, rec.Body)
	}
	if strings.Count(rec.Body.String(), "data: ") != 3 || !strings.Contains(lastData(t, rec), `"error":{`) ||
		!strings.Contains(lastData(t, rec), "context canceled") || strings.Contains(rec.Body.String(), "transcript.text.done") {
		t.Errorf("最后应是一条带上游说明的错误，上游报错的那一条不交出去，也没有收尾，实际: %q", rec.Body)
	}

	// 输出过内容之后、没有收尾就断了
	rec = send("broken-stream")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), said) {
		t.Fatalf("状态码 = %d，响应: %q", rec.Code, rec.Body)
	}
	if last := lastData(t, rec); !strings.Contains(last, `"error":{`) || !strings.Contains(last, "transcript.text.done") {
		t.Errorf("最后应是一条说明流断了的错误，实际: %s", last)
	}

	// 输出过内容之后、连接突然断开
	rec = send("cut-stream")
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Body.String(), said) {
		t.Fatalf("状态码 = %d，响应: %q", rec.Code, rec.Body)
	}
	if last := lastData(t, rec); !strings.Contains(last, "EOF") {
		t.Errorf("最后应是一条说明连接断开的错误，实际: %s", last)
	}
}

func TestTranscription_BadRequests(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	file := uploadItem{name: "file", filename: "a.wav", data: clip}
	model := uploadItem{name: "model", data: []byte("whisper")}
	tests := []struct {
		name   string
		items  []uploadItem
		param  string
		inText string
	}{
		{"缺 model", []uploadItem{file}, "model", "必须提供 model"},
		{"model 是空的", []uploadItem{{name: "model"}, file}, "model", "必须提供 model"},
		{"model 是一个文件", []uploadItem{file, {name: "model", filename: "m.txt", data: []byte("whisper")}}, "model", "必须提供 model"},
		{"缺 file", []uploadItem{model}, "file", "必须提供 file"},
		{"stream 的类型不对", []uploadItem{model, file, {name: "stream", data: []byte("yes")}}, "stream", "参数 stream 的类型不对"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, contentType := buildUpload(t, tt.items...)

			rec := postUpload(t, h, transcriptionsPath, body, contentType)

			var got chatError
			decodeJSON(t, rec, &got)
			if rec.Code != http.StatusBadRequest || got.Error.Type != "invalid_request_error" || !strings.Contains(got.Error.Message, tt.inText) ||
				(got.Error.Param == nil) != (tt.param == "") || (tt.param != "" && *got.Error.Param != tt.param) {
				t.Errorf("状态码 = %d，期望 400 的 JSON 错误；响应: %s", rec.Code, rec.Body)
			}
		})
	}
	// 不是 multipart/form-data 的请求体
	for name, contentType := range map[string]string{"按 JSON 发": "application/json", "没给分隔线": "multipart/form-data"} {
		rec := postUpload(t, h, transcriptionsPath, []byte(`{"model":"whisper"}`), contentType)
		var got chatError
		decodeJSON(t, rec, &got)
		if rec.Code != http.StatusBadRequest || !strings.Contains(got.Error.Message, "必须是 multipart/form-data") {
			t.Errorf("%s：状态码 = %d；响应: %s", name, rec.Code, rec.Body)
		}
	}
	if len(f.allUploads()) != 0 {
		t.Errorf("有问题的请求不应发给上游，实际上游收到 %d 个上传", len(f.allUploads()))
	}
}

// 请求体的上限是 32 MB：16 MB 的文件通过，33 MB 被拒。
func TestTranscription_TooLarge(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()

	body, contentType := buildUpload(t, uploadItem{name: "model", data: []byte("whisper")}, uploadItem{name: "file", filename: "big.wav", data: bytes.Repeat([]byte("a"), 16<<20)})
	if rec := postUpload(t, h, transcriptionsPath, body, contentType); rec.Code != http.StatusOK {
		t.Errorf("16 MB 的文件应通过，实际 %d；响应: %.120s", rec.Code, rec.Body)
	} else if got := f.allUploads()[0].file(); len(got) != 16<<20 {
		t.Errorf("上游收到的文件应是 %d 个字节，实际 %d 个", 16<<20, len(got))
	}

	body, contentType = buildUpload(t, uploadItem{name: "model", data: []byte("whisper")}, uploadItem{name: "file", filename: "big.wav", data: bytes.Repeat([]byte("a"), 33<<20)})
	rec := postUpload(t, h, transcriptionsPath, body, contentType)
	if got := decodeChatError(t, rec); rec.Code != http.StatusRequestEntityTooLarge || got.Error.Code == nil || *got.Error.Code != "request_too_large" {
		t.Errorf("状态码 = %d，期望 413 request_too_large；响应: %.120s", rec.Code, rec.Body)
	}
}

// 翻译走的是上游的翻译接口，其余的和转写一样。
func TestTranslation(t *testing.T) {
	f := newFakeOllama(t)
	h := newProxyServer(t, f).Handler()
	body, contentType := buildUpload(t, uploadItem{name: "file", filename: "a.wav", data: clip},
		uploadItem{name: "model", data: []byte("whisper")}, uploadItem{name: "to_language", data: []byte("en")})

	rec := postUpload(t, h, translationsPath, body, contentType)

	if rec.Code != http.StatusOK || rec.Body.String() != transcriptJSON {
		t.Errorf("应答应原样交回，实际 %d %s", rec.Code, rec.Body)
	}
	uploads := f.allUploads()
	if len(uploads) != 1 || uploads[0].path != translationsPath || uploads[0].field("to_language") != "en" {
		t.Errorf("上游应在它的翻译接口上收到上传，实际 %+v", uploads)
	}
}

func TestTranscription_NoUpstream(t *testing.T) {
	s := New(Options{Config: config.Default(), Logger: newDiscardLogger(), Web: testWeb})
	body, contentType := buildUpload(t, uploadItem{name: "model", data: []byte("whisper")}, uploadItem{name: "file", filename: "a.wav", data: clip})

	rec := postUpload(t, s.Handler(), transcriptionsPath, body, contentType)

	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"code":"no_upstream"`) {
		t.Errorf("没有上游时应返回 503 no_upstream，实际 %d %s", rec.Code, rec.Body)
	}
}

// 这三个接口都只登记了 POST：其余方法落到 /v1/ 的兜底，是 OpenAI 格式的 404。
func TestAudio_WrongMethod(t *testing.T) {
	h := newProxyServer(t, newFakeOllama(t)).Handler()

	for _, path := range []string{speechPath, transcriptionsPath, translationsPath} {
		rec := send(t, h, http.MethodGet, path, "", nil)
		var got chatError
		decodeJSON(t, rec, &got)
		if rec.Code != http.StatusNotFound || !strings.Contains(got.Error.Message, "接口不存在: GET "+path) {
			t.Errorf("GET %s：状态码 = %d，期望 404；响应: %s", path, rec.Code, rec.Body)
		}
	}
}

// 音频的三个接口和别的数据面接口一样要带调用密钥。
func TestAudio_RequiresAPIKey(t *testing.T) {
	key, cfg := newTestKey(t, "laptop")
	h := newKeyedServer(t, newFakeOllama(t), nil, cfg).Handler()
	body, contentType := buildUpload(t, uploadItem{name: "model", data: []byte("whisper")}, uploadItem{name: "file", filename: "a.wav", data: clip})
	const speech = `{"model":"tts","input":"你好"}`
	bearer := map[string]string{"Authorization": "Bearer " + key}

	wantUnauthorized(t, send(t, h, http.MethodPost, speechPath, speech, map[string]string{"Content-Type": "application/json"}), "", "没有提供调用密钥")
	wantUnauthorized(t, postUpload(t, h, transcriptionsPath, body, contentType), "", "没有提供调用密钥")
	if rec := send(t, h, http.MethodPost, speechPath, speech, bearer); rec.Code != http.StatusOK {
		t.Errorf("带着密钥时应能调语音合成，实际 %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequest(http.MethodPost, transcriptionsPath, bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("带着密钥时应能调转写，实际 %d %s", rec.Code, rec.Body)
	}
}

// decodeChatError 解析一个 OpenAI 写法的错误体。
func decodeChatError(t *testing.T, rec *httptest.ResponseRecorder) chatError {
	t.Helper()
	var got chatError
	decodeJSON(t, rec, &got)
	return got
}
