package settings

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
	_ "modernc.org/sqlite"
)

// ---------- 小工具 ----------

// testService 打开 path 处的数据库，建好一份运行时配置；日志写进返回的缓冲，测试结束时关掉。
func testService(t *testing.T, path string) (*Service, *bytes.Buffer) {
	t.Helper()
	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("打开数据库: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var logs bytes.Buffer
	s, err := Open(st, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatalf("Open() 报错: %v", err)
	}
	// 测试里把给密码算哈希的强度调到最低，不然每个账号都要等上几十毫秒
	s.cost = bcrypt.MinCost
	return s, &logs
}

// tempDB 给出一个还没创建的数据库文件路径，每个用例用自己的。
func tempDB(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "gw.db")
}

// wantError 断言 err 是一个指定状态码、说明里包含某段文字的 *Error。
func wantError(t *testing.T, err error, status int, inText string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("应返回 *Error，实际 %T: %v", err, err)
	}
	if e.Status != status || !strings.Contains(e.Message, inText) {
		t.Errorf("状态码 = %d，说明 = %q；期望状态码 %d，说明包含 %q", e.Status, e.Message, status, inText)
	}
}

// 这几个方法除了错误还返回别的东西；只关心错误时用下面的包装
func addUpstream(s *Service, in UpstreamInput, actor string) error {
	_, err := s.AddUpstream(in, actor)
	return err
}

func updateUpstream(s *Service, id string, in UpstreamInput, actor string) error {
	_, err := s.UpdateUpstream(id, in, actor)
	return err
}

func createKey(s *Service, name, actor string) error {
	_, err := s.CreateAPIKey(name, actor)
	return err
}

func local(id, baseUrl string) UpstreamInput {
	return UpstreamInput{ID: id, Name: "上游 " + id, Type: upstream.TypeOllama, BaseURL: baseUrl}
}

func mustHash(t *testing.T, password string) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("生成密码哈希: %v", err)
	}
	return string(hash)
}

// completeSetup 用设置码完成初始化，建一个管理员账号。
func completeSetup(t *testing.T, s *Service) {
	t.Helper()
	code, err := s.SetupCode()
	if err != nil {
		t.Fatalf("SetupCode() 报错: %v", err)
	}
	if err := s.Setup("admin", "admin-密码", code, "10.0.0.9"); err != nil {
		t.Fatalf("Setup() 报错: %v", err)
	}
}

// merged reports 两条连续的 user 消息发给这个模型时，合并规则有没有生效。
func merged(s *Service, model string) bool {
	req := &llm.ChatRequest{Messages: []llm.Message{{Role: llm.RoleUser, Content: "一"}, {Role: llm.RoleUser, Content: "二"}}}
	return len(s.Transform().Apply(transform.Context{Model: model}, req)) > 0
}

func ruleByID(s *Service, id string) transform.RuleInfo {
	for _, r := range s.Transform().Rules() {
		if r.ID == id {
			return r
		}
	}
	return transform.RuleInfo{}
}

// ---------- 用例 ----------

func TestOpen_EmptyDatabase(t *testing.T) {
	s, _ := testService(t, tempDB(t))

	if got := s.Upstreams().List(); len(got) != 0 {
		t.Errorf("新数据库里不应有上游，实际 %+v", got)
	}
	if s.Users().Enabled() || s.Keys().Enabled() || !s.NeedsSetup() {
		t.Error("新数据库里没有账号和密钥：登录和密钥校验都不启用，需要初始化")
	}
	if rules := s.Transform().Rules(); len(rules) != 3 {
		t.Errorf("新数据库里应是内置规则的默认状态，实际 %+v", rules)
	}
}

