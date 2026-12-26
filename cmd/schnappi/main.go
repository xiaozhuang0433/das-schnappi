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
	"github.com/xiaozhuang0433/das-schnappi/internal/settings"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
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
		case "user":
			return runUser(args[1:])
		}
	}

	flags := flag.NewFlagSet("schnappi", flag.ContinueOnError)
	configPath := flags.String("config", "config.yaml", "启动参数文件（YAML）的路径。文件不存在时只用默认值和环境变量")
	showVersion := flags.Bool("version", false, "输出版本号后退出")
	flags.Usage = func() {
		out := flags.Output()
		fmt.Fprintln(out, `das-schnappi 是 AI 网关，这个程序是它的服务端。

用法：
  schnappi [参数]                启动服务
  schnappi user set -username 账号   新建一个控制台的登录账号，或者重置它的密码
  schnappi -version              输出版本号

上游、登录账号、调用密钥、转换规则都存在数据库里，在控制台里配置，改完立即生效、不用重启。
配置文件里只有下面这几项启动参数：`)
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
		switch flags.Arg(0) {
		case "passwd", "apikey":
			return fmt.Errorf("%s 子命令已经去掉：登录账号和调用密钥改为在控制台里管理，启动网关后在控制台里添加", flags.Arg(0))
		}
		return fmt.Errorf("不认识的参数: %v", flags.Args())
	}

	cfg, fromFile, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	logger := newLogger(cfg.Log)
	if fromFile {
		logger.Info("已加载启动参数文件", "path", *configPath)
	} else {
		logger.Info("没有找到启动参数文件，使用默认值和环境变量", "path", *configPath)
	}

	// 配置存在数据库里：读不进来就不启动，不带着一份残缺的配置运行
	st, err := store.Open(cfg.DB.Path)
	if err != nil {
		return err
	}
	defer st.Close()
	sv, err := settings.Open(st, logger)
	if err != nil {
		return err
	}
	reportConfig(logger, st, sv)

	webFS, err := web.Dist()
	if err != nil {
		return fmt.Errorf("读取控制台页面: %w", err)
	}

	// Ctrl+C 或 docker stop 都会取消这个 ctx，服务随之优雅退出
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	return server.New(server.Options{
		Config:   cfg,
		Logger:   logger,
		Web:      webFS,
		Version:  version,
		Settings: sv,
	}).Run(ctx)
}

// reportConfig 在启动时说明运行时配置的概况：从哪里读的、有什么、还缺什么。
func reportConfig(logger *slog.Logger, st *store.Store, sv *settings.Service) {
	logger.Info("已从数据库加载配置", "path", st.Path(),
		"upstreams", len(sv.Upstreams().List()), "routes", sv.Routes().Count(),
		"accounts", len(sv.Users().Usernames()), "apiKeys", sv.Keys().Count())
	// 没有任何账号时控制台不需要登录。创建第一个账号要设置码，它只写在这里：看得到启动日志的人才拿得到
	if sv.NeedsSetup() {
		level := setupCodeLevel(logger)
		code, err := sv.SetupCode()
		if err != nil {
			logger.Log(context.Background(), level, "生成设置码失败：创建第一个账号之前请重启网关", "err", err.Error())
		} else {
			logger.Log(context.Background(), level, "还没有登录账号，控制台不需要登录就能访问，不要把它暴露到不可信的网络",
				"setupCode", code, "hint", "第一次打开控制台时输入这个设置码创建第一个账号，之后就要登录了")
		}
	}
	if !sv.Keys().Enabled() {
		logger.Warn("还没有调用密钥，调用模型的接口（/v1/… 和 /api/chat 这些）没有鉴权：能访问到这个端口的人，都能通过网关调用上游的模型",
			"hint", "在控制台的「调用密钥」页创建")
	}
}

// setupCodeLevel 是打印设置码用的级别：平时是 WARN。日志级别设成 error 时 WARN 会被滤掉，
// 而设置码只在这里出现一次，滤掉了就没办法创建第一个账号，所以这时升到 ERROR，保证它印得出来。
func setupCodeLevel(logger *slog.Logger) slog.Level {
	if logger.Enabled(context.Background(), slog.LevelWarn) {
		return slog.LevelWarn
	}
	return slog.LevelError
}

// newLogger 按配置构造日志器，输出到标准输出。
func newLogger(log config.LogConfig) *slog.Logger {
	opts := &slog.HandlerOptions{Level: log.SlogLevel()}
	if log.Format == config.FormatJSON {
		return slog.New(slog.NewJSONHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, opts))
}
