package main

import (
	"bytes"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/settings"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// openFresh 打开一个全新的数据库，建好运行时配置。
func openFresh(t *testing.T) (*settings.Service, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "gw.db"))
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	sv, err := settings.Open(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("读取配置: %v", err)
	}
	return sv, st
}

// report 让启动时的配置概况写进一个缓冲，返回日志的内容；level 是日志的最低级别。
func report(t *testing.T, level slog.Level, sv *settings.Service, st *store.Store) string {
	t.Helper()
	var logs bytes.Buffer
	reportConfig(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: level})), st, sv)
	return logs.String()
}

func wantInLog(t *testing.T, logs, want string) {
	t.Helper()
	if !strings.Contains(logs, want) {
		t.Errorf("启动日志里应有 %q，实际:\n%s", want, logs)
	}
}

func notInLog(t *testing.T, logs, unwanted string) {
	t.Helper()
	if strings.Contains(logs, unwanted) {
		t.Errorf("启动日志里不应有 %q，实际:\n%s", unwanted, logs)
	}
}

// 全新的网关：说明配置是从哪里读来的、还没有账号和密钥，并带上创建第一个账号用的设置码。
func TestReportConfig_FreshGateway(t *testing.T) {
	sv, st := openFresh(t)

	logs := report(t, slog.LevelInfo, sv, st)

	for _, want := range []string{"已从数据库加载配置", st.Path(), "upstreams=0 routes=0 accounts=0 apiKeys=0", "还没有登录账号", "setupCode=", "还没有调用密钥"} {
		wantInLog(t, logs, want)
	}
	if !strings.Contains(logs, "level=WARN msg=还没有登录账号") {
		t.Errorf("平时设置码是一条 WARN，实际:\n%s", logs)
	}
}

// 日志级别设成 error 时警告都会被滤掉。设置码只在启动日志里出现，不能跟着被滤掉，否则没法创建第一个账号。
func TestReportConfig_SetupCodeSurvivesErrorLevel(t *testing.T) {
	sv, st := openFresh(t)

	logs := report(t, slog.LevelError, sv, st)

	if !strings.Contains(logs, "level=ERROR msg=还没有登录账号") || !strings.Contains(logs, "setupCode=") {
		t.Errorf("级别是 error 时设置码也要印出来（升为 ERROR），实际:\n%s", logs)
	}
	// 其余的概况和提醒是 Info / Warn，按级别照常滤掉
	notInLog(t, logs, "已从数据库加载配置")
	notInLog(t, logs, "还没有调用密钥")
}

// 已经配好了：只报概况，不再有设置码，也不再提醒。
func TestReportConfig_Configured(t *testing.T) {
	sv, st := openFresh(t)
	if err := sv.AddUser("admin", "secret-密码", ""); err != nil {
		t.Fatalf("AddUser() 报错: %v", err)
	}
	if _, err := sv.AddUpstream(settings.UpstreamInput{ID: "a", Type: upstream.TypeOllama, BaseURL: "http://127.0.0.1:11434"}, "admin"); err != nil {
		t.Fatalf("AddUpstream() 报错: %v", err)
	}
	if _, err := sv.CreateAPIKey("laptop", "admin"); err != nil {
		t.Fatalf("CreateAPIKey() 报错: %v", err)
	}
	if _, err := sv.AddRoute(routing.Route{Name: "chat", Targets: []routing.Target{{Upstream: "a", Weight: 1}}}, "admin"); err != nil {
		t.Fatalf("AddRoute() 报错: %v", err)
	}

	logs := report(t, slog.LevelInfo, sv, st)

	wantInLog(t, logs, "upstreams=1 routes=1 accounts=1 apiKeys=1")
	for _, unwanted := range []string{"setupCode=", "还没有登录账号", "还没有调用密钥"} {
		notInLog(t, logs, unwanted)
	}
}