// 设置码：第一次启动时生成，重启之后还是同一个，第一个账号建好之后清掉。
func TestSetupCode(t *testing.T) {
	path := tempDB(t)
	s, _ := testService(t, path)

	code, err := s.SetupCode()
	if err != nil {
		t.Fatalf("SetupCode() 报错: %v", err)
	}
	if !regexp.MustCompile(`^[A-Z2-9]{4}-[A-Z2-9]{4}$`).MatchString(code) {
		t.Errorf("设置码的格式不符合预期: %q", code)
	}
	if again, _ := s.SetupCode(); again != code {
		t.Errorf("设置码在用掉之前不应变: %q → %q", code, again)
	}

	// 重启之后还是同一个
	_ = s.store.Close()
	s2, _ := testService(t, path)
	if again, err := s2.SetupCode(); err != nil || again != code {
		t.Errorf("重新打开后设置码应不变，实际 %q（%v）", again, err)
	}

	// 用命令行建了账号再启动：设置码用不上了，应被清掉
	if _, err := s2.store.UpsertUser(auth.User{Username: "admin", PasswordHash: mustHash(t, "secret-密码")}); err != nil {
		t.Fatalf("建账号: %v", err)
	}
	_ = s2.store.Close()
	s3, _ := testService(t, path)
	if s3.NeedsSetup() {
		t.Error("已经有账号时不应再要求初始化")
	}
	if _, ok, _ := s3.store.Setting(setupCodeKey); ok {
		t.Error("有账号之后设置码应被清掉")
	}
	if code, err := s3.SetupCode(); code != "" || err != nil {
		t.Errorf("已经有账号时用不上设置码，应返回空，实际 %q（%v）", code, err)
	}
	if _, ok, _ := s3.store.Setting(setupCodeKey); ok {
		t.Error("这时不应再往数据库里写设置码")
	}
}

// 第一次启动：用启动日志里的设置码创建第一个账号。设置码不对、猜的次数太多都要挡住。
func TestSetup(t *testing.T) {
	s, logs := testService(t, tempDB(t))
	code, err := s.SetupCode()
	if err != nil {
		t.Fatalf("SetupCode() 报错: %v", err)
	}

	wantError(t, s.Setup("admin", "secret-密码", "ABCD-EFGH", "10.0.0.9"), 401, "设置码不对")
	if !s.NeedsSetup() {
		t.Error("设置码不对时不应创建账号")
	}
	// 取值有问题时原样说明，也不算猜错设置码
	wantError(t, s.Setup("bad name", "secret-密码", code, "10.0.0.9"), 400, "账号只能由")
	wantError(t, s.Setup("admin", "123", code, "10.0.0.9"), 400, "密码至少")

	// 设置码不分大小写、不看横线和空格
	typed := strings.ToLower(strings.ReplaceAll(code, "-", " "))
	if err := s.Setup(" admin ", "secret-密码", typed, "10.0.0.9"); err != nil {
		t.Fatalf("Setup() 报错: %v", err)
	}
	if s.NeedsSetup() || !s.Users().Enabled() {
		t.Error("第一个账号建好之后应启用登录")
	}
	if _, err := s.Users().Login("admin", "secret-密码", "10.0.0.1"); err != nil {
		t.Errorf("建好的账号应能登录，实际: %v", err)
	}
	if _, ok, _ := s.store.Setting(setupCodeKey); ok {
		t.Error("用掉的设置码应被删除")
	}
	if code, err := s.SetupCode(); code != "" || err != nil {
		t.Errorf("第一个账号建好之后不应再有设置码，实际 %q（%v）", code, err)
	}
	wantError(t, s.Setup("another", "secret-密码", code, "10.0.0.9"), 409, "已经有登录账号")
	if !strings.Contains(logs.String(), "创建第一个账号 admin") {
		t.Errorf("日志里应记下初始化，实际: %s", logs.String())
	}

	// 猜设置码：同一个来源错满 5 次之后暂时拒绝，就算猜对了也不行
	locked, _ := testService(t, tempDB(t))
	code2, _ := locked.SetupCode()
	for range 5 {
		wantError(t, locked.Setup("admin", "secret-密码", "AAAAAAAA", "10.0.0.9"), 401, "设置码不对")
	}
	wantError(t, locked.Setup("admin", "secret-密码", code2, "10.0.0.9"), 429, "尝试次数过多")
	if !locked.NeedsSetup() {
		t.Error("被拒绝的尝试不应创建账号")
	}
}

