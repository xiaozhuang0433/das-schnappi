package auth

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const testPassword = "正确的密码"

// mustHash 生成一个测试用的密码哈希。用最低的计算成本，让测试跑得快。
func mustHash(t *testing.T, password string) string {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("生成密码哈希: %v", err)
	}
	return string(hash)
}

// newManagerWithClock 建一个只有一个账号（alice）的管理器，时间由测试控制：把 current 往后拨即可。
func newManagerWithClock(t *testing.T) (m *Manager, current *time.Time) {
	t.Helper()
	start := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	m, err := New(Config{Users: []User{{Username: "alice", PasswordHash: mustHash(t, testPassword)}}})
	if err != nil {
		t.Fatalf("New() 报错: %v", err)
	}
	m.now = func() time.Time { return start }
	return m, &start
}

func TestNew(t *testing.T) {
	hash := mustHash(t, testPassword)
	m, err := New(Config{Users: []User{
		{Username: "alice", PasswordHash: hash},
		{Username: "bob@example.com", PasswordHash: hash},
		{Username: "c-3po_1", PasswordHash: hash},
	}})
	if err != nil {
		t.Fatalf("New() 报错: %v", err)
	}
	if !m.Enabled() {
		t.Error("配置了账号就应当启用登录")
	}
	if len(m.users) != 3 {
		t.Errorf("应载入 3 个账号，实际 %d 个", len(m.users))
	}
}

func TestNew_NoUsersMeansDisabled(t *testing.T) {
	m, err := New(Config{})
	if err != nil {
		t.Fatalf("没有账号是合法配置，不应报错: %v", err)
	}
	if m.Enabled() {
		t.Error("没有账号时不启用登录")
	}
}

func TestNew_RejectsBadUsers(t *testing.T) {
	hash := mustHash(t, testPassword)
	tests := []struct {
		name string
		user User
		want string
	}{
		{"用户名为空", User{PasswordHash: hash}, "username"},
		{"用户名带空格", User{Username: "al ice", PasswordHash: hash}, "username"},
		{"用户名带斜杠", User{Username: "alice/x", PasswordHash: hash}, "username"},
		{"用户名过长", User{Username: strings.Repeat("a", 65), PasswordHash: hash}, "username"},
		{"哈希为空", User{Username: "alice"}, "passwordHash"},
		{"哈希是明文密码", User{Username: "alice", PasswordHash: testPassword}, "passwordHash"},
		{"哈希格式不对", User{Username: "alice", PasswordHash: "$2a$10$not-a-real-hash"}, "passwordHash"},
		{"哈希是别的算法", User{Username: "alice", PasswordHash: "$argon2id$v=19$m=65536,t=3,p=4$abc$def"}, "passwordHash"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(Config{Users: []User{tt.user}})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("错误应指出 %q 有问题，实际: %v", tt.want, err)
			}
		})
	}
}

func TestNew_RejectsDuplicateUsername(t *testing.T) {
	hash := mustHash(t, testPassword)
	_, err := New(Config{Users: []User{
		{Username: "alice", PasswordHash: hash},
		{Username: "alice", PasswordHash: hash},
	}})
	if err == nil || !strings.Contains(err.Error(), `"alice" 重复`) {
		t.Fatalf("用户名重复应报错并指出是谁，实际: %v", err)
	}
}

func TestNew_ErrorPointsToTheBadEntry(t *testing.T) {
	hash := mustHash(t, testPassword)
	_, err := New(Config{Users: []User{
		{Username: "alice", PasswordHash: hash},
		{Username: "bob", PasswordHash: "oops"},
	}})
	if err == nil || !strings.Contains(err.Error(), "第 2 个") || !strings.Contains(err.Error(), `"bob"`) {
		t.Fatalf("错误应指出第几个、哪个账号有问题，实际: %v", err)
	}
}

