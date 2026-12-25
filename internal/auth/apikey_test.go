package auth

import (
	"reflect"
	"strings"
	"testing"
)

// newKey 生成一个密钥，返回明文和对应的配置项。
func newKey(t *testing.T, name string) (string, APIKey) {
	t.Helper()
	key, cfg, err := NewAPIKey(name)
	if err != nil {
		t.Fatalf("NewAPIKey() 报错: %v", err)
	}
	return key, cfg
}

func TestNewAPIKey(t *testing.T) {
	key, cfg, err := NewAPIKey(" 我的笔记本 ")

	if err != nil {
		t.Fatalf("NewAPIKey() 报错: %v", err)
	}
	// sk- 加 48 个十六进制字符（192 位随机数）
	if len(key) != len(APIKeyPrefix)+48 || !strings.HasPrefix(key, APIKeyPrefix) {
		t.Errorf("密钥的格式不符合预期: %q", key)
	}
	if cfg.Name != "我的笔记本" || len(cfg.KeyHash) != 64 {
		t.Errorf("配置项不符合预期: %+v", cfg)
	}
	// 配置里只有哈希，不能从里面反推出密钥
	if strings.Contains(cfg.KeyHash, strings.TrimPrefix(key, APIKeyPrefix)) {
		t.Error("哈希里不应出现密钥本身")
	}

	another, _, _ := NewAPIKey("x")
	if another == key {
		t.Error("两次生成的密钥不应相同")
	}
}

func TestNewKeys(t *testing.T) {
	laptop, cfg1 := newKey(t, "laptop")
	ci, cfg2 := newKey(t, "ci")
	keys, err := NewKeys([]APIKey{cfg1, cfg2})
	if err != nil {
		t.Fatalf("NewKeys() 报错: %v", err)
	}
	if !keys.Enabled() || keys.Count() != 2 {
		t.Errorf("应启用了密钥校验、有 2 个密钥，实际 enabled=%v count=%d", keys.Enabled(), keys.Count())
	}

	for key, want := range map[string]string{laptop: "laptop", ci: "ci"} {
		if name, ok := keys.Identify(key); !ok || name != want {
			t.Errorf("密钥应识别为 %q，实际 %q, %v", want, name, ok)
		}
	}
}

func TestNewKeys_NoKeysMeansDisabled(t *testing.T) {
	keys, err := NewKeys(nil)
	if err != nil {
		t.Fatalf("没有密钥是合法配置，不应报错: %v", err)
	}
	if keys.Enabled() {
		t.Error("没有密钥时不启用密钥校验")
	}
	if _, ok := keys.Identify("sk-anything"); ok {
		t.Error("没有启用校验时不应认下任何密钥")
	}
}

// nil 的 *Keys 表示没有配置，调用它的方法不应出问题。
func TestKeys_NilIsDisabled(t *testing.T) {
	var keys *Keys
	if keys.Enabled() || keys.Count() != 0 {
		t.Error("nil 应视为没有启用")
	}
	if _, ok := keys.Identify("sk-anything"); ok {
		t.Error("nil 不应认下任何密钥")
	}
}

func TestNewKeys_RejectsBadConfig(t *testing.T) {
	_, good := newKey(t, "laptop")
	tests := []struct {
		name string
		keys []APIKey
		want string
	}{
		{"名称为空", []APIKey{{KeyHash: good.KeyHash}}, "名称不能为空"},
		{"名称只有空格", []APIKey{{Name: "   ", KeyHash: good.KeyHash}}, "名称不能为空"},
		{"名称过长", []APIKey{{Name: strings.Repeat("长", MaxKeyName+1), KeyHash: good.KeyHash}}, "不能超过"},
		{"哈希为空", []APIKey{{Name: "laptop"}}, `第 1 个密钥（name "laptop"）: keyHash 不是合法的 SHA-256 哈希`},
		{"哈希写成了明文密钥", []APIKey{{Name: "laptop", KeyHash: "sk-0123456789abcdef"}}, "keyHash 不是合法的 SHA-256 哈希"},
		{"哈希长度不对", []APIKey{{Name: "laptop", KeyHash: good.KeyHash[:60]}}, "keyHash 不是合法的 SHA-256 哈希"},
		{"哈希不是十六进制", []APIKey{{Name: "laptop", KeyHash: strings.Repeat("z", 64)}}, "keyHash 不是合法的 SHA-256 哈希"},
		{"名称重复", []APIKey{good, {Name: " laptop ", KeyHash: good.KeyHash}}, `name "laptop" 重复`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewKeys(tt.keys)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("错误应包含 %q，实际: %v", tt.want, err)
			}
		})
	}
}

func TestNewKeys_ErrorPointsToTheBadEntry(t *testing.T) {
	_, good := newKey(t, "laptop")
	_, err := NewKeys([]APIKey{good, {Name: "ci", KeyHash: "oops"}})
	if err == nil || !strings.Contains(err.Error(), "第 2 个") || !strings.Contains(err.Error(), `"ci"`) {
		t.Fatalf("错误应指出第几个、哪个密钥有问题，实际: %v", err)
	}
}

func TestNewKeys_AcceptsUppercaseHashAndSurroundingSpace(t *testing.T) {
	key, cfg := newKey(t, "laptop")
	cfg.KeyHash = "  " + strings.ToUpper(cfg.KeyHash) + " "

	keys, err := NewKeys([]APIKey{cfg})
	if err != nil {
		t.Fatalf("NewKeys() 报错: %v", err)
	}
	if name, ok := keys.Identify(key); !ok || name != "laptop" {
		t.Errorf("应能识别密钥，实际 %q, %v", name, ok)
	}
}

func TestKeys_IdentifyRejectsWrongKeys(t *testing.T) {
	key, cfg := newKey(t, "laptop")
	keys, _ := NewKeys([]APIKey{cfg})
	wrong := key[:len(key)-1] + "0"
	if wrong == key {
		wrong = key[:len(key)-1] + "1"
	}

	tests := map[string]string{
		"空密钥":       "",
		"差一个字符":     wrong,
		"多了个空格":     key + " ",
		"大小写不同":     strings.ToUpper(key),
		"只有前缀":      APIKeyPrefix,
		"没有前缀":      strings.TrimPrefix(key, APIKeyPrefix),
		"别的工具的密钥格式": "sk-proj-abcdefghijklmnopqrstuvwxyz0123456789abcdefghijklmnopqrstuvwxyz0123456789",
	}
	for name, candidate := range tests {
		t.Run(name, func(t *testing.T) {
			if got, ok := keys.Identify(candidate); ok {
				t.Errorf("不应认下这个密钥，实际认成了 %q", got)
			}
		})
	}
}

func TestNewKeys_DoesNotKeepPlaintext(t *testing.T) {
	key, cfg := newKey(t, "laptop")
	cfg.KeyHash = strings.ToUpper(cfg.KeyHash) // 故意换个写法，确认保存的是解析后的字节而不是原字符串

	keys, _ := NewKeys([]APIKey{cfg})

	// 内部只留名称和哈希的字节，任何地方都不应出现明文密钥
	for _, entry := range keys.entries {
		if reflect.DeepEqual(entry.hash, []byte(key)) || strings.Contains(entry.name, key) {
			t.Error("内部状态里不应出现明文密钥")
		}
	}
}
