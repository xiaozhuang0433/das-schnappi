package store

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// openTest 在临时目录里打开一个数据库，测试结束时关掉并连同文件一起删除。
func openTest(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "data", "schnappi.db"))
	if err != nil {
		t.Fatalf("Open() 报错: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func ups(id, baseUrl string) upstream.Upstream {
	return upstream.Upstream{ID: id, Name: "上游 " + id, Type: upstream.TypeOllama, BaseURL: baseUrl}
}

// 存进去的内容在重新打开之后还在：配置是存在文件里的，不是只放在内存里。
func TestOpen_CreatesFileAndKeepsData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "dir", "gw.db")

	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open() 报错: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("数据库文件应被创建: %v", err)
	}
	if st.Path() != path {
		t.Errorf("Path() = %q，期望 %q", st.Path(), path)
	}
	if _, err := st.InsertUpstream(ups("a", "http://127.0.0.1:11434")); err != nil {
		t.Fatalf("InsertUpstream() 报错: %v", err)
	}
	_ = st.Close()

	again, err := Open(path)
	if err != nil {
		t.Fatalf("再次打开不应报错（也不该重复建表）: %v", err)
	}
	defer again.Close()
	list, err := again.Upstreams()
	if err != nil || len(list) != 1 || list[0].ID != "a" {
		t.Errorf("重新打开后应读到原来的上游，实际 %+v（%v）", list, err)
	}
}

func TestUpstreams(t *testing.T) {
	st := openTest(t)

	t.Run("新增，按先后排列", func(t *testing.T) {
		a, err := st.InsertUpstream(ups("a", "http://a:11434"))
		if err != nil {
			t.Fatalf("InsertUpstream() 报错: %v", err)
		}
		b, err := st.InsertUpstream(ups("b", "http://b:11434"))
		if err != nil {
			t.Fatalf("InsertUpstream() 报错: %v", err)
		}
		for _, u := range []Upstream{a, b} {
			if u.CreatedAt.IsZero() || u.UpdatedAt.IsZero() || !u.CreatedAt.Equal(u.UpdatedAt) {
				t.Errorf("新增时应记下创建和修改的时间，实际 %+v", u)
			}
		}
		list, err := st.Upstreams()
		if err != nil {
			t.Fatalf("Upstreams() 报错: %v", err)
		}
		var got []upstream.Upstream
		for _, u := range list {
			got = append(got, u.Upstream)
		}
		if want := []upstream.Upstream{ups("a", "http://a:11434"), ups("b", "http://b:11434")}; !reflect.DeepEqual(got, want) {
			t.Errorf("上游 = %+v，期望 %+v", got, want)
		}
	})

	t.Run("id 不能重复", func(t *testing.T) {
		_, err := st.InsertUpstream(ups("a", "http://another:11434"))
		if !errors.Is(err, ErrConflict) {
			t.Errorf("重复的 id 应报 ErrConflict，实际: %v", err)
		}
	})

	t.Run("修改", func(t *testing.T) {
		before, _ := st.Upstreams()
		changed := upstream.Upstream{ID: "a", Name: "改名了", Type: upstream.TypeOllama, BaseURL: "http://new:11434"}
		got, err := st.UpdateUpstream(changed)
		if err != nil {
			t.Fatalf("UpdateUpstream() 报错: %v", err)
		}
		if got.Upstream != changed {
			t.Errorf("应返回改后的定义，实际 %+v", got.Upstream)
		}
		if !got.CreatedAt.Equal(before[0].CreatedAt) || got.UpdatedAt.Before(before[0].UpdatedAt) {
			t.Errorf("创建时间不应变、修改时间不应倒退，实际创建 %v 修改 %v（原来 %v）", got.CreatedAt, got.UpdatedAt, before[0].UpdatedAt)
		}
		list, _ := st.Upstreams()
		if list[0].Name != "改名了" || list[0].BaseURL != "http://new:11434" {
			t.Errorf("修改没有存下来: %+v", list[0])
		}
	})

	t.Run("修改不存在的", func(t *testing.T) {
		_, err := st.UpdateUpstream(ups("ghost", "http://x:1"))
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("应报 ErrNotFound，实际: %v", err)
		}
	})

	t.Run("删除，其余的顺序不变", func(t *testing.T) {
		if _, err := st.InsertUpstream(ups("c", "http://c:11434")); err != nil {
			t.Fatalf("InsertUpstream() 报错: %v", err)
		}
		if err := st.DeleteUpstream("a"); err != nil {
			t.Fatalf("DeleteUpstream() 报错: %v", err)
		}
		list, _ := st.Upstreams()
		if len(list) != 2 || list[0].ID != "b" || list[1].ID != "c" {
			t.Errorf("删除后应剩 b、c，顺序不变，实际 %+v", list)
		}
		if err := st.DeleteUpstream("a"); !errors.Is(err, ErrNotFound) {
			t.Errorf("再删一次应报 ErrNotFound，实际: %v", err)
		}
	})
}

