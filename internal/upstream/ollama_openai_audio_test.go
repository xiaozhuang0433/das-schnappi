package upstream

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/openai"
)

// ---- 音频：语音合成、转写、翻译 ----

// wavBytes 是一段 WAV 文件的开头（二进制的内容，不是文字）。够长，分几次写才看得出是读到多少交多少。
var wavBytes = bytes.Repeat([]byte("RIFF\x00\x01WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00@\x1f\x00\x00\x02\x00\x10\x00data"), 3000)

// speechReq 解析一个语音合成的请求。出错时让测试停下来。
func speechReq(t *testing.T, body string) *llm.RelayRequest {
	t.Helper()
	req, err := openai.DecodeRelayRequest([]byte(body), llm.EndpointSpeech)
	if err != nil {
		t.Fatalf("DecodeRelayRequest() 报错: %v", err)
	}
	return req
}

// uploadForm 是一份转写（或者翻译）的请求：上传的表单和它的 Content-Type。
type uploadForm struct {
	body        []byte
	contentType string
}

// newUpload 拼一份上传的请求：一个音频文件 clip.wav，加上几个表单字段（名字和值成对给出）。
func newUpload(t *testing.T, fields ...string) uploadForm {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	// 文件排在前面、model 排在后面：字段的位置不要紧
	file, _ := w.CreateFormFile("file", "clip.wav")
	if _, err := file.Write(wavBytes[:40000]); err != nil {
		t.Fatalf("写文件: %v", err)
	}
	for i := 0; i < len(fields); i += 2 {
		if err := w.WriteField(fields[i], fields[i+1]); err != nil {
			t.Fatalf("写表单字段: %v", err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatalf("结束表单: %v", err)
	}
	return uploadForm{body: body.Bytes(), contentType: w.FormDataContentType()}
}

// req 解析这份请求。endpoint 是转写还是翻译。
func (f uploadForm) req(t *testing.T, endpoint llm.Endpoint) *llm.RelayRequest {
	t.Helper()
	req, err := openai.DecodeTranscription(f.body, f.contentType, endpoint)
	if err != nil {
		t.Fatalf("DecodeTranscription() 报错: %v", err)
	}
	return req
}

// seenUpload 是假上游收到的一份上传：按先后的每一项（名字、是不是文件、内容），连同请求的 Content-Type。
type seenUpload struct {
	contentType string
	parts       []formPart
}

type formPart struct {
	name   string
	isFile bool
	data   []byte
}

// readUpload 读出上游收到的一份上传。
func readUpload(t *testing.T, r *http.Request) seenUpload {
	t.Helper()
	_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("请求的 Content-Type 不对: %q", r.Header.Get("Content-Type"))
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	var got seenUpload
	got.contentType = r.Header.Get("Content-Type")
	for {
		part, err := reader.NextRawPart()
		if errors.Is(err, io.EOF) {
			return got
		}
		if err != nil {
			t.Fatalf("读上传的内容: %v", err)
		}
		data, _ := io.ReadAll(part)
		got.parts = append(got.parts, formPart{name: part.FormName(), isFile: part.FileName() != "", data: data})
	}
}

// typedSink 返回一个既收内容、也收类型的口，以及读取它们的函数：交出去的全部内容、交了几次、
// 说明的类型，和「说明类型的时候已经交过几段」（应为 0：类型要在第一段内容之前说明）。
func typedSink() (sink Sink, out func() (string, int, string, int)) {
	var got bytes.Buffer
	count, typ, chunksWhenTyped := 0, "", -1
	sink = Sink{
		Chunk: func(chunk []byte) error {
			if typ == "" {
				// 还没说明类型就交了内容
				chunksWhenTyped = -2
			}
			count++
			got.Write(chunk)
			return nil
		},
		Type: func(contentType string) {
			if typ == "" {
				typ, chunksWhenTyped = contentType, count
			}
		},
	}
	return sink, func() (string, int, string, int) { return got.String(), count, typ, chunksWhenTyped }
}

// writeAudio 让假上游像语音合成那样应答：先回应答头，再把 content 分几段写出去，每写一段就交出去。
func writeAudio(w http.ResponseWriter, contentType string, content []byte) {
	w.Header().Set("Content-Type", contentType)
	step := 7000
	for start := 0; start < len(content); start += step {
		end := min(start+step, len(content))
		_, _ = w.Write(content[start:end])
		w.(http.Flusher).Flush()
	}
}

func TestOllamaProvider_Supports_Audio(t *testing.T) {
	p := &ollamaProvider{}
	for endpoint, want := range map[llm.Endpoint]bool{
		llm.EndpointSpeech: true, llm.EndpointTranscription: true, llm.EndpointTranslation: true,
	} {
		if got := p.Supports(endpoint); got != want {
			t.Errorf("Supports(%s) = %v，期望 %v", endpoint, got, want)
		}
	}
}

func TestOllamaProvider_Relay_Speech(t *testing.T) {
	t.Run("应答是音频：一段一段交出去，类型照上游的写", func(t *testing.T) {
		var gotPath, gotAccept, gotContentType string
		var gotBody []byte
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
			gotPath, gotAccept, gotContentType = r.URL.Path, r.Header.Get("Accept"), r.Header.Get("Content-Type")
			gotBody, _ = io.ReadAll(r.Body)
			writeAudio(w, "audio/wav", wavBytes)
		})
		req := speechReq(t, `{"model":"tts","input": "你好", "voice": "alloy", "response_format": "wav", "speed": 1, "some_future_param": {"x": 1}}`)
		req.Model = "real-tts"
		sink, result := typedSink()

		err := p.Relay(context.Background(), u, req, sink)

		if err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		if gotPath != "/v1/audio/speech" || gotAccept != "*/*" || gotContentType != "application/json" {
			t.Errorf("请求应发到 /v1/audio/speech（应答什么类型都要），实际 %s（Accept %s，Content-Type %s）", gotPath, gotAccept, gotContentType)
		}
		if want := `{"input":"你好","model":"real-tts","response_format":"wav","some_future_param":{"x": 1},"speed":1,"voice":"alloy"}`; string(gotBody) != want {
			t.Errorf("发给上游的请求体不符合预期:\n实际 %s\n期望 %s", gotBody, want)
		}
		out, count, typ, when := result()
		if out != string(wavBytes) || typ != "audio/wav" {
			t.Errorf("应答应原样交出、类型照上游的写，实际类型 %q、内容 %d 个字节（期望 %d 个）", typ, len(out), len(wavBytes))
		}
		// 分了几段交出去，不是攒到最后交一次
		if count < 2 || when != 0 {
			t.Errorf("应读到多少交多少（多段），并且在第一段之前说明类型；实际交了 %d 次，说明类型时已交 %d 次", count, when)
		}
	})

	t.Run("pcm 的类型也照上游的写", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			writeAudio(w, "audio/pcm", []byte{0, 1, 2, 255})
		})
		sink, result := typedSink()

		if err := p.Relay(context.Background(), u, speechReq(t, `{"model":"m","input":"hi","response_format":"pcm"}`), sink); err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		if out, _, typ, _ := result(); typ != "audio/pcm" || out != string([]byte{0, 1, 2, 255}) {
			t.Errorf("不符合预期: 类型 %q，内容 %q", typ, out)
		}
	})

	t.Run("上游没有写类型", func(t *testing.T) {
		// 直接给 relayReply 一个没有 Content-Type 的响应：Go 写应答时总会补上一个类型，经假的 HTTP 服务造不出这种应答
		resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader("audio-bytes"))}
		sink, result := typedSink()

		err := relayReply(context.Background(), resp, true, relayTargets[llm.EndpointSpeech], sink)

		if err != nil {
			t.Fatalf("relayReply() 报错: %v", err)
		}
		if out, _, typ, _ := result(); typ != "application/octet-stream" || out != "audio-bytes" {
			t.Errorf("上游没有写类型时应按二进制的内容算，实际类型 %q、内容 %q", typ, out)
		}
	})

	// 状态码不是 200：按上游出错处理，什么都不交出去
	for _, tt := range []struct {
		name   string
		status int
		body   string
		inText string
	}{
		{"模型不支持语音合成", http.StatusBadRequest, `{"error":{"message":"\"qwen3.5:9b\" does not support speech","type":"invalid_request_error","param":null,"code":null}}`, "does not support speech"},
		{"模型不存在", http.StatusNotFound, `{"error":{"message":"model \"no-such-model\" not found, try pulling it first","type":"api_error","param":null,"code":null}}`, "not found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			})
			sink, result := typedSink()

			err := p.Relay(context.Background(), u, speechReq(t, `{"model":"m","input":"hi"}`), sink)

			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || e.Status != tt.status || !strings.Contains(e.UpstreamMessage, tt.inText) {
				t.Errorf("不符合预期: %#v", err)
			}
			if out, count, _, _ := result(); out != "" || count != 0 {
				t.Errorf("出错的应答不应交出去，实际交了 %d 次: %q", count, out)
			}
		})
	}

	t.Run("状态码是 200、应答却是一条错误", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, `{"error":{"message":"speech model produced no audio","type":"api_error","param":null,"code":null}}`)
		})
		sink, result := typedSink()

		err := p.Relay(context.Background(), u, speechReq(t, `{"model":"m","input":"hi"}`), sink)

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || !strings.Contains(e.UpstreamMessage, "produced no audio") {
			t.Errorf("不符合预期: %#v", err)
		}
		if out, count, _, _ := result(); out != "" || count != 0 {
			t.Errorf("出错的应答不应交出去，实际交了 %d 次: %q", count, out)
		}
	})

	t.Run("音频写到一半连接断了", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(wavBytes[:5000])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		})
		sink, result := typedSink()

		err := p.Relay(context.Background(), u, speechReq(t, `{"model":"m","input":"hi"}`), sink)

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrBadResponse) {
			t.Errorf("读到一半断了应按应答格式不对处理，实际 %#v", err)
		}
		// 断之前读到的那一段已经交出去了，收不回来
		if out, count, typ, _ := result(); typ != "audio/wav" || out != string(wavBytes[:5000]) || count != 1 {
			t.Errorf("断之前交出去的应留在调用方那里，实际类型 %q、交了 %d 次、内容 %d 个字节", typ, count, len(out))
		}
	})

	t.Run("调用方断开了", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			writeAudio(w, "audio/wav", wavBytes)
		})
		gone := errors.New("调用方断开了")
		calls := 0
		sink := Sink{
			Chunk: func([]byte) error {
				calls++
				return gone
			},
			Type: func(string) {},
		}

		err := p.Relay(context.Background(), u, speechReq(t, `{"model":"m","input":"hi"}`), sink)

		// emit 的错误原样返回，之后不再读上游
		if !errors.Is(err, gone) || calls != 1 {
			t.Errorf("不符合预期: %v（交了 %d 次）", err, calls)
		}
	})

	t.Run("连不上上游", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(http.ResponseWriter, *http.Request) {})
		u.BaseURL = "http://127.0.0.1:1"
		sink, _ := typedSink()

		err := p.Relay(context.Background(), u, speechReq(t, `{"model":"m","input":"hi"}`), sink)

		if !errors.Is(err, ErrUnreachable) {
			t.Errorf("不符合预期: %#v", err)
		}
	})
}