func TestUpstreams(t *testing.T) {
	s, logs := testService(t, tempDB(t))

	a, err := s.AddUpstream(local("a", "http://127.0.0.1:11434"), "admin")
	if err != nil {
		t.Fatalf("AddUpstream() 报错: %v", err)
	}
	if a.ID != "a" || a.Name != "上游 a" {
		t.Errorf("应返回建好的上游，实际 %+v", a)
	}
	// 两头的空白不算数
	if err := addUpstream(s, local(" b ", "  http://10.0.0.2:11434 "), "admin"); err != nil {
		t.Fatalf("AddUpstream() 报错: %v", err)
	}
	var ids []string
	for _, u := range s.Upstreams().List() {
		ids = append(ids, u.ID)
	}
	if !reflect.DeepEqual(ids, []string{"a", "b"}) {
		t.Errorf("上游 = %v，添加之后应当马上能用", ids)
	}

	t.Run("取值有问题", func(t *testing.T) {
		wantError(t, addUpstream(s, local("", "http://x:1"), ""), 400, "id 只能由")
		wantError(t, addUpstream(s, local("c/d", "http://x:1"), ""), 400, "id 只能由")
		wantError(t, addUpstream(s, local("c", "not-a-url"), ""), 400, "baseUrl 必须是完整的 http 或 https 地址")
		wantError(t, addUpstream(s, local("c", "ftp://x:1"), ""), 400, "baseUrl 必须是完整的 http 或 https 地址")
		wantError(t, addUpstream(s, UpstreamInput{ID: "c", Type: "vllm", BaseURL: "http://x:1"}, ""), 400, "type 必须是")
		wantError(t, addUpstream(s, local("a", "http://x:1"), ""), 409, `上游 id "a" 已经存在`)
		if got := len(s.Upstreams().List()); got != 2 {
			t.Errorf("出错时不应留下上游，实际 %d 个", got)
		}
	})

	t.Run("修改", func(t *testing.T) {
		got, err := s.UpdateUpstream("a", UpstreamInput{ID: "改成别的名字也没用", Name: "本机 Ollama", Type: upstream.TypeOllama, BaseURL: "http://localhost:11434"}, "admin")
		if err != nil {
			t.Fatalf("UpdateUpstream() 报错: %v", err)
		}
		if got.ID != "a" || got.Name != "本机 Ollama" || got.BaseURL != "http://localhost:11434" {
			t.Errorf("修改的结果不符合预期: %+v", got)
		}
		if current, _ := s.Upstreams().Get("a"); current != got.Upstream {
			t.Errorf("修改应当马上生效，实际 %+v", current)
		}
		wantError(t, updateUpstream(s, "a", UpstreamInput{Type: upstream.TypeOllama, BaseURL: "bad"}, "admin"), 400, "baseUrl 必须")
		wantError(t, updateUpstream(s, "ghost", local("ghost", "http://x:1"), "admin"), 404, "上游不存在")
		if current, _ := s.Upstreams().Get("a"); current.BaseURL != "http://localhost:11434" {
			t.Errorf("出错时不应改动上游，实际 %+v", current)
		}
	})

	t.Run("删除", func(t *testing.T) {
		if err := s.DeleteUpstream("b", "admin"); err != nil {
			t.Fatalf("DeleteUpstream() 报错: %v", err)
		}
		if _, ok := s.Upstreams().Get("b"); ok {
			t.Error("删除之后应当马上找不到")
		}
		wantError(t, s.DeleteUpstream("b", "admin"), 404, "上游不存在")
	})

	t.Run("重启之后还在", func(t *testing.T) {
		path := tempDB(t)
		first, _ := testService(t, path)
		if err := addUpstream(first, local("keep", "http://127.0.0.1:11434"), ""); err != nil {
			t.Fatalf("AddUpstream() 报错: %v", err)
		}
		list, err := first.UpstreamList()
		if err != nil || len(list) != 1 || list[0].CreatedAt.IsZero() || list[0].Name != "上游 keep" {
			t.Errorf("UpstreamList() = %+v（%v）", list, err)
		}
		_ = first.store.Close()

		again, _ := testService(t, path)
		if got, ok := again.Upstreams().Get("keep"); !ok || got.BaseURL != "http://127.0.0.1:11434" {
			t.Errorf("重新打开后上游应还在，实际 %+v（存在: %v）", got, ok)
		}
	})

	for _, want := range []string{`action="新增上游 a" by=admin`, `action="修改上游 a" by=admin`, `action="删除上游 b" by=admin`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("日志里应有 %q，实际: %s", want, logs.String())
		}
	}
}