func TestUsers(t *testing.T) {
	st := openTest(t)
	alice := auth.User{Username: "alice", PasswordHash: "$2a$04$first"}

	if got, err := st.InsertUser(alice); err != nil || got.User != alice || got.CreatedAt.IsZero() {
		t.Fatalf("InsertUser() = %+v（%v）", got, err)
	}
	if _, err := st.InsertUser(alice); !errors.Is(err, ErrConflict) {
		t.Errorf("重复的账号名应报 ErrConflict，实际: %v", err)
	}

	changed := auth.User{Username: "alice", PasswordHash: "$2a$04$second"}
	time.Sleep(5 * time.Millisecond)
	got, err := st.UpdateUser(changed)
	if err != nil {
		t.Fatalf("UpdateUser() 报错: %v", err)
	}
	if got.PasswordHash != "$2a$04$second" || !got.UpdatedAt.After(got.CreatedAt) {
		t.Errorf("应返回改后的账号和新的修改时间，实际 %+v", got)
	}
	if _, err := st.UpdateUser(auth.User{Username: "ghost", PasswordHash: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("修改不存在的账号应报 ErrNotFound，实际: %v", err)
	}

	// 命令行用的：没有就建，有就改密码
	bob, err := st.UpsertUser(auth.User{Username: "bob", PasswordHash: "$2a$04$one"})
	if err != nil || bob.CreatedAt.IsZero() {
		t.Fatalf("UpsertUser() 新增 = %+v（%v）", bob, err)
	}
	time.Sleep(5 * time.Millisecond)
	bob2, err := st.UpsertUser(auth.User{Username: "bob", PasswordHash: "$2a$04$two"})
	if err != nil {
		t.Fatalf("UpsertUser() 报错: %v", err)
	}
	if bob2.PasswordHash != "$2a$04$two" || !bob2.CreatedAt.Equal(bob.CreatedAt) || !bob2.UpdatedAt.After(bob.CreatedAt) {
		t.Errorf("已存在的账号应只改密码和修改时间，实际 %+v（原来 %+v）", bob2, bob)
	}

	list, _ := st.Users()
	if len(list) != 2 || list[0].Username != "alice" || list[1].Username != "bob" || list[0].PasswordHash != "$2a$04$second" {
		t.Errorf("账号 = %+v", list)
	}
	if err := st.DeleteUser("bob"); err != nil {
		t.Fatalf("DeleteUser() 报错: %v", err)
	}
	if err := st.DeleteUser("bob"); !errors.Is(err, ErrNotFound) {
		t.Errorf("再删一次应报 ErrNotFound，实际: %v", err)
	}
	if list, _ := st.Users(); len(list) != 1 {
		t.Errorf("删除后应剩 1 个账号，实际 %+v", list)
	}
}

// FindUser 按账号名找一个账号：没有时 ok 为 false，不报错。
func TestFindUser(t *testing.T) {
	st := openTest(t)

	if u, ok, err := st.FindUser("alice"); ok || err != nil || u != (User{}) {
		t.Errorf("没有这个账号时应 ok=false，实际 %+v（存在: %v，%v）", u, ok, err)
	}
	if _, err := st.InsertUser(auth.User{Username: "alice", PasswordHash: "hash"}); err != nil {
		t.Fatalf("InsertUser() 报错: %v", err)
	}
	u, ok, err := st.FindUser("alice")
	if !ok || err != nil || u.Username != "alice" || u.PasswordHash != "hash" || u.CreatedAt.IsZero() {
		t.Errorf("FindUser() = %+v（存在: %v，%v）", u, ok, err)
	}
	// 关掉数据库之后报错，不说成「没有」
	_ = st.Close()
	if _, ok, err := st.FindUser("alice"); ok || err == nil {
		t.Errorf("数据库打不开时应报错，实际存在: %v，%v", ok, err)
	}
}

func TestAPIKeys(t *testing.T) {
	st := openTest(t)
	laptop := auth.APIKey{Name: "laptop", KeyHash: "aa"}

	first, err := st.InsertAPIKey(laptop)
	if err != nil || first.ID == 0 || first.APIKey != laptop || first.CreatedAt.IsZero() {
		t.Fatalf("InsertAPIKey() = %+v（%v）", first, err)
	}
	if _, err := st.InsertAPIKey(laptop); !errors.Is(err, ErrConflict) {
		t.Errorf("重复的密钥名应报 ErrConflict，实际: %v", err)
	}
	second, err := st.InsertAPIKey(auth.APIKey{Name: "ci", KeyHash: "bb"})
	if err != nil {
		t.Fatalf("InsertAPIKey() 报错: %v", err)
	}
	if second.ID == first.ID {
		t.Errorf("两个密钥的 id 不应相同: %d", first.ID)
	}

	if err := st.DeleteAPIKey(first.ID); err != nil {
		t.Fatalf("DeleteAPIKey() 报错: %v", err)
	}
	if err := st.DeleteAPIKey(first.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("再删一次应报 ErrNotFound，实际: %v", err)
	}
	// 删掉一个之后，它的名字可以再用
	if _, err := st.InsertAPIKey(laptop); err != nil {
		t.Errorf("删掉之后名字应能再用，实际: %v", err)
	}
	list, _ := st.APIKeys()
	if len(list) != 2 || list[0].Name != "ci" || list[1].Name != "laptop" || list[0].KeyHash != "bb" {
		t.Errorf("密钥 = %+v", list)
	}
}

func TestTransform(t *testing.T) {
	st := openTest(t)

	// 什么都没改写时是两个空的映射，不是 nil：调用方可以放心地往里写
	cfg, err := st.Transform()
	if err != nil {
		t.Fatalf("Transform() 报错: %v", err)
	}
	if cfg.Families == nil || cfg.Rules == nil || len(cfg.Families) != 0 || len(cfg.Rules) != 0 {
		t.Errorf("初始应为空的覆盖，实际 %+v", cfg)
	}

	if err := st.PutRuleOverride("merge-same-role", transform.RuleConfig{Models: []string{"acme*"}}); err != nil {
		t.Fatalf("PutRuleOverride() 报错: %v", err)
	}
	if err := st.PutRuleOverride("merge-same-role", transform.RuleConfig{Disabled: true, Except: []string{"x", "y"}}); err != nil {
		t.Fatalf("PutRuleOverride() 报错: %v", err)
	}
	if err := st.PutRuleOverride("system-first", transform.RuleConfig{Disabled: true}); err != nil {
		t.Fatalf("PutRuleOverride() 报错: %v", err)
	}
	if err := st.PutFamilyModels("qwen", []string{"my-qwen*"}); err != nil {
		t.Fatalf("PutFamilyModels() 报错: %v", err)
	}
	if err := st.PutFamilyModels("qwen", []string{"a*", "b*"}); err != nil {
		t.Fatalf("PutFamilyModels() 报错: %v", err)
	}
	if err := st.PutFamilyModels("gemma", nil); err != nil {
		t.Fatalf("PutFamilyModels() 报错: %v", err)
	}

	cfg, err = st.Transform()
	if err != nil {
		t.Fatalf("Transform() 报错: %v", err)
	}
	want := transform.Config{
		Families: map[string][]string{"qwen": {"a*", "b*"}, "gemma": []string{}},
		Rules: map[string]transform.RuleConfig{
			"merge-same-role": {Disabled: true, Models: []string{}, Except: []string{"x", "y"}},
			"system-first":    {Disabled: true, Models: []string{}, Except: []string{}},
		},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("覆盖 = %+v\n期望 %+v", cfg, want)
	}

	// 恢复默认就是把那两行删掉；已经没有这一行时再删也不算错
	if err := st.DeleteRuleOverride("system-first"); err != nil {
		t.Fatalf("DeleteRuleOverride() 报错: %v", err)
	}
	if err := st.DeleteFamilyModels("gemma"); err != nil {
		t.Fatalf("DeleteFamilyModels() 报错: %v", err)
	}
	cfg, err = st.Transform()
	if err != nil {
		t.Fatalf("Transform() 报错: %v", err)
	}
	want = transform.Config{
		Families: map[string][]string{"qwen": {"a*", "b*"}},
		Rules: map[string]transform.RuleConfig{
			"merge-same-role": {Disabled: true, Models: []string{}, Except: []string{"x", "y"}},
		},
	}
	if !reflect.DeepEqual(cfg, want) {
		t.Errorf("恢复默认之后覆盖 = %+v\n期望 %+v", cfg, want)
	}
	if err := st.DeleteRuleOverride("system-first"); err != nil {
		t.Errorf("再删一次已经没有的规则不应报错，实际: %v", err)
	}
	if err := st.DeleteFamilyModels("没有这个家族"); err != nil {
		t.Errorf("删一个不存在的家族不应报错，实际: %v", err)
	}
}

func TestSettings(t *testing.T) {
	st := openTest(t)

	if _, ok, err := st.Setting("nothing"); ok || err != nil {
		t.Errorf("没有的设置项应 ok=false，实际 ok=%v err=%v", ok, err)
	}
	if err := st.PutSetting("k", "一"); err != nil {
		t.Fatalf("PutSetting() 报错: %v", err)
	}
	if err := st.PutSetting("k", "二"); err != nil {
		t.Fatalf("PutSetting() 报错: %v", err)
	}
	if got, ok, err := st.Setting("k"); got != "二" || !ok || err != nil {
		t.Errorf("再次写入应覆盖，实际 %q ok=%v err=%v", got, ok, err)
	}
	if err := st.DeleteSetting("k"); err != nil {
		t.Fatalf("DeleteSetting() 报错: %v", err)
	}
	if _, ok, _ := st.Setting("k"); ok {
		t.Error("删除后不应再读到")
	}
	if err := st.DeleteSetting("k"); err != nil {
		t.Errorf("删除不存在的设置项不应报错，实际: %v", err)
	}
}

// 读出来的列表一律是空列表，不是 nil。存的内容读不出来时返回错误：不悄悄把一份名单换成空的。
func TestDecodeList(t *testing.T) {
	for text, want := range map[string][]string{`["a","b"]`: {"a", "b"}, `[]`: {}, ``: {}, `null`: {}} {
		got, err := decodeList(text)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("decodeList(%q) = %#v（%v），期望 %#v", text, got, err, want)
		}
	}
	for _, text := range []string{`not json`, `[1, 2]`, `{"a":1}`, `["a",`} {
		if _, err := decodeList(text); err == nil {
			t.Errorf("decodeList(%q) 读不出来，应报错", text)
		}
	}
	// nil 存进去再读出来也是空列表，两种「没有」不分家
	if got, err := decodeList(encodeList(nil)); err != nil || got == nil || len(got) != 0 {
		t.Errorf("encodeList(nil) 再读出来应是空列表，实际 %#v（%v）", got, err)
	}
}

