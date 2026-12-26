package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/routing"
	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// ---- Anthropic 写法的对话接口（/v1/messages）----

// messageReq 写一个 Anthropic 写法的对话请求的简写。
func messageReq(model string, stream bool) *llm.RelayRequest {
	fields := map[string]json.RawMessage{
		"max_tokens": []byte(`64`),
		"messages":   []byte(`[{"role":"user","content":"你好"}]`),
		"system":     []byte(`"回答要短"`),
	}
	if stream {
		fields["stream"] = []byte(`true`)
	}
	return &llm.RelayRequest{Endpoint: llm.EndpointMessages, Model: model, Stream: stream, Fields: fields}
}

// 模型名命中路由时交给路由的目标，模型名换成上游那边的；应答原样交回，不留转换记录。
func TestRelay_Messages_NonStream(t *testing.T) {
	f := newFakeChat(t, nil, "real-model")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{f.upstream("a")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "real-model", 1)}})

	call, body, err := relayOnce(context.Background(), s, messageReq("chat", false), "REQ-M")

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if call == nil || call.Target.Upstream.ID != "a" || call.Target.Model != "real-model" {
		t.Fatalf("应答的目标不符合预期，实际 %+v", call)
	}
	if body != messageObject("好的") {
		t.Errorf("应答应原样交回，实际 %s", body)
	}
	// 请求只换了模型名（顶层的字段按名字排了先后）
	if got := f.messages(); len(got) != 1 || got[0].Model != "real-model" ||
		got[0].Body != `{"max_tokens":64,"messages":[{"role":"user","content":"你好"}],"model":"real-model","system":"回答要短"}` {
		t.Errorf("上游应收到的请求不符合预期: %+v", got)
	}
	if records := s.Records(); len(records) != 0 {
		t.Errorf("messages 不做结构转换，不应留转换记录，实际 %+v", records)
	}
}

func TestRelay_Messages_Stream(t *testing.T) {
	f := newFakeChat(t, nil, "m")
	s, _ := newService(t, f.upstream("a"))

	_, body, err := relayOnce(context.Background(), s, messageReq("m", true), "")

	if err != nil {
		t.Fatalf("Relay() 报错: %v", err)
	}
	if want := strings.Join(messageLines("好的"), ""); body != want {
		t.Errorf("流应原样交出\n实际 %q\n期望 %q", body, want)
	}
	if got := f.messages(); len(got) != 1 || !got[0].Stream {
		t.Errorf("上游应收到流式请求，实际 %+v", got)
	}
}

// 流式：第一个事件就是一条错误时还什么都没交出去，换下一个目标；输出过内容之后才出错的，不换。
func TestRelay_Messages_Failover(t *testing.T) {
	a := newFakeChat(t, nil, "m")
	a.message = func(w http.ResponseWriter, _ bool) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, messageErrorEvent)
	}
	b := newFakeChat(t, nil, "m")
	c := newFakeChat(t, nil, "m")
	// 输出过两个事件之后，没有 message_stop 就断了
	c.message = func(w http.ResponseWriter, _ bool) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, strings.Join(messageLines("好的")[:6], ""))
	}
	d := newFakeChat(t, nil, "m")
	s := newRouted(t, func(int) int { return 0 }, []upstream.Upstream{a.upstream("a"), b.upstream("b"), c.upstream("c"), d.upstream("d")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("a", "", 1), target("b", "", 1), target("c", "", 1), target("d", "", 1)}})

	call, body, err := relayOnce(context.Background(), s, messageReq("chat", true), "")
	if err != nil {
		t.Fatalf("第一个目标在流的开头报错时应换到第二个，实际报错: %v", err)
	}
	if call == nil || call.Target.Upstream.ID != "b" || body != strings.Join(messageLines("好的"), "") {
		t.Errorf("应由第二个目标应答，实际 %+v，交出 %q", call, body)
	}

	// 只留 c 和 d：c 输出过内容之后断了，换了也没法从头再来
	s = newRouted(t, func(int) int { return 0 }, []upstream.Upstream{c.upstream("c"), d.upstream("d")},
		routing.Route{Name: "chat", Targets: []routing.Target{target("c", "", 1), target("d", "", 1)}})
	call, body, err = relayOnce(context.Background(), s, messageReq("chat", true), "")

	wantError(t, err, http.StatusBadGateway, "upstream_bad_response")
	var e *llm.Error
	if errors.As(err, &e) && !strings.Contains(e.Message, "上游 c 的响应不是预期的格式: 上游的流在没有 message_stop 这个收尾事件的情况下就断了") {
		t.Errorf("说明应指出是哪个上游、怎么断的，实际 %q", e.Message)
	}
	if call == nil || call.Target.Upstream.ID != "c" || body != strings.Join(messageLines("好的")[:6], "") {
		t.Errorf("出错之前交出去的内容收不回来，实际 %+v，交出 %q", call, body)
	}
	if len(d.messages()) != 0 {
		t.Errorf("输出过内容之后不应换目标，实际上游 d 收到 %d 个请求", len(d.messages()))
	}
}
