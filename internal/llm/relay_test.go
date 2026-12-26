package llm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRelayRequest_Forward(t *testing.T) {
	t.Run("JSON 的请求", func(t *testing.T) {
		req := &RelayRequest{Fields: map[string]json.RawMessage{
			"input": json.RawMessage(`["你好"]`), "dimensions": json.RawMessage(`256`), "some_future_param": json.RawMessage(`true`),
		}}

		got, contentType := req.Forward("embed:1b")

		// 只换 model，其余的原样带上；字段按名字排了先后
		want := `{"dimensions":256,"input":["你好"],"model":"embed:1b","some_future_param":true}`
		if string(got) != want || contentType != "application/json" {
			t.Errorf("不符合预期:\n实际 %s（%s）\n期望 %s（application/json）", got, contentType, want)
		}
	})

	t.Run("流式与否以中间格式为准", func(t *testing.T) {
		// 不是从请求里解出来的请求（比如原样转发的请求里 stream 被网关改过）也要带上 stream
		req := &RelayRequest{Model: "m", Stream: true, Fields: map[string]json.RawMessage{"prompt": json.RawMessage(`"你好"`)}}

		got, _ := req.Forward("real")

		if want := `{"model":"real","prompt":"你好","stream":true}`; string(got) != want {
			t.Errorf("不符合预期:\n实际 %s\n期望 %s", got, want)
		}
	})

	t.Run("上传的请求", func(t *testing.T) {
		body, contentType := buildForm(t,
			formPart{name: "file", filename: "clip.wav", data: clip},
			formPart{name: "model", data: []byte("whisper")},
			formPart{name: "language", data: []byte("zh")},
		)
		req := &RelayRequest{Model: "whisper", Upload: &Upload{boundary: boundaryOf(t, contentType), body: body}}

		got, gotType := req.Forward("real-model")

		want := []formPart{
			{name: "file", filename: "clip.wav", data: clip},
			{name: "model", data: []byte("real-model")},
			{name: "language", data: []byte("zh")},
		}
		if parts := readForm(t, got, gotType); len(parts) != len(want) || parts[1].data == nil || string(parts[1].data) != "real-model" ||
			!strings.HasPrefix(gotType, "multipart/form-data; boundary=") {
			t.Errorf("不符合预期: %+v（%s）", parts, gotType)
		}
	})
}

func TestEndpointStreams(t *testing.T) {
	for endpoint, want := range map[Endpoint]bool{
		EndpointEmbeddings: false, EndpointCompletions: true, EndpointResponses: true, EndpointMessages: true,
		EndpointRerank: false, EndpointSpeech: false, EndpointTranscription: true, EndpointTranslation: true,
		EndpointOllamaChat: true, EndpointOllamaGenerate: true, EndpointOllamaEmbed: false, EndpointOllamaShow: false,
	} {
		if got := endpoint.Streams(); got != want {
			t.Errorf("%s.Streams() = %v，期望 %v", endpoint, got, want)
		}
	}
}
