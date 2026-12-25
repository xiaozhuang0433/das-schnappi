// Package auth 负责控制台的登录和调用密钥：账号校验、会话、失败次数的限制，以及密钥的生成与校验。
package auth

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

const (
	// SessionTTL 是会话的有效期。每次使用都会顺延，所以只要一直在用就不需要重新登录。
	SessionTTL = 7 * 24 * time.Hour
	// MinPasswordLen 是密码的最短长度（按字符数算）。
	MinPasswordLen = 6
	// MaxPasswordLen 是密码的最长长度（按字节算）：bcrypt 只看前 72 字节，再长也没有意义。
	MaxPasswordLen = 72
)

// 登录失败的原因。
var (
	// ErrInvalidCredentials 表示账号不存在或密码不对。两种情况对外是同一个错误。
	ErrInvalidCredentials = errors.New("账号或密码错误")
	// ErrTooManyAttempts 表示短时间内失败次数太多，暂时拒绝登录。
	ErrTooManyAttempts = errors.New("尝试次数过多，请 15 分钟后再试")
)

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9_.@-]{1,64}$`)

// dummyHash 在账号不存在时拿来比较：让「账号不存在」和「密码不对」耗时一样，
// 外部就没法通过响应时间判断某个账号是否存在。
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("das-schnappi 占位密码"), bcrypt.DefaultCost)

// User 是一个可以登录控制台的账号。
type User struct {
	Username string
	// PasswordHash 是密码的 bcrypt 哈希。密码本身不保存，也没法从这里反查出来。
	PasswordHash string
}

// Manager 校验账号密码，并管理登录会话。
//
// 账号存在数据库里，在控制台里改完立即生效：改了之后调用 ReplaceUsers 换成新的一组，Manager 本身还是同一个，
// 已经登录的会话不受影响。
type Manager struct {
	mu       sync.RWMutex
	users    map[string]User
	sessions sessionStore
	limiter  loginLimiter
	// now 返回当前时间，测试里可以替换
	now func() time.Time
}

// New 校验账号并建立管理器；有问题时返回错误，指出是哪一个账号。没有账号时不启用登录。
func New(users []User) (*Manager, error) {
	m := &Manager{now: time.Now}
	if err := m.load(users); err != nil {
		return nil, err
	}
	return m, nil
}

// ReplaceUsers 换成另一组账号（在控制台里改了之后）。新的一组有问题时什么都不改，返回错误。
// 被删掉的账号，它还没过期的会话随之失效。
func (m *Manager) ReplaceUsers(users []User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.load(users)
}

// load 记下一组账号。调用方必须已加锁。
func (m *Manager) load(users []User) error {
	next := make(map[string]User, len(users))
	for i, u := range users {
		if err := ValidateUsername(u.Username); err != nil {
			return fmt.Errorf("第 %d 个账号（username %q）: %w", i+1, u.Username, err)
		}
		if _, err := bcrypt.Cost([]byte(u.PasswordHash)); err != nil {
			return fmt.Errorf("第 %d 个账号（username %q）: passwordHash 不是合法的 bcrypt 哈希", i+1, u.Username)
		}
		if _, dup := next[u.Username]; dup {
			return fmt.Errorf("username %q 重复", u.Username)
		}
		next[u.Username] = u
	}
	m.users = next
	return nil
}

// Enabled 报告是否启用了登录：有至少一个账号才算启用。
func (m *Manager) Enabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.users) > 0
}

// Usernames 返回全部账号名，按字母顺序。
func (m *Manager) Usernames() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.users))
	for name := range m.users {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// Login 校验账号密码，成功时返回新会话的令牌。
// client 是发起登录的一方（比如 IP），和账号一起用来统计失败次数。
func (m *Manager) Login(username, password, client string) (string, error) {
	if err := m.Verify(username, password, client); err != nil {
		return "", err
	}
	return m.sessions.create(username, m.now()), nil
}

// Verify 只校验账号密码，不建立会话。改密码时用来确认旧密码，失败次数的限制和登录一样。
func (m *Manager) Verify(username, password, client string) error {
	now := m.now()
	if m.limiter.blocked(client, username, now) {
		return ErrTooManyAttempts
	}

	m.mu.RLock()
	user, known := m.users[username]
	m.mu.RUnlock()
	hash := dummyHash
	if known {
		hash = []byte(user.PasswordHash)
	}
	// 账号不存在时也照样比较一遍，见 dummyHash 的说明
	if len(password) > MaxPasswordLen || bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil {
		m.limiter.recordFailure(client, username, now)
		return ErrInvalidCredentials
	}
	m.limiter.reset(client, username)
	return nil
}

// Lookup 返回令牌对应的账号。令牌无效或会话已过期时 ok 为 false；会话有效时顺延它的有效期。
func (m *Manager) Lookup(token string) (username string, ok bool) {
	username, ok = m.sessions.lookup(token, m.now())
	if !ok {
		return "", false
	}
	// 账号被删之后，它还没过期的会话也不能再用
	m.mu.RLock()
	_, exists := m.users[username]
	m.mu.RUnlock()
	if !exists {
		m.sessions.remove(token)
		return "", false
	}
	return username, true
}

// RevokeUser 让一个账号已经登录的会话全部失效，令牌为 keep 的那一个除外（keep 为空时一个不留）。
// 改了这个账号的密码之后用它：改密码常常是因为密码落到了别人手里，对方手里已经登录的会话也要一并作废。
func (m *Manager) RevokeUser(username, keep string) {
	m.sessions.revokeUser(username, keep)
}

// CanTry 报告这个来源现在能不能尝试一项要防暴力破解的操作（初始化网关、改密码等）。
// action 说明是哪一项，比如 "setup"。
func (m *Manager) CanTry(client, action string) bool {
	return !m.limiter.blocked(client, action, m.now())
}

// FailAttempt 记一次失败，之后达到次数就会被 CanTry 拒绝。
func (m *Manager) FailAttempt(client, action string) {
	m.limiter.recordFailure(client, action, m.now())
}

// ClearAttempts 在成功之后清掉这个来源的失败记录。
func (m *Manager) ClearAttempts(client, action string) {
	m.limiter.reset(client, action)
}

// Logout 让令牌对应的会话立即失效。
func (m *Manager) Logout(token string) {
	m.sessions.remove(token)
}

// ValidateUsername 检查账号名的写法要求，不满足时返回给使用者看的说明。
func ValidateUsername(username string) error {
	if !usernamePattern.MatchString(username) {
		return errors.New("账号只能由字母、数字、. _ @ - 组成，长度 1 到 64 个字符")
	}
	return nil
}

// ValidatePassword 检查密码的长度要求，不满足时返回给使用者看的说明。
func ValidatePassword(password string) error {
	if utf8.RuneCountInString(password) < MinPasswordLen {
		return fmt.Errorf("密码至少 %d 个字符", MinPasswordLen)
	}
	if len(password) > MaxPasswordLen {
		return fmt.Errorf("密码不能超过 %d 个字节", MaxPasswordLen)
	}
	return nil
}
