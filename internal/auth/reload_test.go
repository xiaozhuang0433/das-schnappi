package auth

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// 在控制台里增删账号之后：新账号马上能登录，被删的账号它还没过期的会话也失效，其余会话不受影响。
func TestReplaceUsers(t *testing.T) {
	hash := mustHash(t, testPassword)
	m, err := New([]User{{Username: "alice", PasswordHash: hash}, {Username: "bob", PasswordHash: hash}})
	if err != nil {
		t.Fatalf("New() 报错: %v", err)
	}
	aliceToken, _ := m.Login("alice", testPassword, "10.0.0.1")
	bobToken, _ := m.Login("bob", testPassword, "10.0.0.1")

	if err := m.ReplaceUsers([]User{{Username: "alice", PasswordHash: mustHash(t, "换过的密码")}, {Username: "carol", PasswordHash: hash}}); err != nil {
		t.Fatalf("ReplaceUsers() 报错: %v", err)
	}

	if _, ok := m.Lookup(aliceToken); !ok {
		t.Error("没有被删的账号，会话应当继续有效")
	}
	if _, ok := m.Lookup(bobToken); ok {
		t.Error("被删的账号，它的会话应当失效")
	}
	if _, err := m.Login("alice", testPassword, "10.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("换了密码之后旧密码不能再登录，实际: %v", err)
	}
	if _, err := m.Login("alice", "换过的密码", "10.0.0.1"); err != nil {
		t.Errorf("新密码应当能登录，实际: %v", err)
	}
	if _, err := m.Login("carol", testPassword, "10.0.0.1"); err != nil {
		t.Errorf("新加的账号应当能登录，实际: %v", err)
	}
	if got := m.Usernames(); !reflect.DeepEqual(got, []string{"alice", "carol"}) {
		t.Errorf("Usernames() = %v", got)
	}

	// 全部删掉：登录随之关闭
	if err := m.ReplaceUsers(nil); err != nil {
		t.Fatalf("ReplaceUsers(nil) 报错: %v", err)
	}
	if m.Enabled() || len(m.Usernames()) != 0 {
		t.Error("没有账号时不应启用登录")
	}
	if _, ok := m.Lookup(aliceToken); ok {
		t.Error("账号删掉之后它的会话也应当失效")
	}
}

// 换上的一组账号有问题时什么都不改。
func TestReplaceUsers_RejectsBadInput(t *testing.T) {
	hash := mustHash(t, testPassword)
	m, _ := New([]User{{Username: "alice", PasswordHash: hash}})

	if err := m.ReplaceUsers([]User{{Username: "alice", PasswordHash: hash}, {Username: "alice", PasswordHash: hash}}); err == nil {
		t.Fatal("重复的账号名应报错")
	}
	if err := m.ReplaceUsers([]User{{Username: "bad name", PasswordHash: hash}}); err == nil || !strings.Contains(err.Error(), `"bad name"`) {
		t.Fatalf("不合法的账号名应报错并指出是谁，实际: %v", err)
	}
	if got := m.Usernames(); !reflect.DeepEqual(got, []string{"alice"}) {
		t.Errorf("出错之后应保持原来的账号，实际 %v", got)
	}
	if _, err := m.Login("alice", testPassword, "10.0.0.1"); err != nil {
		t.Errorf("出错之后原来的账号应仍能登录，实际: %v", err)
	}
}

// Verify 只校验密码，不建立会话；猜错的次数和登录一样受限。
func TestVerify(t *testing.T) {
	m, _ := newManagerWithClock(t)

	if err := m.Verify("alice", "错的密码", "10.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("密码不对应返回 ErrInvalidCredentials，实际: %v", err)
	}
	if err := m.Verify("alice", testPassword, "10.0.0.1"); err != nil {
		t.Errorf("密码正确应通过，实际: %v", err)
	}
	if err := m.Verify("nobody", testPassword, "10.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("账号不存在应返回 ErrInvalidCredentials，实际: %v", err)
	}
	// 校验不建立会话：没有任何令牌是有效的
	if _, ok := m.Lookup("随便写的令牌"); ok {
		t.Error("Verify 不应建立会话")
	}
	for range loginMaxFailures {
		_ = m.Verify("alice", "错的密码", "10.0.0.1")
	}
	if err := m.Verify("alice", testPassword, "10.0.0.1"); !errors.Is(err, ErrTooManyAttempts) {
		t.Errorf("错满 %d 次之后即使密码对也应暂时拒绝，实际: %v", loginMaxFailures, err)
	}
}

