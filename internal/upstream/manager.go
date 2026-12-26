package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
)

// Manager 持有全部上游，并按类型把操作分派给对应的适配器。
//
// 上游存在数据库里，在控制台里改完立即生效：改了之后调用 Replace 换成新的一组，Manager 本身还是同一个。
type Manager struct {
	// 读多写少：换上游的瞬间，正在处理请求的那几个仍然读到完整的一组
	mu        sync.RWMutex
	upstreams []Upstream
	byID      map[string]Upstream
}

// Validate 检查一组上游的定义是否合法：每一项的取值，以及 id 不重复。有问题时返回错误，并指出是哪一个。
func Validate(list []Upstream) error {
	seen := make(map[string]bool, len(list))
	for i, u := range list {
		if err := validate(u); err != nil {
			return fmt.Errorf("上游配置不合法（第 %d 个，id %q）: %w", i+1, u.ID, err)
		}
		if seen[u.ID] {
			return fmt.Errorf("上游配置不合法: id %q 重复", u.ID)
		}
		seen[u.ID] = true
	}
	return nil
}

// NewManager 校验上游配置并建立管理器。配置有问题时返回错误，并指出是哪一个上游。
func NewManager(upstreams []Upstream) (*Manager, error) {
	if err := Validate(upstreams); err != nil {
		return nil, err
	}
	m := &Manager{}
	m.swap(upstreams)
	return m, nil
}

// Replace 换成另一组上游（在控制台里改了配置之后）。新的一组不合法时什么都不改，返回错误。
func (m *Manager) Replace(upstreams []Upstream) error {
	if err := Validate(upstreams); err != nil {
		return err
	}
	m.mu.Lock()
	m.swap(upstreams)
	m.mu.Unlock()
	return nil
}

// swap 记下一组已经校验过的上游。调用方必须已加锁。
func (m *Manager) swap(upstreams []Upstream) {
	m.upstreams = slices.Clone(upstreams)
	m.byID = make(map[string]Upstream, len(upstreams))
	for _, u := range upstreams {
		m.byID[u.ID] = u
	}
}

// List 按顺序返回全部上游。
func (m *Manager) List() []Upstream {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.upstreams) == 0 {
		return []Upstream{}
	}
	return slices.Clone(m.upstreams)
}

// Get 按 id 取一个上游。
func (m *Manager) Get(id string) (Upstream, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	u, ok := m.byID[id]
	return u, ok
}

// Check 立即探测一个上游；没有这个 id 对应的配置时返回 ErrNotFound。
func (m *Manager) Check(ctx context.Context, id string) (Status, error) {
	u, provider, err := m.resolve(id)
	if err != nil {
		return Status{}, err
	}
	return provider.Check(ctx, u)
}

// ListModels 向上游实时拉取模型列表；没有这个 id 对应的配置时返回 ErrNotFound。
func (m *Manager) ListModels(ctx context.Context, id string) ([]Model, error) {
	u, provider, err := m.resolve(id)
	if err != nil {
		return nil, err
	}
	return provider.ListModels(ctx, u)
}

// LoadedModels 向上游实时拉取「此刻加载着的模型」（Ollama 的 /api/ps），每一项是上游原样的条目。
// 没有这个 id 对应的配置时返回 ErrNotFound；这类上游不报加载着的模型时返回 ErrUnsupported。
func (m *Manager) LoadedModels(ctx context.Context, id string) ([]json.RawMessage, error) {
	u, provider, err := m.resolve(id)
	if err != nil {
		return nil, err
	}
	lister, ok := provider.(LoadedLister)
	if !ok {
		return nil, fmt.Errorf("%w: 上游 %q 的类型 %q 不报加载着的模型", ErrUnsupported, id, u.Type)
	}
	return lister.LoadedModels(ctx, u)
}

// resolve 按 id 找到上游和它的适配器。
func (m *Manager) resolve(id string) (Upstream, Provider, error) {
	u, ok := m.Get(id)
	if !ok {
		return Upstream{}, nil, fmt.Errorf("%w: %q", ErrNotFound, id)
	}
	provider, ok := providers[u.Type]
	if !ok {
		// 构造时已经校验过类型，正常走不到这里
		return Upstream{}, nil, fmt.Errorf("上游 %q 的类型 %q 没有适配器", id, u.Type)
	}
	return u, provider, nil
}
