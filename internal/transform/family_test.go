package transform

import "testing"

// 每个家族给出的示例模型名都要能认出来，并且认成这个家族。
func TestFamily_Examples(t *testing.T) {
	tf := newTransformer(t, Config{})
	for _, f := range Families() {
		for _, example := range f.Examples {
			if got := tf.Family(example); got != f.ID {
				t.Errorf("Family(%q) = %q，期望 %q", example, got, f.ID)
			}
		}
	}
}

func TestFamily(t *testing.T) {
	tests := []struct {
		model string
		want  string
	}{
		// Ollama 的写法：名字里带标签
		{"qwen2.5:7b", "qwen"},
		{"qwen2.5:7b-instruct-q4_K_M", "qwen"},
		{"qwen:14b", "qwen"},
		{"qwen2.5-coder:7b", "qwen"},
		{"llama3.2:latest", "llama3"},
		{"llama3.1:8b-instruct-fp16", "llama3"},
		{"mistral-small:24b", "mistral"},
		{"deepseek-r1:14b", "deepseek"},
		{"yi:34b", "yi"},
		// Hugging Face 的写法：组织名在前
		{"Qwen/Qwen2.5-7B-Instruct", "qwen"},
		{"Qwen/Qwen3-8B", "qwen"},
		{"Qwen/Qwen2.5-VL-7B-Instruct", "qwen"},
		{"Qwen/QwQ-32B", "qwen"},
		{"meta-llama/Llama-3.1-8B-Instruct", "llama3"},
		{"unsloth/Llama-3.2-3B-Instruct", "llama3"},
		{"meta-llama/Llama-2-7b-chat-hf", "llama2"},
		{"google/gemma-2-9b-it", "gemma"},
		{"google/gemma-3-27b-it", "gemma"},
		{"mistralai/Mistral-7B-Instruct-v0.3", "mistral"},
		{"mistralai/Ministral-8B-Instruct-2410", "mistral"},
		{"mistralai/Mixtral-8x7B-Instruct-v0.1", "mixtral"},
		{"01-ai/Yi-1.5-9B-Chat", "yi"},
		{"openbmb/MiniCPM3-4B", "minicpm"},
		{"internlm/internlm2_5-7b-chat", "internlm"},
		{"THUDM/glm-4-9b-chat", "glm"},
		{"zai-org/GLM-4.5-Air", "glm"},
		{"microsoft/Phi-3.5-mini-instruct", "phi"},
		{"microsoft/phi-4", "phi"},
		// 量化版的仓库把原来的名字放在中间
		{"bartowski/Meta-Llama-3.1-8B-Instruct-GGUF", "llama3"},
		{"unsloth/Qwen3-8B-GGUF", "qwen"},
		{"hf.co/unsloth/Qwen2.5-7B-Instruct-GGUF:Q4_K_M", "qwen"},

		// 排在前面的家族优先：蒸馏版按它用的对话模板（DeepSeek 的）算
		{"deepseek-r1-distill-qwen-7b", "deepseek"},
		{"DeepSeek-R1-Distill-Llama-8B", "deepseek"},

		// 大小写、两头的空白不影响
		{"  QWEN2.5:7B ", "qwen"},
		{"Gemma3:4B", "gemma"},

		// 认不出的：不能硬套
		{"", ""},
		{"   ", ""},
		{"my-finetuned-model", ""},
		{"gpt-4o-mini", ""},
		{"claude-sonnet-4", ""},
		{"tinyllama:1.1b", ""},      // llama 前面紧挨着字母
		{"ollama", ""},              // 同上
		{"codegemma:7b", ""},        // gemma 前面紧挨着字母
		{"phi", ""},                 // 没有版本号
		{"phind-codellama:34b", ""}, // phi 后面紧挨着字母
		{"mystic:7b", ""},
		{"nemotron-mini:4b", ""},
	}
	tf := newTransformer(t, Config{})
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			if got := tf.Family(tt.model); got != tt.want {
				t.Errorf("Family(%q) = %q，期望 %q", tt.model, got, tt.want)
			}
		})
	}
}

// 配置里的模型名写法：* 匹配任意一段，不写 * 时是整个名称相等，不区分大小写。
func TestGlob(t *testing.T) {
	tests := []struct {
		pattern string
		name    string
		want    bool
	}{
		{"qwen*", "qwen2.5:7b", true},
		{"qwen*", "QWEN2.5", true},
		{"*", "anything", true},
		{"*", "", true},
		{"a*c*e", "abcde", true},
		{"a*c*e", "ace", true},
		{"a*c*e", "abc", false},
		{"*chat*", "acme-chat-v2", true},
		{"*chat", "acme-chat", true},
		{"*chat", "acme-chat-v2", false},
		{"acme-chat", "ACME-CHAT", true},
		{"acme-chat", "acme-chat-v2", false},
		{"", "", true},
		{"", "a", false},
		{"中文*", "中文模型", true},
		{"*文模*", "中文模型", true},
		{"**", "ab", true},
		{"a**b", "ab", true},
		// 回溯：* 后面的部分配不上时要退回去让 * 多吃一个字符
		{"*ab*ab*", "xabab", true},
		{"*aab", "aaab", true},
		{"*ba", "aab", false},
	}
	for _, tt := range tests {
		if got := glob(tt.pattern, tt.name); got != tt.want {
			t.Errorf("glob(%q, %q) = %v，期望 %v", tt.pattern, tt.name, got, tt.want)
		}
	}
}