// CanTry / FailAttempt / ClearAttempts 给登录之外的操作（初始化网关等）用同一套失败次数的限制。
func TestAttempts(t *testing.T) {
	m, current := newManagerWithClock(t)
	if !m.CanTry("10.0.0.9", "setup") {
		t.Fatal("一开始应当可以尝试")
	}
	for range loginMaxFailures {
		m.FailAttempt("10.0.0.9", "setup")
	}
	if m.CanTry("10.0.0.9", "setup") {
		t.Errorf("失败满 %d 次之后应当被拒绝", loginMaxFailures)
	}
	// 别的来源、别的操作不受影响
	if !m.CanTry("10.0.0.10", "setup") || !m.CanTry("10.0.0.9", "password") {
		t.Error("限制按来源和操作分开算")
	}
	m.ClearAttempts("10.0.0.9", "setup")
	if !m.CanTry("10.0.0.9", "setup") {
		t.Error("清掉失败记录之后应当可以再试")
	}

	// 过了时间窗口自动解禁
	for range loginMaxFailures {
		m.FailAttempt("10.0.0.9", "setup")
	}
	*current = current.Add(loginWindow + time.Minute)
	if !m.CanTry("10.0.0.9", "setup") {
		t.Error("过了窗口之后应当可以再试")
	}
}

// 改了密码之后让账号的会话失效：别的会话都不能再用了，可以留下指定的那一个；别的账号不受影响。
func TestRevokeUser(t *testing.T) {
	m, err := New([]User{{Username: "alice", PasswordHash: mustHash(t, testPassword)}, {Username: "bob", PasswordHash: mustHash(t, testPassword)}})
	if err != nil {
		t.Fatalf("New() 报错: %v", err)
	}
	aliceHere, _ := m.Login("alice", testPassword, "10.0.0.1")
	aliceElsewhere, _ := m.Login("alice", testPassword, "10.0.0.2")
	bobToken, _ := m.Login("bob", testPassword, "10.0.0.1")

	m.RevokeUser("alice", aliceHere)

	if _, ok := m.Lookup(aliceHere); !ok {
		t.Error("留下的那一个会话应当继续有效")
	}
	if _, ok := m.Lookup(aliceElsewhere); ok {
		t.Error("别的会话应当失效")
	}
	if _, ok := m.Lookup(bobToken); !ok {
		t.Error("别的账号的会话不应受影响")
	}

	// 一个都不留
	m.RevokeUser("alice", "")
	if _, ok := m.Lookup(aliceHere); ok {
		t.Error("keep 为空时这个账号的会话应当全部失效")
	}
	// 账号不存在时什么都不做，也不出错
	m.RevokeUser("nobody", "")
	if _, ok := m.Lookup(bobToken); !ok {
		t.Error("不存在的账号不应影响别人")
	}
}

// 在控制台里增删密钥之后马上生效：新密钥能用，删掉的那个不能再用了。
func TestKeys_Replace(t *testing.T) {
	laptop, cfgLaptop := newKey(t, "laptop")
	ci, cfgCI := newKey(t, "ci")
	keys, err := NewKeys([]APIKey{cfgLaptop, cfgCI})
	if err != nil {
		t.Fatalf("NewKeys() 报错: %v", err)
	}
	phone, cfgPhone := newKey(t, "phone")

	// 只留 laptop，再加 phone
	if err := keys.Replace([]APIKey{cfgLaptop, cfgPhone}); err != nil {
		t.Fatalf("Replace() 报错: %v", err)
	}
	if name, ok := keys.Identify(laptop); !ok || name != "laptop" {
		t.Errorf("留下的密钥应仍能识别，实际 %q, %v", name, ok)
	}
	if name, ok := keys.Identify(phone); !ok || name != "phone" {
		t.Errorf("新加的密钥应当马上能识别，实际 %q, %v", name, ok)
	}
	if _, ok := keys.Identify(ci); ok {
		t.Error("删掉的密钥不应当再认")
	}
	if keys.Count() != 2 {
		t.Errorf("Count() = %d，期望 2", keys.Count())
	}

	// 换上的一组有问题时什么都不改
	if err := keys.Replace([]APIKey{{Name: "bad", KeyHash: "oops"}}); err == nil {
		t.Fatal("不合法的一组应报错")
	}
	if name, ok := keys.Identify(phone); !ok || name != "phone" {
		t.Errorf("出错之后应保持原来的密钥，实际 %q, %v", name, ok)
	}

	// 全部删掉：校验随之关闭
	if err := keys.Replace(nil); err != nil {
		t.Fatalf("Replace(nil) 报错: %v", err)
	}
	if keys.Enabled() || keys.Count() != 0 {
		t.Error("没有密钥时不应启用校验")
	}
}
