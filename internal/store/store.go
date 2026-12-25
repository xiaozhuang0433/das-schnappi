// Package store 是网关配置在磁盘上的存放处：一个 SQLite 数据库文件。
//
// 这里只管读写和表结构的升级。取值合不合法、改动怎么让它生效，是 internal/settings 的事。
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
	// 纯 Go 实现的 SQLite 驱动，不需要 cgo；引入它就把驱动登记上了
	"modernc.org/sqlite"
)

// sqliteConstraint 是 SQLite 的「约束不满足」结果码：唯一、非空、外键这类约束都算。
// 具体一些的扩展码（比如唯一约束）只在高 8 位上不同，低 8 位都是它。
const sqliteConstraint = 19

// 操作失败的原因。
var (
	// ErrNotFound 表示要改、要删的那一条不存在。
	ErrNotFound = errors.New("不存在")
	// ErrConflict 表示和已有的一条撞了：上游 id、账号名、密钥名都要求唯一。
	ErrConflict = errors.New("已存在")
)

// Store 是打开了的数据库。
type Store struct {
	path string
	db   *sql.DB
}

// Open 打开 path 处的数据库，不存在时连同上级目录一起创建，并把表结构升级到最新。
//
// 新建的数据库文件只有运行网关的用户自己能读（0600），新建的目录也只有他自己能进（0700）：
// 里面有登录密码的哈希。已经存在的目录和文件不动它们的权限，由部署的人决定。
func Open(path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("数据库文件 %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, fmt.Errorf("创建数据库所在的目录 %s: %w", filepath.Dir(abs), err)
	}
	if err := createPrivateFile(abs); err != nil {
		return nil, fmt.Errorf("创建数据库文件 %s: %w", abs, err)
	}
	// 用 URI 的形式写路径：文件名里有 ? # 之类的字符也不会被当成连接参数
	dsn := (&url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}).String()
	db, err := sql.Open("sqlite", dsn+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, fmt.Errorf("打开数据库 %s: %w", abs, err)
	}
	// 配置的读写都很短，一个连接就够：省得自己的连接之间互相等锁
	db.SetMaxOpenConns(1)
	st := &Store{path: abs, db: db}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("打开数据库 %s: %w", abs, err)
	}
	if err := st.migrate(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("升级数据库 %s: %w", abs, err)
	}
	return st, nil
}