func TestUsers(t *testing.T) {
	s, _ := testService(t, tempDB(t))
	completeSetup(t, s)
	adminToken, err := s.Users().Login("admin", "admin-密码", "10.0.0.1")
	if err != nil {
		t.Fatalf("管理员登录: %v", err)
	}
	if err := s.AddUser("bob", "bob-密码", "admin"); err != nil {
		t.Fatalf("AddUser() 报错: %v", err)
	}
	bobToken, err := s.Users().Login("bob", "bob-密码", "10.0.0.1")
	if err != nil {
		t.Fatalf("新账号应当马上能登录: %v", err)
	}

	t.Run("取值有问题", func(t *testing.T) {
		wantError(t, s.AddUser("al ice", "bob-密码", "admin"), 400, "账号只能由")
		wantError(t, s.AddUser("", "bob-密码", "admin"), 400, "账号只能由")
		wantError(t, s.AddUser("carol", "123", "admin"), 400, "密码至少")
		wantError(t, s.AddUser("carol", strings.Repeat("长", 73), "admin"), 400, "密码不能超过")
		wantError(t, s.AddUser("bob", "bob-密码", "admin"), 409, `账号 "bob" 已经存在`)
		if got := s.Users().Usernames(); !reflect.DeepEqual(got, []string{"admin", "bob"}) {
			t.Errorf("出错时不应留下账号，实际 %v", got)
		}
	})

	t.Run("改密码", func(t *testing.T) {
		// 别人（管理员）重置 bob 的密码：bob 已经登录的会话全部失效，别的账号不受影响
		if err := s.SetPassword("bob", "bob 的新密码", "admin", ""); err != nil {
			t.Fatalf("SetPassword() 报错: %v", err)
		}
		if _, ok := s.Users().Lookup(bobToken); ok {
			t.Error("密码被重置之后，这个账号原来的会话应当失效")
		}
		if _, err := s.Users().Login("bob", "bob-密码", "10.0.0.1"); !errors.Is(err, auth.ErrInvalidCredentials) {
			t.Errorf("旧密码不应再能登录，实际: %v", err)
		}
		if _, err := s.Users().Login("bob", "bob 的新密码", "10.0.0.1"); err != nil {
			t.Errorf("新密码应当马上能登录，实际: %v", err)
		}

		// bob 自己改自己的密码，留下当前这个会话
		bobAgain, err := s.Users().Login("bob", "bob 的新密码", "10.0.0.2")
		if err != nil {
			t.Fatalf("bob 重新登录: %v", err)
		}
		bobOther, _ := s.Users().Login("bob", "bob 的新密码", "10.0.0.3")
		if err := s.SetPassword("bob", "bob 又改了密码", "bob", bobAgain); err != nil {
			t.Fatalf("SetPassword() 报错: %v", err)
		}
		if _, ok := s.Users().Lookup(bobAgain); !ok {
			t.Error("自己改密码之后，当前这个会话应当保留")
		}
		if _, ok := s.Users().Lookup(bobOther); ok {
			t.Error("同一个账号在别处的会话应当失效")
		}
		if _, ok := s.Users().Lookup(adminToken); !ok {
			t.Error("别的账号的会话不应受影响")
		}

		wantError(t, s.SetPassword("ghost", "新的密码", "admin", ""), 404, "账号不存在")
		wantError(t, s.SetPassword("bob", "123", "admin", ""), 400, "密码至少")
	})

	t.Run("删除", func(t *testing.T) {
		if err := s.DeleteUser("bob", "admin"); err != nil {
			t.Fatalf("DeleteUser() 报错: %v", err)
		}
		if _, ok := s.Users().Lookup(bobToken); ok {
			t.Error("被删的账号，它的会话应当马上失效")
		}
		if _, ok := s.Users().Lookup(adminToken); !ok {
			t.Error("其余账号的会话不应受影响")
		}
		wantError(t, s.DeleteUser("bob", "admin"), 404, "账号不存在")
		// 最后一个账号不能删
		wantError(t, s.DeleteUser("admin", "admin"), 400, "至少要保留一个账号")
		if !s.Users().Enabled() {
			t.Error("最后一个账号应被保留，登录不应被关闭")
		}
	})

	t.Run("列表", func(t *testing.T) {
		list, err := s.UserList()
		if err != nil || len(list) != 1 || list[0].Username != "admin" || list[0].CreatedAt.IsZero() || list[0].UpdatedAt.IsZero() {
			t.Errorf("UserList() = %+v（%v）", list, err)
		}
		if strings.Contains(list[0].PasswordHash, "admin-密码") {
			t.Error("密码本身不应被保存")
		}
	})
}

