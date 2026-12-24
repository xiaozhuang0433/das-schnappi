package gateway

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// modelCacheTTL 是模型列表的缓存时间。选上游和 /v1/models 都要用到模型列表，
// 而向每个上游各问一次是有开销的，所以短时间内重复用同一份。
const modelCacheTTL = 30 * time.Second

// modelIndex 缓存各上游的模型列表。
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
	if models, ok := ix.fresh(id); ok {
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
		if had {
			return last.models, nil
		}
		return nil, err
	}

	ix.mu.Lock()
	ix.entries[id] = cachedModels{models: models, fetched: ix.now()}
	ix.mu.Unlock()
	return models, nil
}

// fresh 返回还没过期的缓存；没有或者过期了时 ok 为 false。
func (ix *modelIndex) fresh(id string) ([]upstream.Model, bool) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	entry, ok := ix.entries[id]
	if !ok || ix.now().Sub(entry.fetched) >= ix.ttl {
		return nil, false
	}
	return entry.models, true
}

// ModelEntry 是模型列表里的一项：一个上游提供的一个模型。
type ModelEntry struct {
	Upstream upstream.Upstream
	Model    upstream.Model
}

// Models 返回全部上游提供的模型，按上游的配置顺序排列。
// 不同上游之间重名的模型只保留先出现的那个：选上游时选的也是它。
// 暂时问不到模型列表的上游会被跳过。
func (s *Service) Models(ctx context.Context) []ModelEntry {
	out := make([]ModelEntry, 0)
	seen := make(map[string]bool)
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
