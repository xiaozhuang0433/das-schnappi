package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
)

// runAPIKey 生成一个调用密钥。
//
// 密钥本身写到标准输出（只在这一次出现，之后无从找回）；写进配置用的哈希和配置片段写到标准错误。
// 这样脚本里可以直接从标准输出拿到密钥。
func runAPIKey(args []string) error {
	flags := flag.NewFlagSet("schnappi apikey", flag.ContinueOnError)
	name := flags.String("name", "default", "这个密钥的名称：说明给谁、做什么用，会出现在访问日志里")
	flags.Usage = func() {
		out := flags.Output()
		fmt.Fprintln(out, "用法：schnappi apikey [-name 名称]")
		fmt.Fprintln(out, "生成调用对话接口（/v1/…）用的密钥。密钥写到标准输出，配置片段写到标准错误。")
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
	// 名称在这里就拦住：等写进了配置，要到网关启动时才会因为名称为空而报错
	keyName := strings.TrimSpace(*name)
	if keyName == "" {
		return errors.New("-name 不能为空")
	}
	if utf8.RuneCountInString(keyName) > auth.MaxKeyName {
		return fmt.Errorf("-name 不能超过 %d 个字符", auth.MaxKeyName)
	}

	key, cfg, err := auth.NewAPIKey(keyName)
	if err != nil {
		return err
	}
	fmt.Println(key)
	_, _ = fmt.Fprintf(os.Stderr, `
密钥（只显示这一次，请现在保存）：
  %s

把下面的内容写进 config.yaml 的 apiKeys 下，然后重启网关：
  - name: %q
    keyHash: %s

调用时放在请求头里：Authorization: Bearer <密钥>
`, key, cfg.Name, cfg.KeyHash)
	return nil
}
