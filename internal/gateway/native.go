package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// Version 返回上游的版本号，给 Ollama 写法的 GET /api/version 用（客户端拿它判断连上的是不是一个 Ollama、要不要升级）。
//
// 网关前面可以不止一个上游，版本号没有「一个」的说法：按配置的先后，第一个答得上来的上游的版本号就算。
// 各个上游同时问，谁也不等谁。一个都没有时返回 *llm.Error：没有上游是 503，都问不到是 502（说明里带着各个上游的原因），
// 都答了却没报版本号的也是 502。
func (s *Service) Version(ctx context.Context) (upstreamID, version string, err error) {
	list := s.upstreams.List()
	if len(list) == 0 {
		return "", "", llm.NewError(http.StatusServiceUnavailable, llm.TypeServer, "no_upstream", "网关还没有添加上游")
	}

	type answer struct {
		version string
		err     error
	}
	answers := make([]answer, len(list))
	var wg sync.WaitGroup
	for i, u := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, err := s.upstreams.Check(ctx, u.ID)
			answers[i] = answer{version: status.Version, err: err}
		}()
	}
	wg.Wait()

	var failures []targetFailure
	for i, u := range list {
		if a := answers[i]; a.err != nil {
			if !errors.Is(a.err, upstream.ErrNotFound) {
				// 这期间上游被删了的不算：它已经不在名单上
				failures = append(failures, targetFailure{target: Target{Upstream: u}, err: a.err})
			}
			s.logger.Debug("问不到上游的版本", "upstream", u.ID, "err", a.err.Error())
			continue
		} else if a.version != "" {
			return u.ID, a.version, nil
		}
	}
	if len(failures) == 0 {
		return "", "", llm.NewError(http.StatusBadGateway, llm.TypeUpstream, "upstream_bad_response", "上游答了，但没有报版本号")
	}
	out := translateUpstream(failures[0].err, failures[0].target)
	if len(failures) == 1 {
		return "", "", out
	}
	// 多个上游都没答上来：按第一个的说，其余的原因附在后面
	var e *llm.Error
	if errors.As(out, &e) {
		parts := make([]string, 0, len(failures)-1)
		for _, f := range failures[1:] {
			parts = append(parts, f.target.Upstream.ID+": "+brief(f.err.Error(), failureBriefLen))
		}
		joined := *e
		joined.Message = fmt.Sprintf("%s（其余上游也问过了，同样没有答上来：%s）", e.Message, strings.Join(parts, "；"))
		out = &joined
	}
	return "", "", out
}

// LoadedModels 返回各个上游此刻加载着的模型（Ollama 写法的 GET /api/ps），按上游的配置先后排，每一项是上游原样的条目：
// 网关不解释它，名字也是上游那边的模型名（不是路由名）。
// 这是看现状的接口：不报加载着的模型的上游、暂时问不到的上游，都跳过，不因为其中一个不在线就整个失败。
func (s *Service) LoadedModels(ctx context.Context) []json.RawMessage {
	var out []json.RawMessage
	for _, u := range s.upstreams.List() {
		loaded, err := s.upstreams.LoadedModels(ctx, u.ID)
		if err != nil {
			s.logger.Debug("问不到上游加载着的模型", "upstream", u.ID, "err", err.Error())
			continue
		}
		out = append(out, loaded...)
	}
	return out
}