func TestAPIKeys(t *testing.T) {
	s, logs := testService(t, tempDB(t))
	created, err := s.CreateAPIKey(" 我的笔记本 ", "")
	if err != nil {
		t.Fatalf("CreateAPIKey() 报错: %v", err)
	}
	if !regexp.MustCompile(`^sk-[0-9a-f]{48}$`).MatchString(created.Key) || created.ID == 0 || created.CreatedAt.IsZero() {
		t.Errorf("生成的密钥不符合预期: %+v", created)
	}
	if name, ok := s.Keys().Identify(created.Key); !ok || name != "我的笔记本" {
		t.Errorf("新密钥应当马上能用，实际 %q（有效: %v）", name, ok)
	}
	if !s.Keys().Enabled() || s.Keys().Count() != 1 {
		t.Error("有了密钥就应当启用校验")
	}

	wantError(t, createKey(s, "", "admin"), 400, "密钥名称不能为空")
	wantError(t, createKey(s, strings.Repeat("长", auth.MaxKeyName+1), "admin"), 400, "密钥名称不能超过")
	wantError(t, createKey(s, "我的笔记本", "admin"), 409, `密钥名称 "我的笔记本" 已经存在`)
	if s.Keys().Count() != 1 {
		t.Errorf("出错时不应留下密钥，实际 %d 个", s.Keys().Count())
	}
	if !strings.Contains(logs.String(), "by=（没有启用登录）") {
		t.Errorf("没有启用登录时也要记下是谁改的（说明是没有登录的状态）: %s", logs.String())
	}

	if err := s.DeleteAPIKey(created.ID, "admin"); err != nil {
		t.Fatalf("DeleteAPIKey() 报错: %v", err)
	}
	if _, ok := s.Keys().Identify(created.Key); ok || s.Keys().Enabled() {
		t.Error("删掉之后这个密钥应当马上失效")
	}
	wantError(t, s.DeleteAPIKey(created.ID, "admin"), 404, "调用密钥不存在")

	if list, err := s.APIKeyList(); err != nil || len(list) != 0 {
		t.Errorf("APIKeyList() = %+v（%v）", list, err)
	}
}

func TestRules(t *testing.T) {
	s, _ := testService(t, tempDB(t))

	// 默认：认不出家族的模型不合并
	if merged(s, "my-chat") {
		t.Error("默认不应改动")
	}

	// 把 my-chat 追加进合并规则：之后的请求马上被合并
	if err := s.SetRuleOverride("merge-same-role", transform.RuleConfig{Models: []string{"my-chat*"}}, "admin"); err != nil {
		t.Fatalf("SetRuleOverride() 报错: %v", err)
	}
	if !merged(s, "my-chat") {
		t.Error("改完应当马上生效")
	}
	if r := ruleByID(s, "merge-same-role"); !r.Configured || !reflect.DeepEqual(r.Models, []string{"my-chat*"}) {
		t.Errorf("规则的状态应反映覆盖: %+v", r)
	}

	wantError(t, s.SetRuleOverride("no-such-rule", transform.RuleConfig{}, "admin"), 400, `没有标识为 "no-such-rule" 的规则`)
	if err := s.SetRuleOverride("system-first", transform.RuleConfig{Disabled: true, Except: []string{"qwen*"}}, "admin"); err != nil {
		t.Fatalf("SetRuleOverride() 报错: %v", err)
	}
	if r := ruleByID(s, "system-first"); r.Enabled || !r.Configured {
		t.Errorf("应显示为已关闭、改写过: %+v", r)
	}

	// 归到家族里的模型
	if err := s.SetFamilyModels("gemma", []string{"acme-chat*"}, "admin"); err != nil {
		t.Fatalf("SetFamilyModels() 报错: %v", err)
	}
	if got := s.Transform().Family("ACME-chat-v2"); got != "gemma" {
		t.Errorf("归到 gemma 的模型应认作 gemma，实际 %q", got)
	}
	if !merged(s, "acme-chat-v2") {
		t.Error("归进家族的模型应当用上这个家族的规则")
	}
	wantError(t, s.SetFamilyModels("no-such-family", []string{"x"}, "admin"), 400, `没有标识为 "no-such-family" 的模型家族`)

	// 覆盖全部清掉：回到默认
	if err := s.SetRuleOverride("merge-same-role", transform.RuleConfig{}, "admin"); err != nil {
		t.Fatalf("SetRuleOverride() 报错: %v", err)
	}
	if r := ruleByID(s, "merge-same-role"); r.Configured || len(r.Models) != 0 || merged(s, "my-chat") {
		t.Errorf("清掉覆盖之后应回到默认，实际 %+v", r)
	}
	if !merged(s, "acme-chat-v2") {
		t.Error("归进家族的模型仍然按家族处理")
	}
	// 家族里的模型也清掉
	if err := s.SetFamilyModels("gemma", nil, "admin"); err != nil {
		t.Fatalf("SetFamilyModels() 报错: %v", err)
	}
	if got := s.Transform().Family("acme-chat-v2"); got != "" || merged(s, "acme-chat-v2") {
		t.Errorf("清掉之后不应再认作 gemma，实际 %q", got)
	}
	if cfg, _ := s.store.Transform(); len(cfg.Families) != 0 || len(cfg.Rules) != 1 {
		t.Errorf("恢复默认之后数据库里不应再留那一行: %+v", cfg)
	}
}

