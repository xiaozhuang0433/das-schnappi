// Package settings 是网关运行时的配置：存在数据库里，在控制台或管理接口里改，改完立即生效。
//
// 上游、路由、登录账号、调用密钥、转换规则的覆盖都在这里。每一项改动都先写进数据库，再让正在运行的各部分换上新的配置，
// 所以不用重启。监听地址、日志、数据库文件的位置不在这里，它们是启动参数，见 internal/config。
//
// 这里只管「改了让它生效」。取值合不合法由各个部分自己判断（internal/upstream、internal/auth、internal/transform），
// 怎么在磁盘上存放由 internal/store 负责。
package settings

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/xiaozhuang0433/das-schnappi/internal/auth"
	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/store"
	"github.com/xiaozhuang0433/das-schnappi/internal/transform"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// setupCodeKey 是设置码在 settings 表里的键名。
const setupCodeKey = "setup_code"

// Error 是给管理接口直接用的错误：带着该用的 HTTP 状态码，和给使用者看的说明。
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string {
	return e.Message
}

// bad 表示取值有问题，改了再提交。
func bad(format string, args ...any) error {
	return &Error{Status: http.StatusBadRequest, Message: fmt.Sprintf(format, args...)}
}

// conflict 表示和已有的一条撞了。
func conflict(format string, args ...any) error {
	return &Error{Status: http.StatusConflict, Message: fmt.Sprintf(format, args...)}
}

// missing 表示要改、要删的那一条不存在。
func missing(what string) error {
	return &Error{Status: http.StatusNotFound, Message: what + "不存在"}
}

// Service 是运行时的配置。
//
// 各个部分（上游、账号、密钥、转换规则）在这里改，改完马上生效。拿到的引用一直有效：
// 它们的内容随配置变化，引用本身不换。
type Service struct {
	store     *store.Store
	logger    *slog.Logger
	upstreams *upstream.Manager
	routes    *routing.Table
	users     *auth.Manager
	keys      *auth.Keys
	transform *transform.Transformer
	// cost 是给密码算哈希的强度。测试里调低，让测试跑得快。
	cost int
	// mu 把「写数据库」和「让它生效」串起来：同一时间只有一项改动在进行，读的一方不会读到改了一半的配置。
	mu sync.Mutex
}

// Open 读出数据库里的全部配置，建好各个部分。数据库里的内容读不出来时返回错误。
// st 为 nil 时得到一个只读的空配置（没有任何上游、账号和密钥），改动一律报错：只在测试里用。
func Open(st *store.Store, logger *slog.Logger) (*Service, error) {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Service{store: st, logger: logger, cost: bcrypt.DefaultCost}
	// 先各建一个空的，这些构造不会出错
	s.upstreams = &upstream.Manager{}
	s.routes, _ = routing.New(nil)
	s.users, _ = auth.New(nil)
	s.keys, _ = auth.NewKeys(nil)
	s.transform, _ = transform.New(transform.Config{})
	if st == nil {
		return s, nil
	}
	if err := s.reload(); err != nil {
		return nil, fmt.Errorf("数据库里的配置读不出来: %w", err)
	}
	// 第一个账号也可能是在命令行里建的：那时启动留下的设置码用不上，顺手清掉
	if s.users.Enabled() {
		if err := st.DeleteSetting(setupCodeKey); err != nil {
			s.logger.Warn("清理设置码失败", "err", err.Error())
		}
	}
	return s, nil
}

// Upstreams 是全部上游。
func (s *Service) Upstreams() *upstream.Manager { return s.upstreams }

// Routes 是全部路由（调用方使用的模型名 → 上游模型）。转发的请求按它选上游；在这里改完立即生效。
func (s *Service) Routes() *routing.Table { return s.routes }

// RouteList 返回全部路由，按添加的先后，带上创建和最后一次修改的时间。
func (s *Service) RouteList() ([]store.Route, error) {
	if s.store == nil {
		return []store.Route{}, nil
	}
	return s.store.Routes()
}

// Users 是全部登录账号和它们的会话。
func (s *Service) Users() *auth.Manager { return s.users }

// Keys 是全部调用密钥。
func (s *Service) Keys() *auth.Keys { return s.keys }

// Transform 是结构转换的规则。
func (s *Service) Transform() *transform.Transformer { return s.transform }

