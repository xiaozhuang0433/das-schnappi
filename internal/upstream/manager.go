package upstream

import (
	"context"
	"fmt"
	"slices"
)

// Manager 持有配置里的全部上游，并按类型把操作分派给对应的适配器。
type Manager struct {
	upstreams []Upstream
	byID      map[string]Upstream
}

// NewManager 校验上游配置并建立管理器。配置有问题时返回错误，并指出是哪一个上游。
func NewManager(upstreams []Upstream) (*Manager, error) {
	m := &Manager{
		upstreams: slices.Clone(upstreams),
		byID:      make(map[string]Upstream, len(upstreams)),
	}
	for i, u := range upstreams {
		if err := validate(u); err != nil {
			return nil, fmt.Errorf("上游配置不合法（第 %d 个，id %q）: %w", i+1, u.ID, err)
		}
		if _, dup := m.byID[u.ID]; dup {
			return nil, fmt.Errorf("上游配置不合法: id %q 重复", u.ID)
		}
		m.byID[u.ID] = u
	}
	return m, nil
}

// List 按配置里的顺序返回全部上游。
func (m *Manager) List() []Upstream {
	if len(m.upstreams) == 0 {
		return []Upstream{}
	}
	return slices.Clone(m.upstreams)
}

// Get 按 id 取一个上游。
func (m *Manager) Get(id string) (Upstream, bool) {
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

// resolve 按 id 找到上游和它的适配器。
func (m *Manager) resolve(id string) (Upstream, Provider, error) {
	u, ok := m.byID[id]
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
