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

	"github.com/xiaozhuang0433/das-schnappi/internal/config"
	"github.com/xiaozhuang0433/das-schnappi/internal/server"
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
	flags := flag.NewFlagSet("schnappi", flag.ContinueOnError)
	configPath := flags.String("config", "config.yaml", "配置文件路径（YAML）。文件不存在时只用默认值和环境变量")
	showVersion := flags.Bool("version", false, "输出版本号后退出")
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