// UpstreamList 返回全部上游，带上创建和最后一次修改的时间。
func (s *Service) UpstreamList() ([]store.Upstream, error) {
	if s.store == nil {
		return []store.Upstream{}, nil
	}
	return s.store.Upstreams()
}

// UserList 返回全部账号，带上创建和最后一次修改的时间。密码只以哈希的形式在里面。
func (s *Service) UserList() ([]store.User, error) {
	if s.store == nil {
		return []store.User{}, nil
	}
	return s.store.Users()
}

// APIKeyList 返回全部密钥，带上创建时间。密钥只以哈希的形式在里面。
func (s *Service) APIKeyList() ([]store.APIKey, error) {
	if s.store == nil {
		return []store.APIKey{}, nil
	}
	return s.store.APIKeys()
}

// ---- 上游 ----

// UpstreamInput 是添加、修改上游时提交的内容。修改时以路径里的 id 为准，这里的 ID 不用管。
type UpstreamInput struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	BaseURL string `json:"baseUrl"`
}

// AddUpstream 添加一个上游，排在最后。actor 是谁改的（登录账号；没有启用登录时为空），只写进日志。
func (s *Service) AddUpstream(in UpstreamInput, actor string) (store.Upstream, error) {
	u := upstream.Upstream{
		ID: strings.TrimSpace(in.ID), Name: strings.TrimSpace(in.Name),
		Type: strings.TrimSpace(in.Type), BaseURL: strings.TrimSpace(in.BaseURL),
	}
	if err := upstream.ValidateOne(u); err != nil {
		return store.Upstream{}, bad("%v", err)
	}
	if _, exists := s.upstreams.Get(u.ID); exists {
		return store.Upstream{}, conflict("上游 id %q 已经存在", u.ID)
	}
	var out store.Upstream
	err := s.change(actor, "新增上游 "+u.ID, func() error {
		rec, err := s.store.InsertUpstream(u)
		out = rec
		return err
	})
	return out, err
}

// UpdateUpstream 修改一个上游的名称、类型和地址。id 是它的标识，不能改。
func (s *Service) UpdateUpstream(id string, in UpstreamInput, actor string) (store.Upstream, error) {
	if _, exists := s.upstreams.Get(id); !exists {
		return store.Upstream{}, missing("上游")
	}
	u := upstream.Upstream{
		ID: id, Name: strings.TrimSpace(in.Name),
		Type: strings.TrimSpace(in.Type), BaseURL: strings.TrimSpace(in.BaseURL),
	}
	if err := upstream.ValidateOne(u); err != nil {
		return store.Upstream{}, bad("%v", err)
	}
	var out store.Upstream
	err := s.change(actor, "修改上游 "+id, func() error {
		rec, err := s.store.UpdateUpstream(u)
		out = rec
		return err
	})
	return out, err
}

// DeleteUpstream 删除一个上游。还有路由指向它时不能删：删掉之后这些路由就成了悬空的，请求发过去只会失败。
// 要先删掉这些路由，或者把它们的目标改到别的上游上。
func (s *Service) DeleteUpstream(id, actor string) error {
	if _, exists := s.upstreams.Get(id); !exists {
		return missing("上游")
	}
	return s.change(actor, "删除上游 "+id, func() error {
		if used := s.routes.Using(id); len(used) > 0 {
			return &Error{
				Status:  http.StatusConflict,
				Message: fmt.Sprintf("上游 %s 还被 %d 条路由使用（%s）：先删掉这些路由，或者把它们的目标改到别的上游上", id, len(used), strings.Join(used, "、")),
			}
		}
		return s.store.DeleteUpstream(id)
	})
}

// ---- 路由 ----

// AddRoute 添加一条路由：调用方用 in.Name 请求时，交给 in.Targets 里的某个上游模型。添加之后马上生效。
func (s *Service) AddRoute(in routing.Route, actor string) (store.Route, error) {
	r := routing.Normalize(in)
	if err := routing.Validate(r); err != nil {
		return store.Route{}, bad("路由不合适: %v", err)
	}
	if _, exists := s.routes.Lookup(r.Name); exists {
		return store.Route{}, conflict("路由 %q 已经存在", r.Name)
	}
	var out store.Route
	err := s.change(actor, "新增路由 "+r.Name, func() error {
		if err := s.checkRouteUpstreams([]routing.Route{r}); err != nil {
			return err
		}
		rec, err := s.store.InsertRoute(r)
		out = rec
		if errors.Is(err, store.ErrConflict) {
			return conflict("路由 %q 已经存在", r.Name)
		}
		return err
	})
	return out, err
}

