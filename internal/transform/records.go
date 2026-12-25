package transform

import (
	"sync"
	"time"
)

// Record 是一次请求的转换记录。只记结构（角色序列和改动说明），不记消息内容。
type Record struct {
	Time time.Time
	// RequestID 是这次请求的 ID，和访问日志、X-Request-Id 响应头里的是同一个。
	RequestID string
	// Requested 是调用方请求的模型名。经路由转发、路由名和上游模型名不一样时，它和 Model 不同。
	Requested string
	// Model 是这次请求在上游那边使用的模型名。
	Model string
	// Route 是这次请求命中的路由名；按模型名直接找上游时为空。
	Route    string
	Family   string
	Upstream string
	Before   string
	After    string
	Changes  []Change
	// Error 是这次尝试失败的原因；请求发出去并成功时为空。经路由转发时一次请求会有好几条记录，
	// 每个试过的目标一条，失败的记录带着它失败的原因。
	Error string
}

// Records 是转换记录的环形缓冲：只留最近的一批，存在内存里，网关重启后清空。
type Records struct {
	mu       sync.Mutex
	capacity int
	// items 按从旧到新排列。
	items []Record
}

// NewRecords 建立一个最多保留 capacity 条记录的缓冲。
func NewRecords(capacity int) *Records {
	if capacity < 1 {
		capacity = 1
	}
	return &Records{capacity: capacity}
}

// Add 记下一条转换记录；缓冲满了就挤掉最旧的一条。rec 没有时间时用当前时间。
func (r *Records) Add(rec Record) {
	if rec.Time.IsZero() {
		rec.Time = time.Now()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.items) < r.capacity {
		r.items = append(r.items, rec)
		return
	}
	copy(r.items, r.items[1:])
	r.items[len(r.items)-1] = rec
}

// Fail 给一次失败的尝试记下原因：记在 requestID 这次请求发给 upstream 的那条记录上。
// 找不到对应的记录时什么都不做。
func (r *Records) Fail(requestID, upstream, message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := len(r.items) - 1; i >= 0; i-- {
		if r.items[i].RequestID == requestID && r.items[i].Upstream == upstream {
			r.items[i].Error = message
			return
		}
	}
}

// List 返回全部记录，最新的在前。
func (r *Records) List() []Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Record, 0, len(r.items))
	for i := len(r.items) - 1; i >= 0; i-- {
		out = append(out, r.items[i])
	}
	return out
}
