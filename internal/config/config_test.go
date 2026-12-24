package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// writeConfig 在临时目录里写一份配置文件，返回它的路径。
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写配置文件: %v", err)
	}
	return path
}

func TestLoad_NoFileUsesDefaults(t *testing.T) {
	cfg, fromFile, err := Load("")
	if err != nil {
		t.Fatalf("Load() 报错: %v", err)
	}
	if fromFile {
		t.Error("没有指定配置文件时 fromFile 应为 false")
	}
	if want := Default(); !reflect.DeepEqual(cfg, want) {
		t.Errorf("配置应为默认值，实际 %+v，期望 %+v", cfg, want)
	}
}

func TestLoad_MissingFileIsNotAnError(t *testing.T) {
	cfg, fromFile, err := Load(filepath.Join(t.TempDir(), "不存在.yaml"))
	if err != nil {
		t.Fatalf("配置文件不存在不应报错，实际: %v", err)
	}
	if fromFile {
		t.Error("配置文件不存在时 fromFile 应为 false")
	}
	if cfg.Server.Addr != ":8787" {
		t.Errorf("Addr 应为默认值 :8787，实际 %q", cfg.Server.Addr)
	}
}

func TestLoad_FileOverridesDefaults(t *testing.T) {
	path := writeConfig(t, "server:\n  addr: 127.0.0.1:9000\nlog:\n  level: debug\n")
	cfg, fromFile, err := Load(path)
	if err != nil {
		t.Fatalf("Load() 报错: %v", err)
	}
	if !fromFile {
		t.Error("读到配置文件时 fromFile 应为 true")
	}
	if cfg.Server.Addr != "127.0.0.1:9000" {
		t.Errorf("Addr = %q，期望 127.0.0.1:9000", cfg.Server.Addr)
	}
	if cfg.Log.Level != "debug" {
		t.Errorf("Log.Level = %q，期望 debug", cfg.Log.Level)
	}
	// 文件里没写的项保持默认值
	if cfg.Log.Format != FormatText {
		t.Errorf("Log.Format = %q，期望默认值 text", cfg.Log.Format)
	}
}

func TestLoad_EmptyFileKeepsDefaults(t *testing.T) {
	cfg, fromFile, err := Load(writeConfig(t, ""))
	if err != nil {
		t.Fatalf("空配置文件不应报错，实际: %v", err)
	}
	if !fromFile {
		t.Error("空文件也是存在的文件，fromFile 应为 true")
	}
	if !reflect.DeepEqual(cfg, Default()) {
		t.Errorf("空文件应得到默认配置，实际 %+v", cfg)
	}
}

func TestLoad_EnvOverridesFile(t *testing.T) {
	t.Setenv(EnvAddr, "127.0.0.1:7000")
	t.Setenv(EnvLogLevel, "warn")
	t.Setenv(EnvLogFormat, FormatJSON)
	path := writeConfig(t, "server:\n  addr: ':9000'\nlog:\n  level: error\n")
	cfg, _, err := Load(path)
	if err != nil {
		t.Fatalf("Load() 报错: %v", err)
	}
	if cfg.Server.Addr != "127.0.0.1:7000" {
		t.Errorf("环境变量应覆盖配置文件，Addr = %q", cfg.Server.Addr)
	}
	if cfg.Log.Level != "warn" || cfg.Log.Format != FormatJSON {
		t.Errorf("环境变量应覆盖配置文件，Log = %+v", cfg.Log)
	}
}

func TestLoad_EmptyEnvIsIgnored(t *testing.T) {
	t.Setenv(EnvAddr, "")
	cfg, _, err := Load("")
	if err != nil {
		t.Fatalf("Load() 报错: %v", err)
	}
	if cfg.Server.Addr != ":8787" {
		t.Errorf("空环境变量不应生效，Addr = %q", cfg.Server.Addr)
	}
}

func TestLoad_Upstreams(t *testing.T) {
	path := writeConfig(t, `
upstreams:
  - id: local
    name: 本机 Ollama
    type: ollama
    baseUrl: http://127.0.0.1:11434
  - id: remote
    type: ollama
    baseUrl: http://10.0.0.8:11434/
`)
	cfg, _, err := Load(path)
	if err != nil {
		t.Fatalf("Load() 报错: %v", err)
	}
	want := []upstream.Upstream{
		{ID: "local", Name: "本机 Ollama", Type: upstream.TypeOllama, BaseURL: "http://127.0.0.1:11434"},
		{ID: "remote", Type: upstream.TypeOllama, BaseURL: "http://10.0.0.8:11434/"},
	}
	if !reflect.DeepEqual(cfg.Upstreams, want) {
		t.Errorf("Upstreams = %+v，期望 %+v", cfg.Upstreams, want)
	}
}