// 数据库里存的名单坏了（比如有人手工改过）：读的时候报错并指出是哪一条，不把它当成空名单。
func TestTransform_RejectsCorruptLists(t *testing.T) {
	st := openTest(t)
	if err := st.PutRuleOverride("merge-same-role", transform.RuleConfig{Except: []string{"x"}}); err != nil {
		t.Fatalf("PutRuleOverride() 报错: %v", err)
	}
	if _, err := st.db.Exec(`UPDATE rule_overrides SET except_models = '不是列表' WHERE rule_id = 'merge-same-role'`); err != nil {
		t.Fatalf("改坏数据: %v", err)
	}
	if _, err := st.Transform(); err == nil || !strings.Contains(err.Error(), "merge-same-role") || !strings.Contains(err.Error(), "排除的模型") {
		t.Errorf("排除的名单坏了应报错并指出是哪条规则，实际: %v", err)
	}

	if err := st.PutFamilyModels("qwen", []string{"a*"}); err != nil {
		t.Fatalf("PutFamilyModels() 报错: %v", err)
	}
	if _, err := st.db.Exec(`UPDATE rule_overrides SET except_models = '[]'`); err != nil {
		t.Fatalf("修好规则: %v", err)
	}
	if _, err := st.db.Exec(`UPDATE family_overrides SET models = '{"a":1}' WHERE family_id = 'qwen'`); err != nil {
		t.Fatalf("改坏数据: %v", err)
	}
	if _, err := st.Transform(); err == nil || !strings.Contains(err.Error(), "qwen") {
		t.Errorf("家族名下的模型坏了应报错并指出是哪个家族，实际: %v", err)
	}
}