func TestOllamaProvider_Relay_Transcription(t *testing.T) {
	const jsonReply = `{"text":"你好世界"}`
	fields := []string{"model", "whisper", "language", "zh", "response_format", "verbose_json", "temperature", "0.2", "some_future_field", "<>&\""}

	t.Run("非流式：上传原样带到，只换模型名", func(t *testing.T) {
		var got *seenUpload
		var gotPath, gotAccept string
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
			gotPath, gotAccept = r.URL.Path, r.Header.Get("Accept")
			s := readUpload(t, r)
			got = &s
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, jsonReply)
		})
		req := newUpload(t, fields...).req(t, llm.EndpointTranscription)
		req.Model = "real-whisper"
		sink, result := typedSink()

		err := p.Relay(context.Background(), u, req, sink)

		if err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		if gotPath != "/v1/audio/transcriptions" || gotAccept != "application/json" {
			t.Errorf("请求应发到 /v1/audio/transcriptions（要 JSON 的应答），实际 %s（Accept %s）", gotPath, gotAccept)
		}
		if !strings.HasPrefix(got.contentType, "multipart/form-data; boundary=") {
			t.Errorf("请求应是 multipart/form-data 的上传，实际 Content-Type %q", got.contentType)
		}
		// 各项的先后和内容都不变，只有 model 那一项换了
		want := []formPart{
			{name: "file", isFile: true, data: wavBytes[:40000]},
			{name: "model", data: []byte("real-whisper")}, {name: "language", data: []byte("zh")},
			{name: "response_format", data: []byte("verbose_json")}, {name: "temperature", data: []byte("0.2")},
			{name: "some_future_field", data: []byte("<>&\"")},
		}
		if got == nil || len(got.parts) != len(want) {
			t.Fatalf("上游收到的上传不符合预期: %+v", got)
		}
		for i := range want {
			if got.parts[i].name != want[i].name || got.parts[i].isFile != want[i].isFile || !bytes.Equal(got.parts[i].data, want[i].data) {
				t.Errorf("第 %d 项 = %+v，期望 %+v", i+1, got.parts[i], want[i])
			}
		}
		out, count, typ, when := result()
		if out != jsonReply || count != 1 || typ != "application/json; charset=utf-8" || when != 0 {
			t.Errorf("应答应原样交出一次、类型照上游的写，实际 %q（交了 %d 次，类型 %q，说明类型时已交 %d 次）", out, count, typ, when)
		}
	})

	// 应答的格式由调用方要的 response_format 决定：文字的几种格式也是原样交回，类型照上游的写
	for name, tt := range map[string]struct{ contentType, body string }{
		"text": {"text/plain; charset=utf-8", "你好世界\n"},
		"srt":  {"text/plain; charset=utf-8", "1\n00:00:00,000 --> 00:00:02,000\n你好世界\n"},
		"空的":   {"text/plain; charset=utf-8", ""},
	} {
		t.Run("非流式："+name, func(t *testing.T) {
			p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				_, _ = io.WriteString(w, tt.body)
			})
			sink, result := typedSink()

			if err := p.Relay(context.Background(), u, newUpload(t, "model", "m").req(t, llm.EndpointTranscription), sink); err != nil {
				t.Fatalf("Relay() 报错: %v", err)
			}
			if out, count, typ, _ := result(); out != tt.body || typ != tt.contentType || count != 1 {
				t.Errorf("应答应原样交出一次（末尾的换行也留着）、类型照上游的写，实际 %q（交了 %d 次，类型 %q）", out, count, typ)
			}
		})
	}

	t.Run("翻译发到 /v1/audio/translations", func(t *testing.T) {
		var gotPath string
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, jsonReply)
		})
		sink, _ := typedSink()

		if err := p.Relay(context.Background(), u, newUpload(t, "model", "m", "to_language", "en").req(t, llm.EndpointTranslation), sink); err != nil {
			t.Fatalf("Relay() 报错: %v", err)
		}
		if gotPath != "/v1/audio/translations" {
			t.Errorf("翻译请求应发到 /v1/audio/translations，实际 %s", gotPath)
		}
	})

	t.Run("非流式：状态码是 200、应答却是一条错误", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, `{"error":{"message":"audio file is empty","type":"invalid_request_error","param":"file","code":null}}`)
		})
		sink, result := typedSink()

		err := p.Relay(context.Background(), u, newUpload(t, "model", "m").req(t, llm.EndpointTranscription), sink)

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || !strings.Contains(e.UpstreamMessage, "audio file is empty") {
			t.Errorf("不符合预期: %#v", err)
		}
		if out, count, _, _ := result(); out != "" || count != 0 {
			t.Errorf("出错的应答不应交出去，实际交了 %d 次: %q", count, out)
		}
	})

	t.Run("模型不支持音频输入", func(t *testing.T) {
		p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, `{"error":{"message":"\"qwen3.5:9b\" does not support audio input","type":"invalid_request_error","param":null,"code":null}}`, http.StatusBadRequest)
		})
		sink, _ := typedSink()

		err := p.Relay(context.Background(), u, newUpload(t, "model", "m").req(t, llm.EndpointTranscription), sink)

		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, ErrUpstream) || e.Status != http.StatusBadRequest {
			t.Errorf("不符合预期: %#v", err)
		}
	})

	// 流式：一行一个 data: 的事件，以 transcript.text.done 收尾。Ollama 不带 event: 行，OpenAI 的写法带，两种都认
	plain := "data: {\"type\":\"transcript.text.delta\",\"delta\":\"你好\"}\n\n" +
		"data: {\"type\":\"transcript.text.delta\",\"delta\":\"世界\"}\n\n" +
		"data: {\"type\":\"transcript.text.done\",\"text\":\"你好世界\"}\n\n"
	named := "event: transcript.text.delta\ndata: {\"type\":\"transcript.text.delta\",\"delta\":\"你好\"}\n\n" +
		"event: transcript.text.done\ndata: {\"type\":\"transcript.text.done\",\"text\":\"你好\"}\n\n" +
		"data: [DONE]\n\n"
	for name, text := range map[string]string{"不带 event 行": plain, "带 event 行": named} {
		t.Run("流式："+name, func(t *testing.T) {
			var gotAccept string
			p, u := newFakeOpenAI(t, func(w http.ResponseWriter, r *http.Request) {
				gotAccept = r.Header.Get("Accept")
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, text)
			})
			sink, result := typedSink()

			if err := p.Relay(context.Background(), u, newUpload(t, "model", "m", "stream", "true").req(t, llm.EndpointTranscription), sink); err != nil {
				t.Fatalf("Relay() 报错: %v", err)
			}
			if gotAccept != "text/event-stream" {
				t.Errorf("流式请求的 Accept 应是 text/event-stream，实际 %s", gotAccept)
			}
			if out, _, typ, _ := result(); out != text || typ != "" {
				t.Errorf("流应原样交出、不另外说明类型，实际 %q（类型 %q）", out, typ)
			}
		})
	}

	said := plain[:strings.Index(plain, "data: {\"type\":\"transcript.text.done\"")]
	for _, tt := range []struct {
		name    string
		text    string
		emitted string
		kind    error // 期望的错误分类
		inText  string
	}{
		{"第一个事件就是错误", "data: {\"error\":{\"message\":\"模型加载失败\",\"type\":\"api_error\",\"param\":null,\"code\":null}}\n\n", "", ErrUpstream, "模型加载失败"},
		{"第一个事件是 error 事件", "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"server_error\",\"code\":\"server_error\",\"message\":\"boom\"}}\n\n", "", ErrUpstream, "boom"},
		{"输出过内容之后出错", said + "data: {\"error\":{\"message\":\"context canceled\",\"type\":\"api_error\"}}\n\n", said, ErrUpstream, "context canceled"},
		{"没有收尾就断了", said, said, ErrBadResponse, "transcript.text.done"},
		{"第一行是网页", "<!DOCTYPE html>\n<html>登录页</html>\n", "", ErrBadResponse, "没有按事件流应答"},
	} {
		t.Run("流式："+tt.name, func(t *testing.T) {
			p, u := newFakeOpenAI(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tt.text)
			})
			sink, result := typedSink()

			err := p.Relay(context.Background(), u, newUpload(t, "model", "m", "stream", "true").req(t, llm.EndpointTranscription), sink)

			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, tt.kind) || !strings.Contains(err.Error(), tt.inText) {
				t.Errorf("不符合预期: %#v", err)
			}
			if out, _, _, _ := result(); out != tt.emitted {
				t.Errorf("交出去的内容不符合预期:\n实际 %q\n期望 %q", out, tt.emitted)
			}
		})
	}
}