// UpdateRoute 改一条路由的目标。名字是它的标识，不能改。
func (s *Service) UpdateRoute(name string, targets []routing.Target, actor string) (store.Route, error) {
	if _, exists := s.routes.Lookup(name); !exists {
		return store.Route{}, missing("路由")
	}
	r := routing.Normalize(routing.Route{Name: name, Targets: targets})
	if err := routing.Validate(r); err != nil {
		return store.Route{}, bad("路由不合适: %v", err)
	}
	var out store.Route
	err := s.change(actor, "修改路由 "+name, func() error {
		if err := s.checkRouteUpstreams([]routing.Route{r}); err != nil {
			return err
		}
		rec, err := s.store.UpdateRoute(r)
		out = rec
		return err
	})
	return out, err
}

// DeleteRoute 删除一条路由。之后用这个模型名来的请求，按没有路由的办法找上游。
func (s *Service) DeleteRoute(name, actor string) error {
	if _, exists := s.routes.Lookup(name); !exists {
		return missing("路由")
	}
	return s.change(actor, "删除路由 "+name, func() error {
		return s.store.DeleteRoute(name)
	})
}

// checkRouteUpstreams 检查这些路由的每个目标都指向现有的上游。调用的一方必须已经拿着 s.mu（上游和路由都在它底下改）。
func (s *Service) checkRouteUpstreams(routes []routing.Route) error {
	err := routing.CheckUpstreams(routes, func(id string) bool {
		_, ok := s.upstreams.Get(id)
		return ok
	})
	if err != nil {
		return bad("%v", err)
	}
	return nil
}

// ---- 登录账号 ----

// AddUser 添加一个登录账号。
func (s *Service) AddUser(username, password, actor string) error {
	username = strings.TrimSpace(username)
	if err := auth.ValidateUsername(username); err != nil {
		return bad("%v", err)
	}
	if err := auth.ValidatePassword(password); err != nil {
		return bad("%v", err)
	}
	if _, known := s.findUser(username); known {
		return conflict("账号 %q 已经存在", username)
	}
	user, err := s.hashPassword(username, password)
	if err != nil {
		return err
	}
	return s.change(actor, "新增账号 "+username, func() error {
		_, err := s.store.InsertUser(user)
		if errors.Is(err, store.ErrConflict) {
			return conflict("账号 %q 已经存在", username)
		}
		return err
	})
}

// SetPassword 改掉一个账号的密码，改完立即生效，并让这个账号已经登录的会话失效：
// 改密码常常是因为密码落到了别人手里，对方手里已经登录的会话也要一并作废。
// keep 是改密码的这一方自己的会话令牌：自己改自己的密码时把它留着，不用重新登录；不需要留时传空。
func (s *Service) SetPassword(username, password, actor, keep string) error {
	if _, known := s.findUser(username); !known {
		return missing("账号")
	}
	if err := auth.ValidatePassword(password); err != nil {
		return bad("%v", err)
	}
	user, err := s.hashPassword(username, password)
	if err != nil {
		return err
	}
	if err := s.change(actor, "修改账号密码 "+username, func() error {
		_, err := s.store.UpdateUser(user)
		return err
	}); err != nil {
		return err
	}
	s.users.RevokeUser(username, keep)
	return nil
}

// DeleteUser 删除一个账号，它还没过期的会话随之失效。最后一个账号不能在这里删：
// 删掉它，控制台就不需要登录了，这不该是点一下「删除」就能造成的结果。
func (s *Service) DeleteUser(username, actor string) error {
	if _, known := s.findUser(username); !known {
		return missing("账号")
	}
	if names := s.users.Usernames(); len(names) <= 1 {
		return bad("至少要保留一个账号：删掉最后一个，控制台就不需要登录了")
	}
	return s.change(actor, "删除账号 "+username, func() error {
		return s.store.DeleteUser(username)
	})
}

