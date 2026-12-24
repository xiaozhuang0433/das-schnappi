// Command schnappi 是 AI 网关 das-schnappi 的服务端入口。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/config"
	"github.com/xiaozhuang0433/das-schnappi/internal/server"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
	"github.com/xiaozhuang0433/das-schnappi/web"
)

// version 是构建时通过 -ldflags "-X main.version=..." 注入的版本号，没有注入时是 dev。
var version = "dev"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "schnappi:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	// 子命令
	if len(args) > 0 {
		switch args[0] {
		case "passwd":
			return runPasswd(args[1:])
		case "apikey":
			return runAPIKey(args[1:])
		}
	}

	flags := flag.NewFlagSet("schnappi", flag.ContinueOnError)
	configPath := flags.String("config", "config.yaml", "配置文件路径（YAML）。文件不存在时只用默认值和环境变量")
	showVersion := flags.Bool("version", false, "输出版本号后退出")
	flags.Usage = func() {
		out := flags.Output()
		fmt.Fprintln(out, `das-schnappi 是 AI 网关，这个程序是它的服务端。

用法：
  schnappi [参数]     启动服务
  schnappi passwd     生成控制台账号的密码哈希（写进配置的 auth.users）
  schnappi apikey     生成调用方的密钥（哈希写进配置的 apiKeys）
  schnappi -version   输出版本号

启动服务的参数：`)
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		fmt.Println(version)
		return nil
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("不认识的参数: %v", flags.Args())
	}

	cfg, fromFile, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	logger := newLogger(cfg.Log)
	if fromFile {
		logger.Info("已加载配置文件", "path", *configPath)
	} else {
		logger.Info("没有找到配置文件，使用默认值和环境变量", "path", *configPath)
	}

	// 上游配置有问题在这里就报出来，并指出是哪一个
	upstreams, err := upstream.NewManager(cfg.Upstreams)
	if err != nil {
		return err
	}
	logger.Info("已配置的上游", "count", len(cfg.Upstreams))

	// 登录账号：配置了至少一个账号才启用登录
	accounts, err := auth.New(cfg.Auth)
	if err != nil {
		return err
	}
	if accounts.Enabled() {
		logger.Info("已启用控制台登录", "accounts", len(cfg.Auth.Users))
	} else {
		logger.Warn("没有配置登录账号（auth.users），控制台和管理接口没有鉴权，不要把它暴露到不可信的网络")
	}

	// 调用密钥：配置了至少一个才启用校验
	keys, err := auth.NewKeys(cfg.APIKeys)
	if err != nil {
		return err
	}
	if keys.Enabled() {
		logger.Info("对话接口已启用密钥校验", "keys", keys.Count())
	} else {
		logger.Warn("没有配置调用密钥（apiKeys），对话接口（/v1/…）没有鉴权：能访问到这个端口的人，都能通过网关调用上游的模型")
	}

	// 结构转换的规则：内置规则加上配置里的覆盖
	transformer, err := transform.New(cfg.Transform)
	if err != nil {
		return err
	}
	rules := transformer.Rules()
	var disabled []string
	for _, rule := range rules {
		if !rule.Enabled {
			disabled = append(disabled, rule.ID)
		}
	}
	logger.Info("已加载转换规则", "rules", len(rules), "families", len(transform.Families()), "disabled", disabled)

	webFS, err := web.Dist()
	if err != nil {
		return fmt.Errorf("读取控制台页面: %w", err)
	}

	// Ctrl+C 或 docker stop 都会取消这个 ctx，服务随之优雅退出
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return server.New(server.Options{
		Config:    cfg,
		Logger:    logger,
		Web:       webFS,
		Version:   version,
		Upstreams: upstreams,
		Auth:      accounts,
		Keys:      keys,
		Transform: transformer,
	}).Run(ctx)
}

// newLogger 按配置构造日志器，输出到标准输出。
func newLogger(log config.LogConfig) *slog.Logger {
	opts := &slog.HandlerOptions{Level: log.SlogLevel()}
	if log.Format == config.FormatJSON {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}