// 路由：增、改、删，改完马上生效；目标只能指向现有的上游；被路由使用的上游不能删。
func TestRoutes(t *testing.T) {
	s, logs := testService(t, tempDB(t))
	if err := addUpstream(s, local("a", "http://a:11434"), "admin"); err != nil {
		t.Fatalf("放入上游 a: %v", err)
	}
	if err := addUpstream(s, local("b", "http://b:11434"), "admin"); err != nil {
		t.Fatalf("放入上游 b: %v", err)
	}
	targets := func(list ...routing.Target) []routing.Target { return list }
	add := func(name string, list ...routing.Target) error {
		_, err := s.AddRoute(routing.Route{Name: name, Targets: list}, "admin")
		return err
	}

	if s.Routes().Count() != 0 {
		t.Error("新数据库里不应有路由")
	}
	created, err := s.AddRoute(routing.Route{Name: " chat ", Targets: targets(
		routing.Target{Upstream: "a", Model: " qwen2.5:7b ", Weight: 3},
		routing.Target{Upstream: "b", Weight: 0},
	)}, "admin")
	if err != nil {
		t.Fatalf("AddRoute() 报错: %v", err)
	}
	// 两头的空白不算数；返回建好的路由
	if created.Name != "chat" || len(created.Targets) != 2 || created.CreatedAt.IsZero() {
		t.Errorf("应返回建好的路由，实际 %+v", created)
	}
	// 改完马上生效
	got, ok := s.Routes().Lookup("chat")
	if !ok || got.Targets[0] != (routing.Target{Upstream: "a", Model: "qwen2.5:7b", Weight: 3}) || got.Targets[1].Weight != 0 {
		t.Errorf("添加之后应当马上能查到，实际 %+v（找到: %v）", got, ok)
	}
	if list, err := s.RouteList(); err != nil || len(list) != 1 || list[0].Name != "chat" || list[0].UpdatedAt.IsZero() {
		t.Errorf("RouteList() = %+v（%v）", list, err)
	}

	t.Run("取值有问题", func(t *testing.T) {
		wantError(t, add("chat", routing.Target{Upstream: "a", Weight: 1}), 409, `路由 "chat" 已经存在`)
		wantError(t, add("my model", routing.Target{Upstream: "a", Weight: 1}), 400, "模型名不合适")
		wantError(t, add("x"), 400, "至少要有一个目标")
		wantError(t, add("x", routing.Target{Upstream: "a", Weight: -1}), 400, "权重")
		wantError(t, add("x", routing.Target{Upstream: "a", Weight: 0}), 400, "权重大于 0")
		// 目标只能指向现有的上游
		wantError(t, add("x", routing.Target{Upstream: "nobody", Weight: 1}), 400, `不存在的上游 "nobody"`)
		if s.Routes().Count() != 1 {
			t.Errorf("出错时不应留下路由，实际 %d 条", s.Routes().Count())
		}
	})

	t.Run("修改", func(t *testing.T) {
		got, err := s.UpdateRoute("chat", targets(routing.Target{Upstream: "b", Model: "llama3", Weight: 1}), "admin")
		if err != nil {
			t.Fatalf("UpdateRoute() 报错: %v", err)
		}
		if got.Name != "chat" || len(got.Targets) != 1 || got.Targets[0] != (routing.Target{Upstream: "b", Model: "llama3", Weight: 1}) {
			t.Errorf("修改的结果不符合预期: %+v", got)
		}
		if current, _ := s.Routes().Lookup("chat"); len(current.Targets) != 1 || current.Targets[0].Upstream != "b" {
			t.Errorf("修改应当马上生效，实际 %+v", current)
		}
		wantError(t, func() error {
			_, err := s.UpdateRoute("chat", targets(routing.Target{Upstream: "nobody", Weight: 1}), "admin")
			return err
		}(), 400, `不存在的上游 "nobody"`)
		wantError(t, func() error {
			_, err := s.UpdateRoute("ghost", targets(routing.Target{Upstream: "a", Weight: 1}), "admin")
			return err
		}(), 404, "路由不存在")
	})

	t.Run("被路由使用的上游不能删", func(t *testing.T) {
		wantError(t, s.DeleteUpstream("b", "admin"), 409, "上游 b 还被 1 条路由使用（chat）")
		if _, ok := s.upstreams.Get("b"); !ok {
			t.Error("上游不应被删掉")
		}
		// 目标里还有它的备用目标时同样不能删：改到别的上游上之后就可以了
		_, _ = s.UpdateRoute("chat", targets(routing.Target{Upstream: "a", Weight: 1}), "admin")
		if err := s.DeleteUpstream("b", "admin"); err != nil {
			t.Errorf("没有路由再用它之后应能删除，实际: %v", err)
		}
	})

	t.Run("删除", func(t *testing.T) {
		if err := s.DeleteRoute("chat", "admin"); err != nil {
			t.Fatalf("DeleteRoute() 报错: %v", err)
		}
		if _, ok := s.Routes().Lookup("chat"); ok || s.Routes().Count() != 0 {
			t.Error("删除之后应当马上找不到")
		}
		wantError(t, s.DeleteRoute("chat", "admin"), 404, "路由不存在")
	})

	t.Run("重启之后还在", func(t *testing.T) {
		path := tempDB(t)
		first, _ := testService(t, path)
		if err := addUpstream(first, local("keep", "http://127.0.0.1:11434"), ""); err != nil {
			t.Fatalf("放入上游: %v", err)
		}
		if _, err := first.AddRoute(routing.Route{Name: "chat", Targets: targets(routing.Target{Upstream: "keep", Weight: 1})}, ""); err != nil {
			t.Fatalf("放入路由: %v", err)
		}
		_ = first.store.Close()

		again, _ := testService(t, path)
		if got, ok := again.Routes().Lookup("chat"); !ok || len(got.Targets) != 1 || got.Targets[0].Upstream != "keep" {
			t.Errorf("重新打开后路由应还在，实际 %+v（存在: %v）", got, ok)
		}
	})

	for _, want := range []string{`action="新增路由 chat" by=admin`, `action="修改路由 chat" by=admin`, `action="删除路由 chat" by=admin`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("日志里应有 %q，实际: %s", want, logs.String())
		}
	}
}

