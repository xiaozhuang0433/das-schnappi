package auth

import (
	"sync"
	"time"
)

const (
	// loginWindow 是统计登录失败的时间窗口。
	loginWindow = 15 * time.Minute
	// loginMaxFailures 是一个来源对同一个账号在窗口内允许的失败次数。
	loginMaxFailures = 5
)

// loginLimiter 统计登录失败：同一个来源对同一个账号，在 loginWindow 内失败满 loginMaxFailures 次之后，
// 要等最早的几次失败滑出窗口才能再试。它只存在内存里。
type loginLimiter struct {
	mu       sync.Mutex
	failures map[string][]time.Time
}

// blocked 报告这个来源现在能不能尝试登录这个账号。
func (l *loginLimiter) blocked(client, username string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.recentLocked(l.key(client, username), now)) >= loginMaxFailures
}

// recordFailure 记一次登录失败。
func (l *loginLimiter) recordFailure(client, username string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failures == nil {
		l.failures = make(map[string][]time.Time)
	}
	// 顺手清掉窗口外的记录，避免只增不减
	for key := range l.failures {
		if recent := l.recentLocked(key, now); len(recent) == 0 {
			delete(l.failures, key)
		}
	}
	key := l.key(client, username)
	l.failures[key] = append(l.recentLocked(key, now), now)
}

// reset 在登录成功后清掉这个来源对这个账号的失败记录。
func (l *loginLimiter) reset(client, username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.failures, l.key(client, username))
}

func (l *loginLimiter) key(client, username string) string {
	return client + "\x00" + username
}

// recentLocked 返回窗口内的失败记录。调用方必须已加锁。
func (l *loginLimiter) recentLocked(key string, now time.Time) []time.Time {
	var recent []time.Time
	for _, at := range l.failures[key] {
		if now.Sub(at) < loginWindow {
			recent = append(recent, at)
		}
	}
	return recent
}
