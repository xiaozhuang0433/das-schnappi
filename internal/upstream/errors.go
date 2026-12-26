package upstream

import "errors"

// 和上游通信时可能出的四类错。用 errors.Is 判断，比如 errors.Is(err, upstream.ErrUnreachable)。
var (
	// ErrUnreachable 表示请求没有到达上游，或者中途断了：连不上、超时、被取消。
	ErrUnreachable = errors.New("连不上上游")
	// ErrUpstream 表示上游收到了请求，但返回了错误。
	ErrUpstream = errors.New("上游返回了错误")
	// ErrBadResponse 表示上游应答了，但内容和预期的格式对不上。
	ErrBadResponse = errors.New("上游的响应格式不对")
	// ErrUnsupported 表示这类上游没有这个接口（比如 Ollama 没有重排）：请求没有发出去，换一个目标可能就有了。
	ErrUnsupported = errors.New("上游不支持这个接口")
)

// Error 是和上游通信时出的错。
type Error struct {
	// Kind 是四类错之一：ErrUnreachable、ErrUpstream、ErrBadResponse、ErrUnsupported。
	Kind error
	// Status 是上游返回的 HTTP 状态码；不是这类错时为 0。
	Status int
	// UpstreamMessage 是上游在响应体里给出的说明。
	UpstreamMessage string
	// Message 是给使用者看的完整说明。
	Message string
	// Err 是底层的错误，比如 context.Canceled；没有时为 nil。
	Err error
}

func (e *Error) Error() string {
	return e.Message
}

// Unwrap 交出底层的错误，让 errors.Is(err, context.Canceled) 这类判断能用。
func (e *Error) Unwrap() error {
	return e.Err
}

// Is 让 errors.Is 能按 Kind 判断，比如 errors.Is(err, ErrUpstream)。
func (e *Error) Is(target error) bool {
	return target == e.Kind
}