// 新建的数据库文件和它所在的目录只有本人能进、能读：里面有登录密码的哈希。
// 已经存在的目录和文件不动它们的权限，由部署的人决定。
func TestOpen_NewFilesArePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上不检查文件权限")
	}
	dir := filepath.Join(t.TempDir(), "private")
	path := filepath.Join(dir, "gw.db")
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open() 报错: %v", err)
	}
	defer st.Close()
	if err := st.PutSetting("k", "v"); err != nil {
		t.Fatalf("PutSetting() 报错: %v", err)
	}
	wantPerm := map[string]os.FileMode{dir: 0o700, path: 0o600, path + "-wal": 0o600, path + "-shm": 0o600}
	for p, want := range wantPerm {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("应存在 %s: %v", p, err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s 的权限 = %o，期望 %o（只有本人可用）", p, got, want)
		}
	}

	// 事先建好的目录和文件：权限原样保留
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatalf("准备目录: %v", err)
	}
	loose := filepath.Join(shared, "loose.db")
	if err := os.WriteFile(loose, nil, 0o644); err != nil {
		t.Fatalf("准备文件: %v", err)
	}
	shared2, err := Open(loose)
	if err != nil {
		t.Fatalf("打开已有的文件不应报错: %v", err)
	}
	defer shared2.Close()
	if info, err := os.Stat(loose); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("已有文件的权限不应被改动，实际 %v（%v）", info, err)
	}
	if info, err := os.Stat(shared); err != nil || info.Mode().Perm() != 0o755 {
		t.Errorf("已有目录的权限不应被改动，实际 %v（%v）", info, err)
	}
}

func TestOpen_FailsCleanlyOnUnwritableLocation(t *testing.T) {
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, []byte("x"), 0o644); err != nil {
		t.Fatalf("准备: %v", err)
	}
	// 路径里有一段是普通文件：目录建不出来，要报错而不是悄悄写到别处
	if _, err := Open(filepath.Join(blocked, "sub", "gw.db")); err == nil {
		t.Error("建不出目录时应报错")
	}
}
