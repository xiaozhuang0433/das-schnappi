package gateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// modelCacheTTL 是模型列表的缓存时间。选上游和 /v1/models 都要用到模型列表，
// 而向每个上游各问一次是有开销的，所以短时间内重复用同一份。
const modelCacheTTL = 30 * time.Second

// modelIndex 缓存各上游的模型列表。
// 上游在控制台里改了地址或类型之后，它原来的缓存作废：拿「取这份列表时上游的地址和类型」和现在的比。
type modelIndex struct {
	upstreams *upstream.Manager
	ttl       time.Duration
	// now 返回当前时间，测试里可以替换
	now func() time.Time

	mu      sync.Mutex
	entries map[string]cachedModels
}

type cachedModels struct {
	models  []upstream.Model
	fetched time.Time
	// source 是取这份列表时上游的定义。上游在控制台里改了地址或类型之后，这份缓存就作废。
	source upstream.Upstream
}

func newModelIndex(upstreams *upstream.Manager, ttl time.Duration) *modelIndex {
	return &modelIndex{
		upstreams: upstreams,
		ttl:       ttl,
		now:       time.Now,
		entries:   make(map[string]cachedModels),
	}
}

// List 返回一个上游的模型列表。缓存新鲜时直接用缓存；需要刷新时向上游取一次，
// 取不到就沿用上一次拿到的列表（上游临时不可用时，已有的模型仍然可以被路由到）。
func (ix *modelIndex) List(ctx context.Context, id string) ([]upstream.Model, error) {
	current, ok := ix.upstreams.Get(id)
	if !ok {
		// 这个上游已经被删了：连同它的缓存一起
		ix.mu.Lock()
		delete(ix.entries, id)
		ix.mu.Unlock()
		return nil, fmt.Errorf("%w: %q", upstream.ErrNotFound, id)
	}
	if models, ok := ix.fresh(current); ok {
		return models, nil
	}

	models, err := ix.upstreams.ListModels(ctx, id)
	if err != nil {
		if errors.Is(err, upstream.ErrNotFound) {
			return nil, err
		}
		ix.mu.Lock()
		last, had := ix.entries[id]
		ix.mu.Unlock()
		// 只沿用「还是这个上游」时取到的列表：地址改了之后，旧地址下的模型不算数
		if had && sameEndpoint(last.source, current) {
			return last.models, nil
		}
		return nil, err
	}

	ix.mu.Lock()
	ix.entries[id] = cachedModels{models: models, fetched: ix.now(), source: current}
	ix.mu.Unlock()
	return models, nil
}

// fresh 返回还没过期的缓存；没有、过期了，或者上游改过地址时 ok 为 false。
func (ix *modelIndex) fresh(current upstream.Upstream) ([]upstream.Model, bool) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	entry, ok := ix.entries[current.ID]
	if !ok || !sameEndpoint(entry.source, current) || ix.now().Sub(entry.fetched) >= ix.ttl {
		return nil, false
	}
	return entry.models, true
}

// sameEndpoint 判断两个定义指向的是不是同一个上游服务：类型和地址都相同才是。只改显示名称不算变了。
func sameEndpoint(a, b upstream.Upstream) bool {
	return a.Type == b.Type && a.BaseURL == b.BaseURL
}

// ModelEntry 是模型列表里的一项：一条路由，或者一个上游提供的一个模型。
type ModelEntry struct {
	Upstream upstream.Upstream
	Model    upstream.Model
	// Route 非空表示这一项是一条路由：Model.ID 就是路由名，调用方用它请求，由网关转给某个上游模型。这时 Upstream 没有意义。
	Route string
}

// Models 返回网关对外提供的全部模型：先列路由（调用方用的就是这些名字），再按上游的配置顺序列它们各自提供的模型。
// 路由和上游模型重名时只列路由：请求这个名字时走的就是它。不同上游之间重名的模型只保留先出现的那个，选上游时选的也是它。
// 暂时问不到模型列表的上游会被跳过。
func (s *Service) Models(ctx context.Context) []ModelEntry {
	out := make([]ModelEntry, 0)
	seen := make(map[string]bool)
	for _, r := range s.routes.List() {
		seen[r.Name] = true
		out = append(out, ModelEntry{Route: r.Name, Model: upstream.Model{ID: r.Name}})
	}
	for _, u := range s.upstreams.List() {
		models, err := s.models.List(ctx, u.ID)
		if err != nil {
			continue
		}
		for _, m := range models {
			if seen[m.ID] {
				continue
			}
			seen[m.ID] = true
			out = append(out, ModelEntry{Upstream: u, Model: m})
		}
	}
	return out
}
