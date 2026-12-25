package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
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
	if cfg.Server.Addr != ":11435" || cfg.DB.Path != DefaultDBPath {
		t.Errorf("应得到默认值，实际 addr = %q，db = %q", cfg.Server.Addr, cfg.DB.Path)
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
	// 文件里没写的项保持默认值；数据库的相对路径这时按配置文件所在的目录算
	if cfg.Log.Format != FormatText {
		t.Errorf("Log.Format = %q，期望默认值 text", cfg.Log.Format)
	}
	if want := filepath.Join(filepath.Dir(path), "data", "schnappi.db"); cfg.DB.Path != want {
		t.Errorf("DB.Path = %q，期望 %q", cfg.DB.Path, want)
	}
}

func TestLoad_EmptyFileKeepsDefaults(t *testing.T) {
	path := writeConfig(t, "")
	cfg, fromFile, err := Load(path)
	if err != nil {
		t.Fatalf("空配置文件不应报错，实际: %v", err)
	}
	if !fromFile {
		t.Error("空文件也是存在的文件，fromFile 应为 true")
	}
	if cfg.Server.Addr != ":11435" || cfg.Log.Level != "info" || cfg.Log.Format != FormatText {
		t.Errorf("空文件应得到默认值，实际 %+v", cfg)
	}
	// 默认的数据库位置跟着配置文件走：配置在哪个目录，数据就放在哪个目录下面
	if want := filepath.Join(filepath.Dir(path), "data", "schnappi.db"); cfg.DB.Path != want {
		t.Errorf("DB.Path = %q，期望 %q", cfg.DB.Path, want)
	}
}

func TestLoad_DBPath(t *testing.T) {
	t.Run("文件里写的相对路径按配置文件所在目录算", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "conf", "config.yaml")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("建目录: %v", err)
		}
		if err := os.WriteFile(path, []byte("db:\n  path: ../data/gw.db\n"), 0o644); err != nil {
			t.Fatalf("写配置文件: %v", err)
		}

		cfg, _, err := Load(path)
		if err != nil {
			t.Fatalf("Load() 报错: %v", err)
		}
		if want := filepath.Join(dir, "conf", "..", "data", "gw.db"); cfg.DB.Path != want {
			t.Errorf("DB.Path = %q，期望 %q", cfg.DB.Path, want)
		}
	})

	t.Run("绝对路径原样使用", func(t *testing.T) {
		abs := filepath.Join(t.TempDir(), "gw.db")
		cfg, _, err := Load(writeConfig(t, "db:\n  path: '"+abs+"'\n"))
		if err != nil {
			t.Fatalf("Load() 报错: %v", err)
		}
		if cfg.DB.Path != abs {
			t.Errorf("DB.Path = %q，期望 %q", cfg.DB.Path, abs)
		}
	})

	t.Run("环境变量覆盖文件", func(t *testing.T) {
		t.Setenv(EnvAddr, "127.0.0.1:7000")
		t.Setenv(EnvLogLevel, "warn")
		t.Setenv(EnvLogFormat, FormatJSON)
		t.Setenv(EnvDB, "/tmp/other.db")
		path := writeConfig(t, "server:\n  addr: ':9000'\nlog:\n  level: error\ndb:\n  path: gw.db\n")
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
		if cfg.DB.Path != "/tmp/other.db" {
			t.Errorf("环境变量应覆盖配置文件，DB.Path = %q", cfg.DB.Path)
		}
	})

	t.Run("空白的环境变量不生效", func(t *testing.T) {
		t.Setenv(EnvDB, "  ")
		cfg, _, err := Load("")
		if err != nil {
			t.Fatalf("Load() 报错: %v", err)
		}
		if cfg.DB.Path != DefaultDBPath {
			t.Errorf("空的环境变量不应生效，DB.Path = %q", cfg.DB.Path)
		}
	})
}

// 旧版本的配置文件里还有已经搬进数据库的那几段：不能悄悄忽略，要说明现在该在哪里配。
func TestLoad_RejectsMovedKeys(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"上游", "upstreams:\n  - id: local\n", "upstreams"},
		{"登录账号", "auth:\n  users: []\n", "auth"},
		{"调用密钥", "apiKeys: []\n", "apiKeys"},
		{"转换规则", "transform:\n  rules: {}\n", "transform"},
		{
			name:    "一次列出全部",
			content: "auth:\n  users: []\napiKeys: []\n",
			want:    "配置项 auth、apiKeys 已经改由数据库管理，不再写在配置文件里",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := Load(writeConfig(t, tt.content))
			if err == nil {
				t.Fatalf("期望报错，实际没有")
			}
			if !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "在控制台里配置") {
				t.Errorf("错误应说明这些配置已经搬走、该在哪里配，实际: %v", err)
			}
		})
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
		{"数据库位置为空", "db:\n  path: ''\n", "db.path"},
		{"数据库位置只有空格", "db:\n  path: '   '\n", "db.path"},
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
	t.Setenv(EnvLogLevel, "")
	t.Setenv(EnvDB, "   ")
	// 空白的环境变量等于没设，仍然用默认值，不算错误
	if _, _, err := Load(""); err != nil {
		t.Errorf("空白的环境变量不应报错，实际: %v", err)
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

// 仓库里的 config.example.yaml 是给人照着改的：它必须是合法的，写出来的值得是默认值（比如监听端口）。
// 默认值改了而示例没跟上（或者反过来），这里会报出来。
func TestExampleConfig_StaysInSyncWithDefaults(t *testing.T) {
	// 环境变量会覆盖配置文件，这里只看文件本身
	t.Setenv(EnvAddr, "")
	t.Setenv(EnvLogLevel, "")
	t.Setenv(EnvLogFormat, "")
	t.Setenv(EnvDB, "")

	path := filepath.Join("..", "..", "config.example.yaml")
	cfg, fromFile, err := Load(path)
	if err != nil {
		t.Fatalf("示例配置读不出来: %v", err)
	}
	if !fromFile {
		t.Fatal("没有找到 config.example.yaml")
	}
	if want := Default(); cfg.Server != want.Server || cfg.Log != want.Log {
		t.Errorf("示例配置里写的应是默认值：监听 = %+v，日志 = %+v；默认值是 %+v、%+v", cfg.Server, cfg.Log, want.Server, want.Log)
	}
	// 数据库的相对路径按示例文件所在的目录算，也就是仓库根目录下的 data/
	if want := filepath.Join("..", "..", DefaultDBPath); cfg.DB.Path != want {
		t.Errorf("示例配置的 db.path = %q，期望 %q", cfg.DB.Path, want)
	}
}
