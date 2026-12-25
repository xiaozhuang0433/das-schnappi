package main

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/xiaozhuang0433/das-schnappi/internal/config"
	"github.com/xiaozhuang0433/das-schnappi/internal/settings"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
)

// stdinFrom 把标准输入换成一段内容（模拟管道），返回恢复原状的操作。
func stdinFrom(t *testing.T, text string) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatalf("准备输入: %v", err)
	}
	if _, err := f.WriteString(text); err != nil {
		t.Fatalf("准备输入: %v", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatalf("准备输入: %v", err)
	}
	orig := os.Stdin
	os.Stdin = f
	t.Cleanup(func() {
		os.Stdin = orig
		_ = f.Close()
	})
}

// 捕获 runUserSet 写到标准输出、标准错误的内容。
func captureOutput(t *testing.T, fn func()) (stdout, stderr string) {
	t.Helper()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() 报错: %v", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() 报错: %v", err)
	}
	origOut, origErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = outW, errW
	done := make(chan struct{})
	var outBuf, errBuf bytes.Buffer
	go func() {
		_, _ = io.Copy(&outBuf, outR)
		_, _ = io.Copy(&errBuf, errR)
		close(done)
	}()
	fn()
	os.Stdout, os.Stderr = origOut, origErr
	_ = outW.Close()
	_ = errW.Close()
	<-done
	_ = outR.Close()
	_ = errR.Close()
	return outBuf.String(), errBuf.String()
}

// schnappi user set：新建一个账号，再执行一次是重置它的密码。密码从管道里读。
func TestRunUserSet(t *testing.T) {
	dir := t.TempDir()
	// 启动参数文件里不写数据库的位置：数据库落在默认位置，也就是这个文件所在目录下的 data/，和启动网关时一样
	configPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(configPath, []byte("server:\n  addr: \":11435\"\n"), 0o600); err != nil {
		t.Fatalf("写启动参数文件: %v", err)
	}
	dbPath := filepath.Join(dir, "data", "schnappi.db")

	set := func(username, password string, extra ...string) (string, string, error) {
		t.Helper()
		stdinFrom(t, password+"\n")
		args := append([]string{"-config", configPath, "-username", username}, extra...)
		var stdout, stderr string
		var err error
		stdout, stderr = captureOutput(t, func() {
			err = runUserSet(args)
		})
		return stdout, stderr, err
	}
	passwordOf := func(username string) (string, bool) {
		t.Helper()
		st, err := store.Open(dbPath)
		if err != nil {
			t.Fatalf("打开数据库: %v", err)
		}
		defer st.Close()
		u, ok, err := st.FindUser(username)
		if err != nil || !ok {
			return "", false
		}
		return u.PasswordHash, true
	}

	// 数据库文件还没有：多半是没指对地方（-config 不对，或者不在网关所在的目录里执行）。
	// 这时不动手，也不新建数据库，否则人会同以为改的是网关的那一份
	if _, _, err := set("admin", "secret-密码"); err == nil || !strings.Contains(err.Error(), "找不到网关的数据库文件") || !strings.Contains(err.Error(), dbPath) {
		t.Errorf("数据库文件不存在时应报错并指出找的是哪里，实际: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("拒绝时不应新建数据库，实际: %v", err)
	}

	// 带上 -new 之后取值有问题：照样报错，也不留下任何东西
	if _, _, err := set("bad name", "secret-密码", "-new"); err == nil || !strings.Contains(err.Error(), "账号名") {
		t.Errorf("账号名不合法应报错，实际: %v", err)
	}
	if _, _, err := set("carol", "123", "-new"); err == nil || !strings.Contains(err.Error(), "密码至少") {
		t.Errorf("密码太短应报错，实际: %v", err)
	}
	if _, _, err := set("carol", "", "-new"); err == nil {
		t.Error("读不到密码应报错")
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("出错时不应留下数据库，实际: %v", err)
	}

	// 明说要新建：给一个还没启动过的网关预先建账号
	stdout, _, err := set("admin", "secret-密码", "-new")
	if err != nil {
		t.Fatalf("runUserSet() 报错: %v", err)
	}
	if !strings.Contains(stdout, "已创建账号 admin") || !strings.Contains(stdout, "不需要设置码") {
		t.Errorf("应说明做了什么、网关第一次启动时怎样，实际输出: %q", stdout)
	}
	hash, ok := passwordOf("admin")
	if !ok || bcrypt.CompareHashAndPassword([]byte(hash), []byte("secret-密码")) != nil {
		t.Errorf("账号应已写进数据库、密码可校验，实际存在: %v", ok)
	}
	if strings.Contains(stdout, "secret-密码") {
		t.Errorf("输出里不应出现密码: %q", stdout)
	}

	// 数据库有了之后不用 -new。再执行一次：重置密码
	stdout, _, err = set(" admin ", "another-密码")
	if err != nil {
		t.Fatalf("runUserSet() 报错: %v", err)
	}
	if !strings.Contains(stdout, "已重置账号 admin 的密码") || !strings.Contains(stdout, "重启") {
		t.Errorf("账号已存在时应是重置密码，并说明要重启，实际输出: %q", stdout)
	}
	hash, _ = passwordOf("admin")
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("another-密码")) != nil {
		t.Error("重置后应能用新密码校验")
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte("secret-密码")) == nil {
		t.Error("旧密码不应再能通过校验")
	}

	// 预先建好账号的数据库：网关第一次启动就直接要登录，没有「不需要登录」的那段时间
	st, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	defer st.Close()
	sv, err := settings.Open(st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("读取配置: %v", err)
	}
	if sv.NeedsSetup() || sv.Users().Enabled() != true {
		t.Errorf("预先建了账号的网关不应再要求初始化，实际 需要初始化=%v", sv.NeedsSetup())
	}
	if _, err := sv.Users().Login("admin", "another-密码", "10.0.0.1"); err != nil {
		t.Errorf("预先建的账号应能登录，实际: %v", err)
	}
}