func TestLogin_Success(t *testing.T) {
	m, _ := newManagerWithClock(t)

	token, err := m.Login("alice", testPassword, "10.0.0.1")

	if err != nil {
		t.Fatalf("Login() 报错: %v", err)
	}
	if len(token) < 20 {
		t.Errorf("令牌应足够长，实际 %q", token)
	}
	if username, ok := m.Lookup(token); !ok || username != "alice" {
		t.Errorf("用令牌应查到 alice，实际 %q, %v", username, ok)
	}

	// 每次登录是一个新的会话
	another, _ := m.Login("alice", testPassword, "10.0.0.1")
	if another == token {
		t.Error("两次登录的令牌不应相同")
	}
	if n := len(m.sessions.sessions); n != 2 {
		t.Errorf("应有 2 个会话，实际 %d 个", n)
	}
}

func TestLogin_RejectsWrongCredentials(t *testing.T) {
	m, _ := newManagerWithClock(t)

	tests := map[string]struct{ username, password string }{
		"密码不对":    {"alice", "错误的密码"},
		"账号不存在":   {"nobody", testPassword},
		"账号和密码都空": {"", ""},
		"密码超长":    {"alice", strings.Repeat("a", MaxPasswordLen+1)},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			token, err := m.Login(tt.username, tt.password, "10.0.0.1")
			if !errors.Is(err, ErrInvalidCredentials) {
				t.Fatalf("应返回 ErrInvalidCredentials，实际: %v", err)
			}
			if token != "" {
				t.Errorf("失败时不应返回令牌，实际 %q", token)
			}
		})
	}
	if n := len(m.sessions.sessions); n != 0 {
		t.Errorf("登录失败不应产生会话，实际有 %d 个", n)
	}
}

func TestLogin_LocksOutAfterRepeatedFailures(t *testing.T) {
	m, current := newManagerWithClock(t)

	for i := 0; i < loginMaxFailures; i++ {
		if _, err := m.Login("alice", "错误的密码", "10.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("第 %d 次失败应返回 ErrInvalidCredentials，实际: %v", i+1, err)
		}
	}

	// 失败满额之后，密码对了也进不来
	if _, err := m.Login("alice", testPassword, "10.0.0.1"); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("失败次数达到上限后应返回 ErrTooManyAttempts，实际: %v", err)
	}

	// 换一个来源不受影响
	if _, err := m.Login("alice", testPassword, "10.0.0.2"); err != nil {
		t.Errorf("别的来源不应被连坐，实际: %v", err)
	}
	// 同一个来源、别的账号也不受影响
	if _, err := m.Login("bob", testPassword, "10.0.0.1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("同一个来源对别的账号应照常返回密码错误，实际: %v", err)
	}

	// 最早的失败滑出窗口后解禁
	*current = current.Add(loginWindow + time.Second)
	if _, err := m.Login("alice", testPassword, "10.0.0.1"); err != nil {
		t.Fatalf("过了窗口应能重新登录，实际: %v", err)
	}
}

func TestLogin_FailuresExpireGradually(t *testing.T) {
	m, current := newManagerWithClock(t)
	client := "10.0.0.1"

	for i := 0; i < loginMaxFailures; i++ {
		_, _ = m.Login("alice", "错误的密码", client)
		*current = current.Add(time.Minute)
	}
	if _, err := m.Login("alice", "错误的密码", client); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("窗口内失败 %d 次后应拒绝登录，实际: %v", loginMaxFailures, err)
	}

	// 现在是第 5 分钟。再过 11 分钟到第 16 分钟：最早那次失败（第 0 分钟）已经出了 15 分钟的窗口，又允许试一次
	*current = current.Add(11 * time.Minute)
	if _, err := m.Login("alice", "错误的密码", client); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("最早的失败滑出窗口后应允许再试一次，实际: %v", err)
	}
	// 这次失败之后窗口里已经有 4 次，再错一次又满了，之后密码对了也进不来
	if _, err := m.Login("alice", "错误的密码", client); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("第 4 次失败还没满额，应照常返回密码错误，实际: %v", err)
	}
	if _, err := m.Login("alice", testPassword, client); !errors.Is(err, ErrTooManyAttempts) {
		t.Fatalf("再次失败满额后应继续拒绝，实际: %v", err)
	}
}