func (s *Service) findUser(username string) (auth.User, bool) {
	if s.store == nil {
		return auth.User{}, false
	}
	users, err := s.store.Users()
	if err != nil {
		return auth.User{}, false
	}
	for _, u := range users {
		if u.Username == username {
			return u.User, true
		}
	}
	return auth.User{}, false
}

func (s *Service) hashPassword(username, password string) (auth.User, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), s.cost)
	if err != nil {
		return auth.User{}, fmt.Errorf("给密码算哈希: %w", err)
	}
	return auth.User{Username: username, PasswordHash: string(hash)}, nil
}

// ---- 调用密钥 ----

// CreatedKey 是刚生成的调用密钥：Key 是密钥本身，只在这一刻拿得到。
type CreatedKey struct {
	ID        int64
	Name      string
	Key       string
	CreatedAt time.Time
}

// CreateAPIKey 生成一个新的调用密钥，生成之后马上能用。密钥本身只在这里返回这一次，数据库里只存它的哈希。
func (s *Service) CreateAPIKey(name, actor string) (CreatedKey, error) {
	name, err := auth.ValidateKeyName(name)
	if err != nil {
		return CreatedKey{}, bad("%v", err)
	}
	key, cfg, err := auth.NewAPIKey(name)
	if err != nil {
		return CreatedKey{}, fmt.Errorf("生成密钥: %w", err)
	}
	var out CreatedKey
	err = s.change(actor, "新增调用密钥 "+name, func() error {
		rec, err := s.store.InsertAPIKey(cfg)
		if errors.Is(err, store.ErrConflict) {
			return conflict("密钥名称 %q 已经存在", name)
		}
		out = CreatedKey{ID: rec.ID, Name: rec.Name, Key: key, CreatedAt: rec.CreatedAt}
		return err
	})
	return out, err
}

// DeleteAPIKey 删除一个调用密钥。删除之后，用它发来的请求一律算密钥不对。
func (s *Service) DeleteAPIKey(id int64, actor string) error {
	found := false
	for _, k := range s.keyIDs() {
		if k == id {
			found = true
		}
	}
	if !found {
		return missing("调用密钥")
	}
	return s.change(actor, fmt.Sprintf("删除调用密钥 #%d", id), func() error {
		return s.store.DeleteAPIKey(id)
	})
}

func (s *Service) keyIDs() []int64 {
	if s.store == nil {
		return nil
	}
	keys, err := s.store.APIKeys()
	if err != nil {
		return nil
	}
	ids := make([]int64, 0, len(keys))
	for _, k := range keys {
		ids = append(ids, k.ID)
	}
	return ids
}

// ---- 转换规则的覆盖 ----

// SetRuleOverride 设置对一条内置规则的覆盖。写进去之后，之后的请求就按它转换。
// 什么都没改的覆盖表示恢复默认。
func (s *Service) SetRuleOverride(ruleID string, rc transform.RuleConfig, actor string) error {
	if s.store == nil {
		return s.readOnly()
	}
	cfg, err := s.store.Transform()
	if err != nil {
		return s.internal("读取转换规则的配置", err)
	}
	// 先试着按新的覆盖搭一组规则：引用了不存在的规则，在这一步就报出来，不把错的东西写进数据库
	cfg.Rules[ruleID] = rc
	if _, err := transform.New(cfg); err != nil {
		return bad("%v", err)
	}
	if isDefaultOverride(rc) {
		return s.change(actor, "恢复转换规则 "+ruleID, func() error {
			return s.store.DeleteRuleOverride(ruleID)
		})
	}
	return s.change(actor, "修改转换规则 "+ruleID, func() error {
		return s.store.PutRuleOverride(ruleID, rc)
	})
}

// SetFamilyModels 设置归到某个模型家族名下的模型。
func (s *Service) SetFamilyModels(familyID string, models []string, actor string) error {
	if s.store == nil {
		return s.readOnly()
	}
	cfg, err := s.store.Transform()
	if err != nil {
		return s.internal("读取转换规则的配置", err)
	}
	// 一个模型都没留就是「恢复默认」：把这一行删掉
	if len(models) == 0 {
		return s.change(actor, "恢复模型家族 "+familyID, func() error {
			return s.store.DeleteFamilyModels(familyID)
		})
	}
	cfg.Families[familyID] = models
	if _, err := transform.New(cfg); err != nil {
		return bad("%v", err)
	}
	return s.change(actor, "修改模型家族 "+familyID, func() error {
		return s.store.PutFamilyModels(familyID, models)
	})
}

