package auth

import (
	"crypto/rand"
	"sync"
	"time"
)

// session 是一次登录。
type session struct {
	username string
	expires  time.Time
}

// sessionStore 保存全部有效的会话，只存在内存里：网关重启后需要重新登录。
type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]session
}

// create 为账号新建一个会话，返回它的令牌。
func (s *sessionStore) create(username string, now time.Time) string {
	// 至少 128 位的随机串，当作令牌用
	token := rand.Text()

	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)
	if s.sessions == nil {
		s.sessions = make(map[string]session)
	}
	s.sessions[token] = session{username: username, expires: now.Add(SessionTTL)}
	return token
}

// lookup 返回令牌对应的账号；会话有效时顺延它的有效期。
func (s *sessionStore) lookup(token string, now time.Time) (string, bool) {
	if token == "" {
		return "", false
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[token]
	if !ok {
		return "", false
	}
	if !now.Before(sess.expires) {
		delete(s.sessions, token)
		return "", false
	}
	sess.expires = now.Add(SessionTTL)
	s.sessions[token] = sess
	return sess.username, true
}

// remove 删除一个会话；令牌不存在时什么都不做。
func (s *sessionStore) remove(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, token)
}

// revokeUser 让一个账号的会话全部失效，令牌为 keep 的那一个除外。
func (s *sessionStore) revokeUser(username, keep string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for token, sess := range s.sessions {
		if sess.username == username && token != keep {
			delete(s.sessions, token)
		}
	}
}

// pruneLocked 清掉已经过期的会话。调用方必须已加锁。
func (s *sessionStore) pruneLocked(now time.Time) {
	for token, sess := range s.sessions {
		if !now.Before(sess.expires) {
			delete(s.sessions, token)
		}
	}
}