func TestLogin_SuccessClearsFailures(t *testing.T) {
	m, current := newManagerWithClock(t)
	client := "10.0.0.1"
	for i := 0; i < loginMaxFailures-1; i++ {
		_, _ = m.Login("alice", "错误的密码", client)
	}
	if _, err := m.Login("alice", testPassword, client); err != nil {
		t.Fatalf("登录: %v", err)
	}
	// 登录成功后之前的失败记录清零，再错 max-1 次仍然不会被锁
	for i := 0; i < loginMaxFailures-1; i++ {
		_, _ = m.Login("bob", "错误的密码", client)
		_ = current
	}
	if _, err := m.Login("alice", "错误的密码", client); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("登录成功应清掉这个账号的失败记录，实际: %v", err)
	}
}

func TestSession_StaysAliveWhileInUse(t *testing.T) {
	m, current := newManagerWithClock(t)
	token, err := m.Login("alice", testPassword, "10.0.0.1")
	if err != nil {
		t.Fatalf("登录: %v", err)
	}

	// 每次使用都会顺延 7 天：只要隔的时间不到 7 天就一直有效
	for i := 0; i < 30; i++ {
		*current = current.Add(6 * 24 * time.Hour)
		if _, ok := m.Lookup(token); !ok {
			t.Fatalf("第 %d 次使用时会话已失效，但距离上次使用只有 6 天", i+1)
		}
	}

	// 之后 8 天没有使用，会话过期
	*current = current.Add(8 * 24 * time.Hour)
	if _, ok := m.Lookup(token); ok {
		t.Error("超过 7 天没有使用，会话应失效")
	}
	// 过期的会话会被清掉
	if n := len(m.sessions.sessions); n != 0 {
		t.Errorf("过期的会话应被清理，实际还剩 %d 个", n)
	}
}

func TestSession_ExactlyAtDeadline(t *testing.T) {
	m, current := newManagerWithClock(t)
	token, _ := m.Login("alice", testPassword, "10.0.0.1")

	*current = current.Add(SessionTTL - time.Second)
	if _, ok := m.Lookup(token); !ok {
		t.Error("到期前一刻应仍然有效")
	}
	*current = current.Add(SessionTTL + time.Second)
	if _, ok := m.Lookup(token); ok {
		t.Error("到了到期时刻应失效")
	}
}

func TestLogout(t *testing.T) {
	m, _ := newManagerWithClock(t)
	token, _ := m.Login("alice", testPassword, "10.0.0.1")

	m.Logout(token)

	if _, ok := m.Lookup(token); ok {
		t.Error("退出后会话应立即失效")
	}
	m.Logout(token)    // 重复退出不应出错
	m.Logout("不存在的令牌") // 令牌不存在也不应出错
}

func TestLookup_EmptyOrUnknownToken(t *testing.T) {
	m, _ := newManagerWithClock(t)
	for _, token := range []string{"", "伪造的令牌"} {
		if _, ok := m.Lookup(token); ok {
			t.Errorf("令牌 %q 不应被认作有效会话", token)
		}
	}
}

func TestValidatePassword(t *testing.T) {
	tests := []struct {
		name     string
		password string
		ok       bool
	}{
		{"空密码", "", false},
		{"太短", "12345", false},
		{"刚好 6 个字符", "123456", true},
		{"6 个汉字", "密码六个字了呀", true},
		{"刚好 72 字节", strings.Repeat("a", 72), true},
		{"73 字节", strings.Repeat("a", 73), false},
		{"字数够但字节数超了", strings.Repeat("密", 25), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidatePassword(tt.password)
			if tt.ok && err != nil {
				t.Errorf("应通过，实际报错: %v", err)
			}
			if !tt.ok && err == nil {
				t.Error("应报错，实际通过了")
			}
		})
	}
}

// TestConcurrentAccess 在 -race 下检查会话和失败记录的并发安全。
func TestConcurrentAccess(t *testing.T) {
	m, _ := newManagerWithClock(t)
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			client := "10.0.0." + string(rune('1'+i%5))
			for j := 0; j < 10; j++ {
				if token, err := m.Login("alice", testPassword, client); err == nil {
					m.Lookup(token)
					m.Logout(token)
				}
				_, _ = m.Login("bob", "错误的密码", client)
			}
		}(i)
	}
	wg.Wait()
}
