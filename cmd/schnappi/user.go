package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/config"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
)

// runUser 是管理登录账号的子命令。现在只有 user set。
func runUser(args []string) error {
	if len(args) == 0 || args[0] != "set" {
		return errors.New("用法：schnappi user set -username 账号（新建一个登录账号，或者重置它的密码）")
	}
	return runUserSet(args[1:])
}

// runUserSet 新建一个登录账号，或者重置已有账号的密码。
//
// 它直接写网关存配置的那个数据库，不经过网关，是在进不去控制台的时候用的：密码忘了，或者第一次启动的设置码弄丢了。
// 平时加账号、重置密码都在控制台的「登录账号」页里做，那边改完立即生效。
// 在终端里执行会提示输入两遍密码（不回显）；标准输入不是终端时（比如管道）从里面读一行当密码。
//
// 数据库文件还不存在时不动手，除非带了 -new：这时多半是 -config 没指对，或者不在网关所在的目录里执行。
// 悄悄新建一个空的数据库再报告「已创建账号」，人会以为改的是网关的那一份。
// 带上 -new 是给一个还没启动过的网关预先建账号：这样网关第一次启动就要登录，不会有「不需要登录」的那段时间。
func runUserSet(args []string) error {
	flags := flag.NewFlagSet("schnappi user set", flag.ContinueOnError)
	configPath := flags.String("config", "config.yaml", "启动参数文件（YAML）的路径：用来看数据库文件在哪，和启动网关时用同一个")
	username := flags.String("username", "", "账号名：字母、数字、. _ @ -，1 到 64 个字符")
	fresh := flags.Bool("new", false, "数据库文件还不存在时也新建它：给一个还没启动过的网关预先建账号")
	flags.Usage = func() {
		out := flags.Output()
		fmt.Fprintln(out, "用法：schnappi user set -username 账号 [-config 启动参数文件] [-new]")
		fmt.Fprintln(out, "新建一个控制台的登录账号，或者重置已有账号的密码。")
		fmt.Fprintln(out, "在终端里执行会提示输入两遍密码；标准输入不是终端时，从里面读一行当密码。")
		fmt.Fprintln(out, "请在网关所在的目录（或容器里）执行；正在运行的网关要重启之后才读到这个改动。")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("不认识的参数: %v", flags.Args())
	}
	name := strings.TrimSpace(*username)
	if err := auth.ValidateUsername(name); err != nil {
		return fmt.Errorf("账号名不合适: %w", err)
	}

	cfg, _, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	// 先确认数据库文件在不在，再去要密码：指错了地方时不该让人先输一遍密码
	known, err := fileExists(cfg.DB.Path)
	if err != nil {
		return err
	}
	if !known && !*fresh {
		abs, _ := filepath.Abs(cfg.DB.Path)
		return fmt.Errorf("找不到网关的数据库文件（按启动参数它应该在 %s）：请在网关所在的目录或容器里执行，"+
			"或者用 -config、SCHNAPPI_DB 指向网关用的那一份；要给一个还没启动过的网关预先建账号，加上 -new", abs)
	}

	password, err := readPassword(os.Stdin)
	if err != nil {
		return err
	}
	if err := auth.ValidatePassword(password); err != nil {
		return err
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("给密码算哈希: %w", err)
	}
	st, err := store.Open(cfg.DB.Path)
	if err != nil {
		return err
	}
	defer st.Close()
	_, existed, err := st.FindUser(name)
	if err != nil {
		return fmt.Errorf("读取账号: %w", err)
	}
	if _, err := st.UpsertUser(auth.User{Username: name, PasswordHash: string(hash)}); err != nil {
		return fmt.Errorf("保存账号: %w", err)
	}
	if existed {
		fmt.Printf("已重置账号 %s 的密码。\n", name)
	} else {
		fmt.Printf("已创建账号 %s。\n", name)
	}
	if known {
		fmt.Println("正在运行的网关要重启之后才读到这个改动。")
	} else {
		fmt.Println("网关第一次启动时就要用它登录，不需要设置码。")
	}
	return nil
}

// fileExists 报告路径上有没有文件；看不了（比如上级目录没有权限）时返回错误。
func fileExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("查看数据库文件 %s: %w", path, err)
	}
	return true, nil
}

// readPassword 读密码：标准输入是终端时提示输入两遍（不回显，两次要一致）；
// 否则从里面读一行。提示写在标准错误上，不占用标准输出。
func readPassword(in *os.File) (string, error) {
	fd := int(in.Fd())
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(in).ReadString('\n')
		// 最后一行没有换行符也算一行；什么都没读到才是出错
		if err != nil && line == "" {
			return "", fmt.Errorf("读取密码: %w", err)
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	// 提示写在标准错误上；输入结束后补一个换行，因为不回显的输入不会自己换行
	prompt := func(text string) ([]byte, error) {
		fmt.Fprint(os.Stderr, text)
		defer fmt.Fprintln(os.Stderr)
		return term.ReadPassword(fd)
	}
	first, err := prompt("输入密码: ")
	if err != nil {
		return "", fmt.Errorf("读取密码: %w", err)
	}
	second, err := prompt("再输入一次: ")
	if err != nil {
		return "", fmt.Errorf("读取密码: %w", err)
	}
	if string(first) != string(second) {
		return "", errors.New("两次输入的密码不一致")
	}
	return string(first), nil
}
