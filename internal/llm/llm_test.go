package llm

import (
	"encoding/json"
	"reflect"
	"testing"
)

// Clone 之后的副本和原来那份互不影响：消息里的工具调用也是新的一份；Raw 和 Fields 不会被改写，照旧共用。
func TestClone(t *testing.T) {
	req := &ChatRequest{
		Model: "m",
		Messages: []Message{
			{Role: RoleAssistant, Raw: json.RawMessage(`{"role":"assistant","content":null,"tool_calls":[{"id":"call_a","type":"function","function":{"name":"get_weather","arguments":"{}"}}]}`),
				ToolCalls: []ToolCall{{ID: "call_a", Name: "get_weather", Arguments: "{}"}}},
			{Role: RoleTool, Content: "11 度", ToolCallID: "call_a", Name: "get_weather"},
		},
		Fields: map[string]json.RawMessage{"tools": json.RawMessage(`[{"type":"function"}]`)},
		Stream: true,
	}

	clone := req.Clone()

	if !reflect.DeepEqual(clone, req) {
		t.Fatalf("副本应和原来那份内容相同:\n实际 %+v\n期望 %+v", clone, req)
	}

	// 改副本：截掉消息、改工具调用，都不能动到原来那份
	clone.Messages[0].ToolCalls = clone.Messages[0].ToolCalls[:0]
	clone.Messages = clone.Messages[:1]
	clone.Stream = false
	if len(req.Messages) != 2 || len(req.Messages[0].ToolCalls) != 1 || !req.Stream {
		t.Errorf("改副本动到了原来那份: %+v", req)
	}
}

// Endpoint.Name 用在不支持这个接口的说明里；没有登记的接口原样写出。
func TestEndpointName(t *testing.T) {
	tests := map[Endpoint]string{
		EndpointEmbeddings:     "向量",
		EndpointCompletions:    "文本补全",
		EndpointResponses:      "Responses",
		EndpointMessages:       "Anthropic 格式的对话接口",
		EndpointRerank:         "重排接口",
		EndpointSpeech:         "语音合成接口",
		EndpointTranscription:  "语音转文字接口",
		EndpointTranslation:    "语音翻译接口",
		EndpointOllamaChat:     "Ollama 写法的对话接口",
		EndpointOllamaGenerate: "Ollama 写法的生成接口",
		EndpointOllamaEmbed:    "Ollama 写法的向量接口",
		EndpointOllamaShow:     "Ollama 写法的模型详情接口",
		Endpoint("nope"):       "nope",
		Endpoint(""):           "",
	}
	for endpoint, want := range tests {
		if got := endpoint.Name(); got != want {
			t.Errorf("%q 的叫法 = %q，期望 %q", endpoint, got, want)
		}
	}
}