func TestLoad_APIKeys(t *testing.T) {
	path := writeConfig(t, `
apiKeys:
  - name: 我的笔记本
    keyHash: 3f7a1c90e5b24d6a8c0f1e2d3b4a5968778695a4b3c2d1e0f9a8b7c6d5e4f3a2
`)
	cfg, _, err := Load(path)
	if err != nil {
		t.Fatalf("Load() 报错: %v", err)
	}
	want := []auth.APIKey{{Name: "我的笔记本", KeyHash: "3f7a1c90e5b24d6a8c0f1e2d3b4a5968778695a4b3c2d1e0f9a8b7c6d5e4f3a2"}}
	if !reflect.DeepEqual(cfg.APIKeys, want) {
		t.Errorf("APIKeys = %+v，期望 %+v", cfg.APIKeys, want)
	}
}

// 把密钥的明文直接写进配置是最容易犯的错：字段名对不上时要在启动时报出来，而不是悄悄忽略。
func TestLoad_RejectsUnknownAPIKeyField(t *testing.T) {
	_, _, err := Load(writeConfig(t, "apiKeys:\n  - name: laptop\n    key: sk-0123456789\n"))
	if err == nil || !strings.Contains(err.Error(), "field key not found") {
		t.Fatalf("密钥里写错的字段名应报错，实际: %v", err)
	}
}

func TestLoad_Transform(t *testing.T) {
	path := writeConfig(t, `
transform:
  families:
    qwen:
      - my-qwen-ft*
  rules:
    merge-same-role:
      models: [acme-chat*]
      except:
        - acme-chat-v1
    system-first:
      disabled: true
`)
	cfg, _, err := Load(path)
	if err != nil {
		t.Fatalf("Load() 报错: %v", err)
	}
	want := transform.Config{
		Families: map[string][]string{"qwen": {"my-qwen-ft*"}},
		Rules: map[string]transform.RuleConfig{
			"merge-same-role": {Models: []string{"acme-chat*"}, Except: []string{"acme-chat-v1"}},
			"system-first":    {Disabled: true},
		},
	}
	if !reflect.DeepEqual(cfg.Transform, want) {
		t.Errorf("Transform = %+v，期望 %+v", cfg.Transform, want)
	}
	// 不写这一段时是空的覆盖，转换器按内置规则工作
	if _, err := transform.New(Default().Transform); err != nil {
		t.Errorf("默认配置应能建立转换器，实际报错: %v", err)
	}
}

func TestLoad_RejectsUnknownTransformField(t *testing.T) {
	_, _, err := Load(writeConfig(t, "transform:\n  rules:\n    system-first:\n      enable: true\n"))
	if err == nil || !strings.Contains(err.Error(), "field enable not found") {
		t.Fatalf("规则里写错的字段名应报错，实际: %v", err)
	}
}

func TestLoad_RejectsUnknownUpstreamField(t *testing.T) {
	_, _, err := Load(writeConfig(t, "upstreams:\n  - id: local\n    type: ollama\n    base_url: http://127.0.0.1:11434\n"))
	if err == nil || !strings.Contains(err.Error(), "field base_url not found") {
		t.Fatalf("上游里写错的字段名应报错，实际: %v", err)
	}
}

func TestLoad_RejectsBadValues(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"未知字段", "serve:\n  addr: ':9000'\n", "field serve not found"},
		{"日志级别不合法", "log:\n  level: verbose\n", "log.level"},
		{"日志格式不合法", "log:\n  format: xml\n", "log.format"},
		{"监听地址为空", "server:\n  addr: ''\n", "server.addr"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := Load(writeConfig(t, tt.content))
			if err == nil {
				t.Fatalf("期望报错，实际没有")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("错误信息应包含 %q，实际: %v", tt.want, err)
			}
		})
	}
}

func TestLoad_RejectsBadEnvValue(t *testing.T) {
	t.Setenv(EnvLogLevel, "verbose")
	if _, _, err := Load(""); err == nil {
		t.Fatal("环境变量给出不合法的日志级别时应报错")
	}
}

func TestSlogLevel(t *testing.T) {
	tests := map[string]slog.Level{
		"debug": slog.LevelDebug,
		"info":  slog.LevelInfo,
		"warn":  slog.LevelWarn,
		"error": slog.LevelError,
	}
	for name, want := range tests {
		if got := (LogConfig{Level: name}).SlogLevel(); got != want {
			t.Errorf("SlogLevel(%q) = %v，期望 %v", name, got, want)
		}
	}
	if got := (LogConfig{Level: "nope"}).SlogLevel(); got != slog.LevelInfo {
		t.Errorf("不合法的级别应回退到 info，实际 %v", got)
	}
}