// 数据库里的路由指向了不存在的上游（两边对不上，只可能是有人手工改过）：读配置时直接报错，并指出是哪一条。
// 这一条路由绕过接口直接写进数据库：走接口的话，目标指向不存在的上游时早就被拦下了。
func TestOpen_RejectsDanglingRoutes(t *testing.T) {
	path := tempDB(t)
	s, _ := testService(t, path)
	if _, err := s.store.InsertRoute(routing.Route{Name: "chat", Targets: []routing.Target{{Upstream: "ghost", Weight: 1}}}); err != nil {
		t.Fatalf("直接往数据库里写入路由: %v", err)
	}
	_ = s.store.Close()

	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("重新打开: %v", err)
	}
	defer st.Close()
	_, err = Open(st, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err == nil || !strings.Contains(err.Error(), "数据库里的配置读不出来") || !strings.Contains(err.Error(), `路由 "chat"`) {
		t.Errorf("路由指向了不存在的上游时应报错并指出是哪条路由，实际: %v", err)
	}
}

// 没有打开数据库时：读是空的，改一律报错，不会把改动悄悄丢掉。
func TestEmpty(t *testing.T) {
	s, err := Open(nil, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err != nil {
		t.Fatalf("Open(nil) 报错: %v", err)
	}
	if len(s.Upstreams().List()) != 0 || s.Users().Enabled() || s.Keys().Enabled() {
		t.Error("应是一份空的配置")
	}
	wantError(t, addUpstream(s, local("a", "http://x:1"), ""), 503, "没有打开数据库")
	wantError(t, s.AddUser("a", "secret-密码", ""), 503, "没有打开数据库")
	wantError(t, s.SetPassword("a", "secret-密码", "", ""), 404, "账号不存在")
	wantError(t, s.DeleteUser("a", ""), 404, "账号不存在")
	wantError(t, createKey(s, "a", ""), 503, "没有打开数据库")
	wantError(t, s.DeleteAPIKey(1, ""), 404, "调用密钥不存在")
	wantError(t, func() error {
		_, err := s.AddRoute(routing.Route{Name: "chat", Targets: []routing.Target{{Upstream: "a", Weight: 1}}}, "")
		return err
	}(), 503, "没有打开数据库")
	wantError(t, func() error {
		_, err := s.UpdateRoute("chat", []routing.Target{{Upstream: "a", Weight: 1}}, "")
		return err
	}(), 404, "路由不存在")
	wantError(t, s.DeleteRoute("chat", ""), 404, "路由不存在")
	got, ok := s.Routes().Lookup("chat")
	if s.Routes().Count() != 0 || ok || got.Name != "" || got.Targets != nil {
		t.Errorf("应是一份没有路由的空配置，实际 %d 条，chat = %+v（找到: %v）", s.Routes().Count(), got, ok)
	}
	wantError(t, s.SetRuleOverride("system-first", transform.RuleConfig{Disabled: true}, ""), 503, "没有打开数据库")
	wantError(t, s.SetFamilyModels("qwen", []string{"x"}, ""), 503, "没有打开数据库")
	wantError(t, s.Setup("a", "secret-密码", "code", "10.0.0.1"), 503, "没有打开数据库")
	if code, err := s.SetupCode(); code != "" || err != nil {
		t.Errorf("SetupCode() = %q（%v）", code, err)
	}
}

// stored 把数据库返回的错误换成给接口用的说法：没有这一行、和已有的一行撞了，各自带着状态码。
func TestStoredErrors(t *testing.T) {
	s, _ := testService(t, tempDB(t))

	if err := s.stored("保存配置", nil); err != nil {
		t.Errorf("没有错误时应返回 nil，实际: %v", err)
	}
	wantError(t, s.stored("保存配置", store.ErrNotFound), 404, "已经不存在")
	wantError(t, s.stored("保存配置", fmt.Errorf("%w: UNIQUE constraint failed", store.ErrConflict)), 409, "重复")
	// Error 的说明就是给使用者看的那一句
	if got := (&Error{Status: 409, Message: "撞了"}).Error(); got != "撞了" {
		t.Errorf("Error() = %q，期望它带上来的说明", got)
	}
}

// 数据库里的内容坏了（比如有人手工改过）：启动时直接报错并指出问题，不带着坏的配置运行。
func TestOpen_RejectsCorruptData(t *testing.T) {
	path := tempDB(t)
	s, _ := testService(t, path)
	if err := s.AddUser("admin", "admin-密码", ""); err != nil {
		t.Fatalf("AddUser() 报错: %v", err)
	}
	_ = s.store.Close()

	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatalf("直接打开数据库: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE users SET password_hash = '不是哈希' WHERE username = 'admin'`); err != nil {
		t.Fatalf("改坏数据: %v", err)
	}

	st, err := store.Open(path)
	if err != nil {
		t.Fatalf("重新打开: %v", err)
	}
	defer st.Close()
	_, err = Open(st, slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)))
	if err == nil || !strings.Contains(err.Error(), "数据库里的配置读不出来") || !strings.Contains(err.Error(), `"admin"`) {
		t.Errorf("内容坏了应报错并指出是哪个账号，实际: %v", err)
	}
}