// ---- 第一次启动 ----

// NeedsSetup 报告网关还没有任何登录账号。
func (s *Service) NeedsSetup() bool {
	return !s.users.Enabled()
}

// SetupCode 返回第一次启动时用的设置码，没有就生成一个并记进数据库。已经有账号时用不上它，返回空。
//
// 没有账号的时候控制台不需要登录，谁能打开它谁就能创建第一个账号。要求输入设置码，
// 就只有看得到网关启动日志的人（也就是管得了这台机器的人）能创建它。
// 设置码在没有账号期间一直有效，第一个账号建好之后作废。
func (s *Service) SetupCode() (string, error) {
	if s.store == nil || !s.NeedsSetup() {
		return "", nil
	}
	if code, ok, err := s.store.Setting(setupCodeKey); err != nil || ok {
		return code, err
	}
	code, err := newSetupCode()
	if err != nil {
		return "", err
	}
	if err := s.store.PutSetting(setupCodeKey, code); err != nil {
		return "", fmt.Errorf("保存设置码: %w", err)
	}
	return code, nil
}

// Setup 创建第一个登录账号。client 是发起请求的一方，用来限制猜设置码的次数。
// 设置码不对时返回的 Error 是 401，已经有账号时是 409，短时间内试错太多次是 429。
func (s *Service) Setup(username, password, code, client string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.store == nil {
		return s.readOnly()
	}
	if !s.NeedsSetup() {
		return conflict("已经有登录账号了，用登录的方式进来")
	}
	if !s.users.CanTry(client, "setup") {
		return &Error{Status: http.StatusTooManyRequests, Message: "尝试次数过多，请 15 分钟后再试"}
	}
	want, _, err := s.store.Setting(setupCodeKey)
	if err != nil {
		return s.internal("读取设置码", err)
	}
	if subtle.ConstantTimeCompare([]byte(normalizeCode(want)), []byte(normalizeCode(code))) != 1 {
		s.users.FailAttempt(client, "setup")
		return &Error{Status: http.StatusUnauthorized, Message: "设置码不对"}
	}

	username = strings.TrimSpace(username)
	if err := auth.ValidateUsername(username); err != nil {
		return bad("%v", err)
	}
	if err := auth.ValidatePassword(password); err != nil {
		return bad("%v", err)
	}
	user, err := s.hashPassword(username, password)
	if err != nil {
		return err
	}
	if _, err := s.store.InsertUser(user); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return conflict("账号 %q 已经存在", username)
		}
		return s.internal("保存账号", err)
	}
	// 设置码只用一次：账号建好了就删掉它。删除失败不影响结果——没有账号时它才有效，现在已经有账号了
	if err := s.store.DeleteSetting(setupCodeKey); err != nil {
		s.logger.Warn("删除设置码失败", "err", err.Error())
	}
	if err := s.reload(); err != nil {
		s.logger.Error("第一个账号已经写进数据库，但没能生效", "err", err.Error())
		return s.internal("让它生效", err)
	}
	s.users.ClearAttempts(client, "setup")
	s.logger.Info("配置已更新", "action", "初始化：创建第一个账号 "+username, "by", username)
	return nil
}

// newSetupCode 生成一个设置码：去掉容易看混的 0/O、1/I 之后的 8 个字符，分成两段。
func newSetupCode() (string, error) {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("生成设置码: %w", err)
	}
	code := make([]byte, 0, 9)
	for i, b := range raw {
		if i == 4 {
			code = append(code, '-')
		}
		code = append(code, alphabet[int(b)%len(alphabet)])
	}
	return string(code), nil
}

// normalizeCode 把设置码整理成便于比较的样子：不分大小写，忽略横线和空格。
func normalizeCode(code string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, strings.ToUpper(strings.TrimSpace(code)))
}

// ---- 内部 ----

