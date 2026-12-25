// Package config 负责网关的启动参数：结构定义、默认值、从配置文件与环境变量加载。
//
// 放在这里的只有进程启动时就必须知道、或者数据库出问题时也不能依赖数据库的几项：
// 监听地址、日志、数据库文件的位置。其余的配置——上游、登录账号、调用密钥、转换规则——
// 都存在数据库里，由 internal/settings 管理，在控制台里改完立即生效。
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

// EnvPrefix 是环境变量覆盖配置时统一使用的前缀。
const EnvPrefix = "SCHNAPPI_"

// 可以覆盖配置的环境变量。
const (
	EnvAddr      = EnvPrefix + "ADDR"      // 监听地址
	EnvLogLevel  = EnvPrefix + "LOG_LEVEL" // 日志级别
	EnvLogFormat = EnvPrefix + "LOG_FORMAT"
	EnvDB        = EnvPrefix + "DB" // 数据库文件的位置
)

// 日志输出格式的取值。
const (
	FormatText = "text"
	FormatJSON = "json"
)

// DefaultDBPath 是数据库文件的默认位置（相对配置文件所在的目录，没有配置文件时相对当前工作目录）。
const DefaultDBPath = "data/schnappi.db"

// movedKeys 是已经改由数据库管理的配置段。旧版本的配置文件里还留着它们，启动时说明该怎么处理。
var movedKeys = []string{"upstreams", "auth", "apiKeys", "transform"}

// Config 是网关的启动参数。
type Config struct {
	Server ServerConfig `yaml:"server"`
	Log    LogConfig    `yaml:"log"`
	DB     DBConfig     `yaml:"db"`
}

// ServerConfig 是 HTTP 服务自身的配置。
type ServerConfig struct {
	// Addr 是监听地址：":11435" 监听全部网卡，"127.0.0.1:11435" 只监听本机。
	Addr string `yaml:"addr"`
}

// LogConfig 是日志配置。
type LogConfig struct {
	// Level 是最低输出级别：debug / info / warn / error。
	Level string `yaml:"level"`
	// Format 是输出格式：text（便于人读）或 json（便于采集）。
	Format string `yaml:"format"`
}

// DBConfig 是数据库的位置。
type DBConfig struct {
	// Path 是 SQLite 数据库文件的位置，不存在时会连同上级目录一起创建。
	Path string `yaml:"path"`
}

// Default 返回默认配置。
func Default() Config {
	return Config{
		Server: ServerConfig{Addr: ":11435"},
		Log:    LogConfig{Level: "info", Format: FormatText},
		DB:     DBConfig{Path: DefaultDBPath},
	}
}

// Load 读取并校验启动参数，返回最终配置。
// 优先级从低到高：默认值 < 配置文件 < 环境变量。
// path 指向的文件不存在不算错误（只用默认值和环境变量），此时 fromFile 为 false。
// 数据库的相对路径按配置文件所在的目录算；没有配置文件时按当前工作目录算。
func Load(path string) (cfg Config, fromFile bool, err error) {
	cfg = Default()
	if path != "" {
		dir, ok, err := readFile(&cfg, path)
		if err != nil {
			return Config{}, false, err
		}
		fromFile = ok
		if ok {
			// 先看文件里写没写，再拼目录：否则空值会被目录补成一条合法的路径
			if strings.TrimSpace(cfg.DB.Path) == "" {
				return Config{}, false, fmt.Errorf("配置不合法: db.path 不能为空")
			}
			if dir != "." && !filepath.IsAbs(cfg.DB.Path) {
				cfg.DB.Path = filepath.Join(dir, cfg.DB.Path)
			}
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
	if strings.TrimSpace(c.DB.Path) == "" {
		return errors.New("db.path 不能为空")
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
// 并返回文件所在的目录、文件是否存在。
func readFile(cfg *Config, path string) (dir string, fromFile bool, err error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("读取配置文件 %s: %w", path, err)
	}
	defer f.Close()

	data, err := io.ReadAll(f)
	if err != nil {
		return "", false, fmt.Errorf("读取配置文件 %s: %w", path, err)
	}
	if err := rejectMovedKeys(data, path); err != nil {
		return "", false, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	// 字段名写错时直接报错，避免拼错的配置项被悄悄忽略
	dec.KnownFields(true)
	if err := dec.Decode(cfg); err != nil && !errors.Is(err, io.EOF) {
		return "", false, fmt.Errorf("解析配置文件 %s: %w", path, err)
	}
	return filepath.Dir(path), true, nil
}

// rejectMovedKeys 检查配置文件里有没有已经改由数据库管理的配置段，有就报错并说明怎么处理。
// 这些配置现在是在控制台里改的；悄悄忽略会让人以为它们还生效。
func rejectMovedKeys(data []byte, path string) error {
	var top map[string]any
	if err := yaml.Unmarshal(data, &top); err != nil {
		// 不是一份能读出结构的 YAML：交给后面的严格解析去报错
		return nil
	}
	var found []string
	for _, key := range movedKeys {
		if _, ok := top[key]; ok {
			found = append(found, key)
		}
	}
	if len(found) == 0 {
		return nil
	}
	return fmt.Errorf("解析配置文件 %s: 配置项 %s 已经改由数据库管理，不再写在配置文件里。"+
		"请从配置文件里删掉这几段，然后在控制台里配置它们（上游、账号、调用密钥、转换规则）", path, strings.Join(found, "、"))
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
	if v := strings.TrimSpace(getenv(EnvDB)); v != "" {
		c.DB.Path = v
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
