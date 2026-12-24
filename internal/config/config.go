// Package config 负责网关配置：结构定义、默认值、从配置文件与环境变量加载。
package config

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
	"go.yaml.in/yaml/v3"
)

// EnvPrefix 是环境变量覆盖配置时统一使用的前缀。
const EnvPrefix = "SCHNAPPI_"

// 可以覆盖配置的环境变量。
const (
	EnvAddr      = EnvPrefix + "ADDR"      // 监听地址
	EnvLogLevel  = EnvPrefix + "LOG_LEVEL" // 日志级别
	EnvLogFormat = EnvPrefix + "LOG_FORMAT"
)

// 日志输出格式的取值。
const (
	FormatText = "text"
	FormatJSON = "json"
)

// Config 是网关的全部配置。目前有服务、日志、上游、登录、调用密钥、转换规则六块，
// 路由等随后续功能逐项加入。
type Config struct {
	Server ServerConfig `yaml:"server"`
	Log    LogConfig    `yaml:"log"`
	// Upstreams 是接入网关的 AI 服务，按配置顺序排列；取值是否合法由 upstream.NewManager 校验。
	Upstreams []upstream.Upstream `yaml:"upstreams"`
	// Auth 是控制台的登录账号；取值是否合法由 auth.New 校验。
	Auth auth.Config `yaml:"auth"`
	// APIKeys 是调用方访问对话接口用的密钥；取值是否合法由 auth.NewKeys 校验。
	APIKeys []auth.APIKey `yaml:"apiKeys"`
	// Transform 是结构转换规则的配置；引用了不存在的规则或家族时，由 transform.New 报错。
	Transform transform.Config `yaml:"transform"`
}

// ServerConfig 是 HTTP 服务自身的配置。
type ServerConfig struct {
	// Addr 是监听地址：":8787" 监听全部网卡，"127.0.0.1:8787" 只监听本机。
	Addr string `yaml:"addr"`
}

// LogConfig 是日志配置。
type LogConfig struct {
	// Level 是最低输出级别：debug / info / warn / error。
	Level string `yaml:"level"`
	// Format 是输出格式：text（便于人读）或 json（便于采集）。
	Format string `yaml:"format"`
}

// Default 返回默认配置。
func Default() Config {
	return Config{
		Server: ServerConfig{Addr: ":8787"},
		Log:    LogConfig{Level: "info", Format: FormatText},
	}
}

// Load 读取并校验配置，返回最终配置。
// 优先级从低到高：默认值 < 配置文件 < 环境变量。
// path 指向的文件不存在不算错误（只用默认值和环境变量），此时 fromFile 为 false。
func Load(path string) (cfg Config, fromFile bool, err error) {
	cfg = Default()
	if path != "" {
		fromFile, err = readFile(&cfg, path)
		if err != nil {
			return Config{}, false, err
		}
	}
	cfg.applyEnv(os.Getenv)
	if err := cfg.Validate(); err != nil {
		return Config{}, false, fmt.Errorf("配置不合法: %w", err)
	}
	return cfg, fromFile, nil
}

// Validate 检查配置取值是否合法，返回第一处问题。
func (c Config) Validate() error {
	if c.Server.Addr == "" {
		return errors.New("server.addr 不能为空")
	}
	if _, ok := slogLevel(c.Log.Level); !ok {
		return fmt.Errorf("log.level 只能是 debug / info / warn / error，当前为 %q", c.Log.Level)
	}
	if c.Log.Format != FormatText && c.Log.Format != FormatJSON {
		return fmt.Errorf("log.format 只能是 text / json，当前为 %q", c.Log.Format)
	}
	return nil
}

// SlogLevel 返回日志级别对应的 slog.Level。
func (c LogConfig) SlogLevel() slog.Level {
	level, ok := slogLevel(c.Level)
	if !ok {
		// 取值不合法时 Load 已经报错，这里只是兜底
		return slog.LevelInfo
	}
	return level
}

// readFile 把配置文件的内容叠加到 cfg 上（文件里没写的项保持原值），
// 并返回文件是否存在。
func readFile(cfg *Config, path string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("读取配置文件 %s: %w", path, err)
	}
	defer f.Close()

	dec := yaml.NewDecoder(f)
	// 字段名写错时直接报错，避免拼错的配置项被悄悄忽略
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return false, fmt.Errorf("解析配置文件 %s: %w", path, err)
	}
	return true, nil
}

// applyEnv 用环境变量覆盖对应的配置项（只认非空值）。
func (c *Config) applyEnv(getenv func(string) string) {
	if v := strings.TrimSpace(getenv(EnvAddr)); v != "" {
		c.Server.Addr = v
	}
	if v := strings.TrimSpace(getenv(EnvLogLevel)); v != "" {
		c.Log.Level = v
	}
	if v := strings.TrimSpace(getenv(EnvLogFormat)); v != "" {
		c.Log.Format = v
	}
}

// slogLevel 把配置里的日志级别名换成 slog 的级别，名字不合法时 ok 为 false。
func slogLevel(name string) (slog.Level, bool) {
	switch name {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	}
	return 0, false
}
