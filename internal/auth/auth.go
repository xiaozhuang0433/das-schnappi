// Package auth 负责控制台的登录：账号校验、会话、登录失败次数的限制。
package auth

import (
	"errors"
	"fmt"
	"regexp"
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
	Username string `yaml:"username" json:"-"`
	// PasswordHash 是密码的 bcrypt 哈希，用 `schnappi passwd` 生成。
	PasswordHash string `yaml:"passwordHash" json:"-"`
}

// Config 是登录相关的配置。
type Config struct {
	// Users 是可以登录控制台的账号；为空表示不启用登录。
	Users []User `yaml:"users"`
}

// Manager 校验账号密码，并管理登录会话。
type Manager struct {
	users    map[string]User
	sessions sessionStore
	limiter  loginLimiter
	// now 返回当前时间，测试里可以替换
	now func() time.Time
}

// New 校验账号配置并建立管理器；配置有问题时返回错误，指出是哪一个账号。
func New(cfg Config) (*Manager, error) {
	m := &Manager{
		users: make(map[string]User, len(cfg.Users)),
		now:   time.Now,
	}
	for i, u := range cfg.Users {
		if err := validateUser(u); err != nil {
			return nil, fmt.Errorf("auth.users 第 %d 个账号（username %q）: %w", i+1, u.Username, err)
		}
		if _, dup := m.users[u.Username]; dup {
			return nil, fmt.Errorf("auth.users: username %q 重复", u.Username)
		}
		m.users[u.Username] = u
	}
	return m, nil
}

// Enabled 报告是否启用了登录：配置了至少一个账号才算启用。
func (m *Manager) Enabled() bool {
	return len(m.users) > 0
}

// Login 校验账号密码，成功时返回新会话的令牌。
// client 是发起登录的一方（比如 IP），和账号一起用来统计失败次数。
func (m *Manager) Login(username, password, client string) (string, error) {
	now := m.now()
	if m.limiter.blocked(client, username, now) {
		return "", ErrTooManyAttempts
	}

	user, known := m.users[username]
	hash := dummyHash
	if known {
		hash = []byte(user.PasswordHash)
	}
	// 账号不存在时也照样比较一遍，见 dummyHash 的说明
	if len(password) > MaxPasswordLen || bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil {
		m.limiter.recordFailure(client, username, now)
		return "", ErrInvalidCredentials
	}
	m.limiter.reset(client, username)
	return m.sessions.create(user.Username, now), nil
}

// Lookup 返回令牌对应的账号。令牌无效或会话已过期时 ok 为 false；会话有效时顺延它的有效期。
func (m *Manager) Lookup(token string) (username string, ok bool) {
	return m.sessions.lookup(token, m.now())
}

// Logout 让令牌对应的会话立即失效。
func (m *Manager) Logout(token string) {
	m.sessions.remove(token)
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

func validateUser(u User) error {
	if !usernamePattern.MatchString(u.Username) {
		return errors.New("username 只能由字母、数字、. _ @ - 组成，长度 1 到 64 个字符")
	}
	if _, err := bcrypt.Cost([]byte(u.PasswordHash)); err != nil {
		return errors.New("passwordHash 不是合法的 bcrypt 哈希（用 schnappi passwd 生成）")
	}
	return nil
}