// change 执行一项改动：先写进数据库，再让各部分换上新的配置。write 返回的错误按原因换成给接口用的错误。
func (s *Service) change(actor, action string, write func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.store == nil {
		return s.readOnly()
	}
	if err := write(); err != nil {
		var own *Error
		if errors.As(err, &own) {
			// 调用的一方已经说明了原因（比如名字重复），原样往外给
			return own
		}
		return s.stored("保存配置", err)
	}
	if err := s.reload(); err != nil {
		// 已经写进数据库了：下次启动会读到它，但这次没能生效，要让人知道
		s.logger.Error("配置已经写进数据库，但没能生效", "action", action, "err", err.Error())
		return s.internal("让配置生效", err)
	}
	s.logger.Info("配置已更新", "action", action, "by", actorOrNone(actor))
	return nil
}

// reload 从数据库读出全部配置，让各部分换上。
func (s *Service) reload() error {
	list, err := s.store.Upstreams()
	if err != nil {
		return s.stored("读取上游", err)
	}
	ups := make([]upstream.Upstream, 0, len(list))
	for _, u := range list {
		ups = append(ups, u.Upstream)
	}
	userRecords, err := s.store.Users()
	if err != nil {
		return s.stored("读取账号", err)
	}
	users := make([]auth.User, 0, len(userRecords))
	for _, u := range userRecords {
		users = append(users, u.User)
	}
	keyRecords, err := s.store.APIKeys()
	if err != nil {
		return s.stored("读取调用密钥", err)
	}
	keys := make([]auth.APIKey, 0, len(keyRecords))
	for _, k := range keyRecords {
		keys = append(keys, k.APIKey)
	}
	cfg, err := s.store.Transform()
	if err != nil {
		return s.stored("读取转换规则", err)
	}

	routeRecords, err := s.store.Routes()
	if err != nil {
		return s.stored("读取路由", err)
	}
	routes := make([]routing.Route, 0, len(routeRecords))
	for _, r := range routeRecords {
		routes = append(routes, r.Route)
	}
	// 路由和上游对着检查要赶在换之前：换了一半才发现有问题，运行的就成了半新半旧的一组
	if err := routing.CheckUpstreams(routes, func(id string) bool {
		for _, u := range ups {
			if u.ID == id {
				return true
			}
		}
		return false
	}); err != nil {
		return fmt.Errorf("路由: %w", err)
	}

	if err := s.upstreams.Replace(ups); err != nil {
		return fmt.Errorf("上游: %w", err)
	}
	if err := s.routes.Replace(routes); err != nil {
		return fmt.Errorf("路由: %w", err)
	}
	if err := s.users.ReplaceUsers(users); err != nil {
		return fmt.Errorf("账号: %w", err)
	}
	if err := s.keys.Replace(keys); err != nil {
		return fmt.Errorf("调用密钥: %w", err)
	}
	if err := s.transform.Reload(cfg); err != nil {
		return fmt.Errorf("转换规则: %w", err)
	}
	return nil
}

// stored 把数据库返回的错误换成给接口用的错误，并在日志里记下细节。
func (s *Service) stored(step string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrNotFound):
		return &Error{Status: http.StatusNotFound, Message: "要改的那一条已经不存在了，请刷新后重试"}
	case errors.Is(err, store.ErrConflict):
		// 具体撞的是什么，由调用的一方按情况说明；走到这里说明它没有说明，给一个通用的说法
		return conflict("和已有的一条重复了")
	default:
		return s.internal(step, err)
	}
}

// internal 把内部错误包成给接口用的 500：细节只进日志，不透给调用方。
func (s *Service) internal(step string, err error) error {
	s.logger.Error("处理配置时出错", "step", step, "err", err.Error())
	return &Error{Status: http.StatusInternalServerError, Message: step + "时出错，请看网关的日志"}
}

func (s *Service) readOnly() error {
	return &Error{Status: http.StatusServiceUnavailable, Message: "网关没有打开数据库，配置不能修改"}
}

// isDefaultOverride 判断对一条规则的覆盖是不是什么都没改：没关闭，也没有追加或排除任何模型。
func isDefaultOverride(rc transform.RuleConfig) bool {
	if rc.Disabled {
		return false
	}
	for _, list := range [][]string{rc.Models, rc.Except} {
		for _, item := range list {
			if strings.TrimSpace(item) != "" {
				return false
			}
		}
	}
	return true
}

func actorOrNone(actor string) string {
	if actor == "" {
		return "（没有启用登录）"
	}
	return actor
}
