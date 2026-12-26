package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"
)

// APIKeyPrefix 是调用密钥的前缀：一眼能认出是 das-schnappi 的密钥，密钥扫描工具也认得出来。
const APIKeyPrefix = "sk-"

// MaxKeyName 是密钥名称的长度上限（按字符数算）。
const MaxKeyName = 64

// APIKey 是调用方访问数据面接口（对话、向量）用的密钥。
// 保存的只是它的哈希，不是密钥本身：数据库文件被读走时，里面的内容不能直接拿去用。
type APIKey struct {
	// Name 说明这个密钥给谁、做什么用，出现在访问日志里。
	Name string
	// KeyHash 是密钥的 SHA-256 哈希（十六进制），由 NewAPIKey 生成。
	KeyHash string
}

// Keys 是全部调用密钥。
//
// 密钥存在数据库里，在控制台里改完立即生效：改了之后调用 Replace 换成新的一组，Keys 本身还是同一个。
type Keys struct {
	mu sync.RWMutex
	// entries 是按名称排好序的密钥
	entries []keyEntry
	// dummy 在密钥对不上任何一个时拿来比较，让耗时和密钥正确时接近。
	dummy []byte
}

type keyEntry struct {
	name string
	hash []byte
}

// NewKeys 校验密钥并建立索引；有问题时返回错误，指出是哪一个。一个密钥都没有是合法的，表示不校验。
func NewKeys(keys []APIKey) (*Keys, error) {
	k := &Keys{dummy: hashKey("das-schnappi 占位密钥")}
	if err := k.load(keys); err != nil {
		return nil, err
	}
	return k, nil
}

// Replace 换成另一组密钥（在控制台里增删之后）。新的一组有问题时什么都不改，返回错误。
// 换完立即生效：被删掉的密钥，之后的请求一律算密钥不对。
func (k *Keys) Replace(keys []APIKey) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.load(keys)
}

// ValidateKeyName 检查密钥名称的写法要求，返回去掉两头空白之后的名称；不满足时返回给使用者看的说明。
func ValidateKeyName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("密钥名称不能为空")
	}
	if utf8.RuneCountInString(name) > MaxKeyName {
		return "", fmt.Errorf("密钥名称不能超过 %d 个字符", MaxKeyName)
	}
	return name, nil
}

// load 记下一组已经校验过的密钥。调用方必须已加锁。
func (k *Keys) load(keys []APIKey) error {
	seen := make(map[string]bool, len(keys))
	entries := make([]keyEntry, 0, len(keys))
	for i, key := range keys {
		name, err := ValidateKeyName(key.Name)
		if err != nil {
			return fmt.Errorf("第 %d 个密钥: %w", i+1, err)
		}
		if seen[name] {
			return fmt.Errorf("apiKeys: name %q 重复", name)
		}
		hash, err := hex.DecodeString(strings.TrimSpace(key.KeyHash))
		if err != nil || len(hash) != sha256.Size {
			return fmt.Errorf("第 %d 个密钥（name %q）: keyHash 不是合法的 SHA-256 哈希", i+1, name)
		}
		seen[name] = true
		entries = append(entries, keyEntry{name: name, hash: hash})
	}
	k.entries = entries
	return nil
}

// Enabled 报告是否启用了密钥校验：有至少一个密钥才算启用。k 为 nil 时表示没有启用。
func (k *Keys) Enabled() bool {
	if k == nil {
		return false
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	return len(k.entries) > 0
}

// Count 返回密钥的个数。
func (k *Keys) Count() int {
	if k == nil {
		return 0
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	return len(k.entries)
}

// Identify 返回密钥对应的名称；密钥为空或者对不上任何一个时 ok 为 false。
func (k *Keys) Identify(key string) (string, bool) {
	if key == "" || !k.Enabled() {
		return "", false
	}
	sum := hashKey(key)
	matched, name := subtle.ConstantTimeCompare(sum, k.dummy) == 1, ""

	k.mu.RLock()
	defer k.mu.RUnlock()
	// 逐个比较、不提前返回：不让人从耗时里看出命中的是第几个密钥
	for _, entry := range k.entries {
		if subtle.ConstantTimeCompare(sum, entry.hash) == 1 {
			matched, name = true, entry.name
		}
	}
	return name, matched
}

// NewAPIKey 生成一个新的密钥，返回密钥本身（明文，只在这一次出现）和写进配置用的那一项。
func NewAPIKey(name string) (key string, cfg APIKey, err error) {
	var raw [24]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return "", APIKey{}, fmt.Errorf("生成随机数: %w", err)
	}
	key = APIKeyPrefix + hex.EncodeToString(raw[:])
	return key, APIKey{Name: strings.TrimSpace(name), KeyHash: hex.EncodeToString(hashKey(key))}, nil
}

func hashKey(key string) []byte {
	sum := sha256.Sum256([]byte(key))
	return sum[:]
}
