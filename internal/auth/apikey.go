package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"
)

// APIKeyPrefix 是调用密钥的前缀：一眼能认出是 das-schnappi 的密钥，密钥扫描工具也认得出来。
const APIKeyPrefix = "sk-"

// MaxKeyName 是密钥名称的长度上限（按字符数算）。
const MaxKeyName = 64

// APIKey 是调用方访问对话接口用的密钥。
// 配置里只存它的哈希，不存密钥本身：配置文件被读走时，里面的内容不能直接拿去用。
type APIKey struct {
	// Name 说明这个密钥给谁、做什么用，出现在访问日志里。
	Name string `yaml:"name" json:"name"`
	// KeyHash 是密钥的 SHA-256 哈希（十六进制），用 `schnappi apikey` 生成。
	KeyHash string `yaml:"keyHash" json:"-"`
}

// Keys 是全部调用密钥。
type Keys struct {
	entries []keyEntry
	// dummy 在密钥对不上任何一个时拿来比较，让耗时和密钥正确时接近。
	dummy []byte
}

type keyEntry struct {
	name string
	hash []byte
}

// NewKeys 校验密钥配置并建立索引；配置有问题时返回错误，指出是哪一个。
// 一个密钥都不配置是合法的，表示不启用密钥校验。
func NewKeys(keys []APIKey) (*Keys, error) {
	k := &Keys{dummy: hashKey("das-schnappi 占位密钥")}
	seen := make(map[string]bool, len(keys))
	for i, key := range keys {
		name := strings.TrimSpace(key.Name)
		if name == "" {
			return nil, fmt.Errorf("apiKeys 第 %d 个密钥: name 不能为空", i+1)
		}
		if utf8.RuneCountInString(name) > MaxKeyName {
			return nil, fmt.Errorf("apiKeys 第 %d 个密钥: name 不能超过 %d 个字符", i+1, MaxKeyName)
		}
		if seen[name] {
			return nil, fmt.Errorf("apiKeys: name %q 重复", name)
		}
		hash, err := hex.DecodeString(strings.TrimSpace(key.KeyHash))
		if err != nil || len(hash) != sha256.Size {
			return nil, fmt.Errorf("apiKeys 第 %d 个密钥（name %q）: keyHash 不是合法的 SHA-256 哈希（用 schnappi apikey 生成）", i+1, name)
		}
		seen[name] = true
		k.entries = append(k.entries, keyEntry{name: name, hash: hash})
	}
	return k, nil
}

// Enabled 报告是否启用了密钥校验：配置了至少一个密钥才算启用。k 为 nil 时表示没有启用。
func (k *Keys) Enabled() bool {
	return k != nil && len(k.entries) > 0
}

// Count 返回配置了的密钥个数。
func (k *Keys) Count() int {
	if k == nil {
		return 0
	}
	return len(k.entries)
}

// Identify 返回密钥对应的名称；密钥为空或者对不上任何一个时 ok 为 false。
func (k *Keys) Identify(key string) (string, bool) {
	if key == "" || !k.Enabled() {
		return "", false
	}
	sum := hashKey(key)
	var name string
	matched := subtle.ConstantTimeCompare(sum, k.dummy) == 1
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