// 启动参数文件里把数据库放在别处：user set 要跟着写到那里去。
func TestRunUserSet_FollowsConfig(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	// 不写启动参数文件，改用环境变量指定数据库的位置
	t.Setenv(config.EnvDB, filepath.Join(dir, "elsewhere", "gw.db"))

	stdinFrom(t, "secret-密码\n")
	var err error
	_, _ = captureOutput(t, func() {
		err = runUserSet([]string{"-config", configPath, "-username", "admin", "-new"})
	})
	if err != nil {
		t.Fatalf("runUserSet() 报错: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "elsewhere", "gw.db")); err != nil {
		t.Errorf("数据库应建在 SCHNAPPI_DB 指定的位置: %v", err)
	}
	// 不应落在默认位置
	if _, err := os.Stat(filepath.Join(dir, "data", "schnappi.db")); err == nil {
		t.Error("不应再在默认位置建数据库")
	}
	// 乱的参数、不写账号名
	stdinFrom(t, "secret-密码\n")
	_, _ = captureOutput(t, func() { err = runUserSet([]string{"-config", configPath, "unexpected"}) })
	if err == nil {
		t.Error("多余的参数应报错")
	}
	stdinFrom(t, "secret-密码\n")
	_, _ = captureOutput(t, func() { err = runUserSet([]string{"-config", configPath}) })
	if err == nil || !strings.Contains(err.Error(), "账号名") {
		t.Errorf("不写账号名应报错，实际: %v", err)
	}
}

// 子命令的用法：不写子命令、写错了、要帮助。
func TestRunUser_Usage(t *testing.T) {
	if err := runUser(nil); err == nil || !strings.Contains(err.Error(), "用法") {
		t.Errorf("不写子命令应说明用法，实际: %v", err)
	}
	if err := runUser([]string{"remove"}); err == nil || !strings.Contains(err.Error(), "用法") {
		t.Errorf("不认识的子命令应说明用法，实际: %v", err)
	}
	_, stderr := captureOutput(t, func() {
		if err := runUser([]string{"set", "-h"}); err != nil {
			t.Errorf("查看用法不应报错，实际: %v", err)
		}
	})
	if !strings.Contains(stderr, "schnappi user set -username") {
		t.Errorf("应打印用法，实际: %q", stderr)
	}
}

// readPassword 从不是终端的输入里读一行；最后一行没有换行符也行，什么都没有不行。
func TestReadPassword_FromPipe(t *testing.T) {
	for text, want := range map[string]string{"secret\n": "secret", "secret": "secret", "secret\r\n": "secret", " 有空格 \n": " 有空格 "} {
		stdinFrom(t, text)
		if got, err := readPassword(os.Stdin); err != nil || got != want {
			t.Errorf("readPassword(%q) = %q（%v），期望 %q", text, got, err, want)
		}
	}
	stdinFrom(t, "")
	if _, err := readPassword(os.Stdin); !errors.Is(err, io.EOF) {
		t.Errorf("什么都没读到应报错，实际: %v", err)
	}
}