// 内部错误（数据库关掉之后）包成 500，细节只进日志。
func TestInternalErrors(t *testing.T) {
	s, logs := testService(t, tempDB(t))
	if err := addUpstream(s, local("a", "http://x:1"), ""); err != nil {
		t.Fatalf("AddUpstream() 报错: %v", err)
	}
	_ = s.store.Close()

	wantError(t, addUpstream(s, local("b", "http://x:1"), ""), 500, "出错，请看网关的日志")
	wantError(t, updateUpstream(s, "a", local("a", "http://y:1"), ""), 500, "出错，请看网关的日志")
	wantError(t, s.DeleteUpstream("a", ""), 500, "出错，请看网关的日志")
	wantError(t, s.AddUser("a", "secret-密码", ""), 500, "出错，请看网关的日志")
	wantError(t, s.SetPassword("a", "secret-密码", "", ""), 404, "账号不存在")
	wantError(t, createKey(s, "a", ""), 500, "出错，请看网关的日志")
	wantError(t, s.SetRuleOverride("system-first", transform.RuleConfig{}, ""), 500, "出错，请看网关的日志")
	wantError(t, s.SetFamilyModels("qwen", []string{"x"}, ""), 500, "出错，请看网关的日志")
	wantError(t, s.Setup("a", "secret-密码", "code", "10.0.0.1"), 500, "出错，请看网关的日志")
	wantError(t, func() error {
		_, err := s.AddRoute(routing.Route{Name: "chat", Targets: []routing.Target{{Upstream: "a", Weight: 1}}}, "")
		return err
	}(), 500, "出错，请看网关的日志")
	wantError(t, s.DeleteRoute("chat", ""), 404, "路由不存在")
	if !strings.Contains(logs.String(), "处理配置时出错") {
		t.Errorf("日志里应记下出错的细节，实际: %s", logs.String())
	}
}

func TestNormalizeCode(t *testing.T) {
	if got, want := normalizeCode("  abcd-efgh "), "ABCDEFGH"; got != want {
		t.Errorf("normalizeCode = %q，期望 %q", got, want)
	}
	if got := normalizeCode("ABCD EFGH"); got != "ABCDEFGH" {
		t.Errorf("空格也应忽略，实际 %q", got)
	}
}