// createPrivateFile 在文件还不存在时先建一个只有本人可读写的空文件。要先于驱动建它：
// SQLite 之后在旁边建的 -wal、-shm 文件沿用的是数据库文件的权限。文件已经存在时什么都不做。
func createPrivateFile(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// Path 返回数据库文件的绝对路径。
func (s *Store) Path() string {
	return s.path
}

// Close 关闭数据库。
func (s *Store) Close() error {
	return s.db.Close()
}

// migrations 是表结构的每一次升级。要改表结构时在末尾追加一组语句，不要改已经用过的那些。
var migrations = [][]string{
	{
		`CREATE TABLE upstreams (
			id         TEXT PRIMARY KEY,
			name       TEXT NOT NULL DEFAULT '',
			type       TEXT NOT NULL,
			base_url   TEXT NOT NULL,
			position   INTEGER NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE users (
			username      TEXT PRIMARY KEY,
			password_hash TEXT NOT NULL,
			created_at    TEXT NOT NULL,
			updated_at    TEXT NOT NULL
		)`,
		`CREATE TABLE api_keys (
			id         INTEGER PRIMARY KEY AUTOINCREMENT,
			name       TEXT NOT NULL UNIQUE,
			key_hash   TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		// 只有被改写过的规则才有一行；没有行的规则按内置的默认范围生效
		`CREATE TABLE rule_overrides (
			rule_id       TEXT PRIMARY KEY,
			disabled      INTEGER NOT NULL DEFAULT 0,
			models        TEXT NOT NULL DEFAULT '[]',
			except_models TEXT NOT NULL DEFAULT '[]',
			updated_at    TEXT NOT NULL
		)`,
		`CREATE TABLE family_overrides (
			family_id  TEXT PRIMARY KEY,
			models     TEXT NOT NULL DEFAULT '[]',
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE settings (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
	},
	// 路由。目标是一个 JSON 数组（[{upstream, model, weight}]）：一条路由的目标总是一起读、一起写，单独拆成一张表没有好处
	{
		`CREATE TABLE routes (
			name       TEXT PRIMARY KEY,
			targets    TEXT NOT NULL,
			position   INTEGER NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
	},
}

// migrate 按顺序执行还没用过的升级。已经做到哪一步记在数据库的 user_version 里。
func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("读取表结构版本: %w", err)
	}
	for version < len(migrations) {
		next := version + 1
		err := s.inTx(func(tx *sql.Tx) error {
			for _, stmt := range migrations[version] {
				if _, err := tx.Exec(stmt); err != nil {
					return fmt.Errorf("第 %d 步: %w", next, err)
				}
			}
			// 这个值不能写成参数，只能是拼进语句里；它是一个自己算出来的整数
			if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", next)); err != nil {
				return fmt.Errorf("第 %d 步，记录版本: %w", next, err)
			}
			return nil
		})
		if err != nil {
			return err
		}
		version = next
	}
	return nil
}

// ---- 上游 ----

// Upstream 是数据库里的一个上游：它的定义，加上什么时候创建、最后一次修改。
type Upstream struct {
	upstream.Upstream
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Upstreams 返回全部上游，按添加的先后排列。多个上游里选模型时用的就是这个顺序。
func (s *Store) Upstreams() ([]Upstream, error) {
	rows, err := s.db.Query(`SELECT id, name, type, base_url, created_at, updated_at FROM upstreams ORDER BY position, rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Upstream
	for rows.Next() {
		var u Upstream
		var created, updated string
		if err := rows.Scan(&u.ID, &u.Name, &u.Type, &u.BaseURL, &created, &updated); err != nil {
			return nil, err
		}
		if u.CreatedAt, u.UpdatedAt, err = parseTimes(created, updated); err != nil {
			return nil, err
		}
		list = append(list, u)
	}
	return list, rows.Err()
}

// InsertUpstream 新增一个上游，排在最后。
func (s *Store) InsertUpstream(u upstream.Upstream) (Upstream, error) {
	var out Upstream
	now := time.Now().UTC()
	err := s.inTx(func(tx *sql.Tx) error {
		var next sql.NullInt64
		if err := tx.QueryRow(`SELECT MAX(position) + 1 FROM upstreams`).Scan(&next); err != nil {
			return err
		}
		position := 1
		if next.Valid {
			position = int(next.Int64)
		}
		_, err := tx.Exec(`INSERT INTO upstreams (id, name, type, base_url, position, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			u.ID, u.Name, u.Type, u.BaseURL, position, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
		out = Upstream{Upstream: u, CreatedAt: now, UpdatedAt: now}
		return nil
	})
	return out, err
}

// UpdateUpstream 改一个上游的名称、类型和地址。id 是它的标识，不能改。
func (s *Store) UpdateUpstream(u upstream.Upstream) (Upstream, error) {
	var out Upstream
	now := time.Now().UTC()
	err := s.inTx(func(tx *sql.Tx) error {
		var created string
		if err := tx.QueryRow(`UPDATE upstreams SET name = ?, type = ?, base_url = ?, updated_at = ? WHERE id = ?
			RETURNING created_at`, u.Name, u.Type, u.BaseURL, now.Format(time.RFC3339Nano), u.ID).Scan(&created); err != nil {
			return err
		}
		createdAt, err := time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return err
		}
		out = Upstream{Upstream: u, CreatedAt: createdAt, UpdatedAt: now}
		return nil
	})
	return out, err
}

// DeleteUpstream 删除一个上游。
func (s *Store) DeleteUpstream(id string) error {
	return s.inTx(func(tx *sql.Tx) error {
		return deleted(tx, `DELETE FROM upstreams WHERE id = ?`, id)
	})
}

// ---- 登录账号 ----

// User 是数据库里的一个登录账号。
type User struct {
	auth.User
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Users 返回全部账号，按名字排列。密码只以哈希的形式保存，取出来的也只是哈希。
func (s *Store) Users() ([]User, error) {
	rows, err := s.db.Query(`SELECT username, password_hash, created_at, updated_at FROM users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []User
	for rows.Next() {
		var u User
		var created, updated string
		if err := rows.Scan(&u.Username, &u.PasswordHash, &created, &updated); err != nil {
			return nil, err
		}
		if u.CreatedAt, u.UpdatedAt, err = parseTimes(created, updated); err != nil {
			return nil, err
		}
		list = append(list, u)
	}
	return list, rows.Err()
}

// FindUser 按账号名找一个账号；没有时返回 ErrNotFound。
func (s *Store) FindUser(username string) (User, bool, error) {
	var u User
	var created, updated string
	err := s.db.QueryRow(`SELECT username, password_hash, created_at, updated_at FROM users WHERE username = ?`, username).
		Scan(&u.Username, &u.PasswordHash, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, false, nil
	}
	if err != nil {
		return User{}, false, err
	}
	if u.CreatedAt, u.UpdatedAt, err = parseTimes(created, updated); err != nil {
		return User{}, false, err
	}
	return u, true, nil
}

// InsertUser 新增一个账号。
func (s *Store) InsertUser(u auth.User) (User, error) {
	var out User
	now := time.Now().UTC()
	err := s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO users (username, password_hash, created_at, updated_at) VALUES (?, ?, ?, ?)`,
			u.Username, u.PasswordHash, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
			return err
		}
		out = User{User: u, CreatedAt: now, UpdatedAt: now}
		return nil
	})
	return out, err
}

// UpdateUser 改一个账号的密码。账号名是它的标识，不能改。
func (s *Store) UpdateUser(u auth.User) (User, error) {
	var out User
	now := time.Now().UTC()
	err := s.inTx(func(tx *sql.Tx) error {
		var created string
		if err := tx.QueryRow(`UPDATE users SET password_hash = ?, updated_at = ? WHERE username = ?
			RETURNING created_at`, u.PasswordHash, now.Format(time.RFC3339Nano), u.Username).Scan(&created); err != nil {
			return err
		}
		createdAt, err := time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return err
		}
		out = User{User: u, CreatedAt: createdAt, UpdatedAt: now}
		return nil
	})
	return out, err
}

// UpsertUser 新增一个账号，或者（它已经存在时）改掉它的密码。给命令行用：忘了密码时靠它重置。
func (s *Store) UpsertUser(u auth.User) (User, error) {
	var out User
	now := time.Now().UTC()
	err := s.inTx(func(tx *sql.Tx) error {
		var created string
		err := tx.QueryRow(`INSERT INTO users (username, password_hash, created_at, updated_at) VALUES (?, ?, ?, ?)
			ON CONFLICT (username) DO UPDATE SET password_hash = excluded.password_hash, updated_at = excluded.updated_at
			RETURNING created_at`, u.Username, u.PasswordHash, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)).Scan(&created)
		if err != nil {
			return err
		}
		createdAt, err := time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return err
		}
		out = User{User: u, CreatedAt: createdAt, UpdatedAt: now}
		return nil
	})
	return out, err
}

// DeleteUser 删除一个账号。
func (s *Store) DeleteUser(username string) error {
	return s.inTx(func(tx *sql.Tx) error {
		return deleted(tx, `DELETE FROM users WHERE username = ?`, username)
	})
}

// ---- 调用密钥 ----

// APIKey 是数据库里的一个调用密钥。密钥只以哈希的形式保存，取出来的也只是哈希。
type APIKey struct {
	ID int64
	auth.APIKey
	CreatedAt time.Time
}

// APIKeys 返回全部密钥，按创建的先后排列。
func (s *Store) APIKeys() ([]APIKey, error) {
	rows, err := s.db.Query(`SELECT id, name, key_hash, created_at FROM api_keys ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []APIKey
	for rows.Next() {
		var k APIKey
		var created string
		if err := rows.Scan(&k.ID, &k.Name, &k.KeyHash, &created); err != nil {
			return nil, err
		}
		if k.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
			return nil, err
		}
		list = append(list, k)
	}
	return list, rows.Err()
}

// InsertAPIKey 新增一个密钥。
func (s *Store) InsertAPIKey(k auth.APIKey) (APIKey, error) {
	var out APIKey
	now := time.Now().UTC()
	err := s.inTx(func(tx *sql.Tx) error {
		result, err := tx.Exec(`INSERT INTO api_keys (name, key_hash, created_at) VALUES (?, ?, ?)`,
			k.Name, k.KeyHash, now.Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
		if out.ID, err = result.LastInsertId(); err != nil {
			return err
		}
		out.APIKey, out.CreatedAt = k, now
		return nil
	})
	return out, err
}

// DeleteAPIKey 删除一个密钥。删除之后，用它发来的请求一律算密钥不对。
func (s *Store) DeleteAPIKey(id int64) error {
	return s.inTx(func(tx *sql.Tx) error {
		return deleted(tx, `DELETE FROM api_keys WHERE id = ?`, id)
	})
}

// ---- 路由 ----

// Route 是数据库里的一条路由：它的定义，加上什么时候创建、最后一次修改。
type Route struct {
	routing.Route
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Routes 返回全部路由，按添加的先后排列。
func (s *Store) Routes() ([]Route, error) {
	rows, err := s.db.Query(`SELECT name, targets, created_at, updated_at FROM routes ORDER BY position, rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Route{}
	for rows.Next() {
		var r Route
		var targets, created, updated string
		if err := rows.Scan(&r.Name, &targets, &created, &updated); err != nil {
			return nil, err
		}
		// 读不出来的内容当作错误交回去，不按「没有目标」算
		if err := json.Unmarshal([]byte(targets), &r.Targets); err != nil {
			return nil, fmt.Errorf("路由 %s 的目标 %q 读不出来", r.Name, targets)
		}
		if r.CreatedAt, r.UpdatedAt, err = parseTimes(created, updated); err != nil {
			return nil, err
		}
		list = append(list, r)
	}
	return list, rows.Err()
}

// InsertRoute 新增一条路由，排在最后。
func (s *Store) InsertRoute(r routing.Route) (Route, error) {
	var out Route
	now := time.Now().UTC()
	err := s.inTx(func(tx *sql.Tx) error {
		var next sql.NullInt64
		if err := tx.QueryRow(`SELECT MAX(position) + 1 FROM routes`).Scan(&next); err != nil {
			return err
		}
		position := 1
		if next.Valid {
			position = int(next.Int64)
		}
		if _, err := tx.Exec(`INSERT INTO routes (name, targets, position, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			r.Name, encodeTargets(r.Targets), position, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
			return err
		}
		out = Route{Route: r, CreatedAt: now, UpdatedAt: now}
		return nil
	})
	return out, err
}

// UpdateRoute 改一条路由的目标。名字是它的标识，不能改。
func (s *Store) UpdateRoute(r routing.Route) (Route, error) {
	var out Route
	now := time.Now().UTC()
	err := s.inTx(func(tx *sql.Tx) error {
		var created string
		if err := tx.QueryRow(`UPDATE routes SET targets = ?, updated_at = ? WHERE name = ?
			RETURNING created_at`, encodeTargets(r.Targets), now.Format(time.RFC3339Nano), r.Name).Scan(&created); err != nil {
			return err
		}
		createdAt, err := time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return err
		}
		out = Route{Route: r, CreatedAt: createdAt, UpdatedAt: now}
		return nil
	})
	return out, err
}

// DeleteRoute 删除一条路由。
func (s *Store) DeleteRoute(name string) error {
	return s.inTx(func(tx *sql.Tx) error {
		return deleted(tx, `DELETE FROM routes WHERE name = ?`, name)
	})
}

// encodeTargets 把一条路由的目标存成 JSON；空的目标列表也存成 []。
func encodeTargets(targets []routing.Target) string {
	if targets == nil {
		targets = []routing.Target{}
	}
	data, _ := json.Marshal(targets)
	return string(data)
}

// ---- 转换规则的覆盖 ----

// Transform 返回转换规则的配置：哪些规则被关闭、增减了哪些模型，哪些模型被归到了某个家族。
func (s *Store) Transform() (transform.Config, error) {
	cfg := transform.Config{
		Families: map[string][]string{},
		Rules:    map[string]transform.RuleConfig{},
	}
	rows, err := s.db.Query(`SELECT rule_id, disabled, models, except_models FROM rule_overrides`)
	if err != nil {
		return cfg, err
	}
	for rows.Next() {
		var id string
		var disabled bool
		var models, except string
		if err := rows.Scan(&id, &disabled, &models, &except); err != nil {
			rows.Close()
			return cfg, err
		}
		// 读不出来的内容当作错误交回去，不按空列表算：悄悄丢掉一份排除名单，规则就会用到不该用的模型上
		included, err := decodeList(models)
		if err != nil {
			rows.Close()
			return cfg, fmt.Errorf("规则 %s 追加的模型: %w", id, err)
		}
		excluded, err := decodeList(except)
		if err != nil {
			rows.Close()
			return cfg, fmt.Errorf("规则 %s 排除的模型: %w", id, err)
		}
		cfg.Rules[id] = transform.RuleConfig{Disabled: disabled, Models: included, Except: excluded}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return cfg, err
	}

	rows, err = s.db.Query(`SELECT family_id, models FROM family_overrides`)
	if err != nil {
		return cfg, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, models string
		if err := rows.Scan(&id, &models); err != nil {
			return cfg, err
		}
		list, err := decodeList(models)
		if err != nil {
			return cfg, fmt.Errorf("模型家族 %s 名下的模型: %w", id, err)
		}
		cfg.Families[id] = list
	}
	return cfg, rows.Err()
}

// PutRuleOverride 设置对一条规则的覆盖。
func (s *Store) PutRuleOverride(ruleID string, rc transform.RuleConfig) error {
	now := time.Now().UTC()
	return s.inTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO rule_overrides (rule_id, disabled, models, except_models, updated_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (rule_id) DO UPDATE SET disabled = excluded.disabled, models = excluded.models,
			except_models = excluded.except_models, updated_at = excluded.updated_at`,
			ruleID, rc.Disabled, encodeList(rc.Models), encodeList(rc.Except), now.Format(time.RFC3339Nano))
		return err
	})
}

// PutFamilyModels 设置归到某个模型家族名下的模型。
func (s *Store) PutFamilyModels(familyID string, models []string) error {
	now := time.Now().UTC()
	return s.inTx(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO family_overrides (family_id, models, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (family_id) DO UPDATE SET models = excluded.models, updated_at = excluded.updated_at`,
			familyID, encodeList(models), now.Format(time.RFC3339Nano))
		return err
	})
}

// DeleteRuleOverride 去掉对一条规则的覆盖，它回到内置的默认范围。
func (s *Store) DeleteRuleOverride(ruleID string) error {
	_, err := s.db.Exec(`DELETE FROM rule_overrides WHERE rule_id = ?`, ruleID)
	return err
}

// DeleteFamilyModels 去掉归到某个模型家族名下的模型。
func (s *Store) DeleteFamilyModels(familyID string) error {
	_, err := s.db.Exec(`DELETE FROM family_overrides WHERE family_id = ?`, familyID)
	return err
}

// ---- 杂项 ----

// Setting 取一个设置项；没有时 ok 为 false。
func (s *Store) Setting(key string) (value string, ok bool, err error) {
	err = s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

// PutSetting 写入一个设置项，已经有同名的就覆盖。
func (s *Store) PutSetting(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// DeleteSetting 删除一个设置项；没有这一项时什么都不做。
func (s *Store) DeleteSetting(key string) error {
	_, err := s.db.Exec(`DELETE FROM settings WHERE key = ?`, key)
	return err
}

// ---- 内部 ----

// inTx 在一笔事务里执行 fn；中途出错就回滚。
func (s *Store) inTx(fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return friendly(err)
	}
	return friendly(tx.Commit())
}

// deleted 执行一条删除；没有删到任何一行时返回 ErrNotFound。
func deleted(tx *sql.Tx, query string, arg any) error {
	result, err := tx.Exec(query, arg)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// friendly 把驱动返回的两类错误换成这个包自己的说法：没有这一行、和已有的一行撞了。
func friendly(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w", ErrNotFound)
	}
	var driverErr *sqlite.Error
	if errors.As(err, &driverErr) && driverErr.Code()&0xff == sqliteConstraint {
		return fmt.Errorf("%w: %v", ErrConflict, err)
	}
	return err
}

// encodeList 把字符串列表存成 JSON：SQLite 没有列表类型。
// 空的列表一律存成 []：读出来是一个空列表而不是 nil，用的时候不必再区分这两种「没有」。
func encodeList(items []string) string {
	data, _ := json.Marshal(items)
	if string(data) == "null" {
		return "[]"
	}
	return string(data)
}

// decodeList 是 encodeList 的反操作。读出来的一律是空列表，不是 nil：JSON 的 null 和空内容都算「没有」。
// 存的内容读不出来时返回错误：宁可让人看到出了问题，也不悄悄把一份名单换成空的。
func decodeList(text string) ([]string, error) {
	if strings.TrimSpace(text) == "" {
		return []string{}, nil
	}
	var items []string
	if err := json.Unmarshal([]byte(text), &items); err != nil {
		return nil, fmt.Errorf("数据库里存的列表 %q 读不出来", text)
	}
	if items == nil {
		return []string{}, nil
	}
	return items, nil
}

// parseTimes 解析数据库里存的时间（RFC 3339）。
func parseTimes(created, updated string) (time.Time, time.Time, error) {
	c, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("数据库里的时间 %q 读不出来: %w", created, err)
	}
	u, err := time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("数据库里的时间 %q 读不出来: %w", updated, err)
	}
	return c, u, nil
}
