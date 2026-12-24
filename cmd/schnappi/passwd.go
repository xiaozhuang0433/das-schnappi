package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"
)

// runPasswd 生成控制台账号密码的 bcrypt 哈希，写到标准输出（标准输出里只有这一行，方便直接接给别的命令）。
//
// 在终端里执行会提示输入两遍密码（不回显）；标准输入不是终端时（比如管道）从里面读一行当密码。
func runPasswd(args []string) error {
	flags := flag.NewFlagSet("schnappi passwd", flag.ContinueOnError)
	cost := flags.Int("cost", bcrypt.DefaultCost, "bcrypt 计算成本（4 到 31），越大越慢、越难被暴力破解")
	flags.Usage = func() {
		out := flags.Output()
		fmt.Fprintln(out, "用法：schnappi passwd [-cost N]")
		fmt.Fprintln(out, "生成控制台账号密码的 bcrypt 哈希，写进配置里 auth.users 的 passwordHash。")
		fmt.Fprintln(out, "在终端里执行会提示输入两遍密码；标准输入不是终端时，从里面读一行当密码。")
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
	if *cost < bcrypt.MinCost || *cost > bcrypt.MaxCost {
		return fmt.Errorf("-cost 只能在 %d 到 %d 之间", bcrypt.MinCost, bcrypt.MaxCost)
	}

	var password string
	var err error
	switch {
	case term.IsTerminal(int(os.Stdin.Fd())):
		var first, second string
		first, second, err = readPasswordTwice(int(os.Stdin.Fd()))
		if err == nil && first != second {
			return errors.New("两次输入的密码不一致")
		}
		password = first
	default:
		var line string
		line, err = bufio.NewReader(os.Stdin).ReadString('\n')
		password = strings.TrimRight(line, "\r\n")
	}
	if err != nil {
		return fmt.Errorf("读取密码: %w", err)
	}
	if err := auth.ValidatePassword(password); err != nil {
		return err
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), *cost)
	if err != nil {
		return fmt.Errorf("生成哈希: %w", err)
	}
	fmt.Println(string(hash))
	return nil
}

// readPasswordTwice 提示输入两遍密码（不回显），原样返回两次输入的内容。提示写在标准错误上，不占用标准输出。
func readPasswordTwice(fd int) (first, second string, err error) {
	firstBytes, err := readPassword(fd, "输入密码: ")
	if err != nil {
		return "", "", err
	}
	secondBytes, err := readPassword(fd, "再输入一次: ")
	if err != nil {
		return "", "", err
	}
	return string(firstBytes), string(secondBytes), nil
}

func readPassword(fd int, prompt string) ([]byte, error) {
	fmt.Fprint(os.Stderr, prompt)
	defer fmt.Fprintln(os.Stderr)
	return term.ReadPassword(fd)
}
