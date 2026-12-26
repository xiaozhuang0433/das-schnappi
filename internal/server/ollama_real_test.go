package server

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xiaozhuang0433/das-schnappi/internal/upstream"
)

// 真的起一个 HTTP 服务看两件 httptest 的记录器看不出的事：Ollama 写法的流是读到一行交一行（不是攒到最后一起交）；
// HEAD 请求的应答和 Ollama 自己的做法一样——只有响应头，Content-Length 是本该有的应答体的长度，没有应答体。
func TestOllama_RealHTTP(t *testing.T) {
	// 假的上游在对话上交出第一行之后先停着，等测试放行再写剩下的：看得出网关是不是把第一行立刻交出去了
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseNow := func() { releaseOnce.Do(func() { close(release) }) }
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case ollamaVersionPath:
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, `{"version":"0.40.23"}`)
		default:
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = io.WriteString(w, chatLines("qwen2.5:7b")[0])
			w.(http.Flusher).Flush()
			<-release
			_, _ = io.WriteString(w, strings.Join(chatLines("qwen2.5:7b")[1:], ""))
		}
	}))
	defer up.Close()
	// 测试失败提前返回时也要放行：否则假上游的处理函数一直停着，上面那句 Close 就收不回来
	defer releaseNow()
	srv := httptest.NewServer(New(testOptions(settingsWithUpstreams(t,
		upstream.Upstream{ID: "fake", Type: upstream.TypeOllama, BaseURL: up.URL}))).Handler())
	defer srv.Close()

	resp, err := srv.Client().Post(srv.URL+ollamaChatPath, "application/json", strings.NewReader(`{"model":"qwen2.5:7b","messages":[{"role":"user","content":"你好"}]}`))
	if err != nil {
		t.Fatalf("发请求: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/x-ndjson" {
		t.Errorf("应为 200 application/x-ndjson，实际 %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	reader := bufio.NewReader(resp.Body)
	type read struct {
		text string
		err  error
	}
	first := make(chan read, 1)
	go func() {
		text, err := reader.ReadString('\n')
		first <- read{text, err}
	}()
	select {
	case got := <-first:
		if got.err != nil || got.text != chatLines("qwen2.5:7b")[0] {
			t.Errorf("第一行不符合预期: %v %q", got.err, got.text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("上游交出第一行之后网关应立刻交出去：上游还没写完的这 5 秒里，调用方一行都没收到")
	}
	releaseNow()
	rest, err := io.ReadAll(reader)
	if err != nil || string(rest) != strings.Join(chatLines("qwen2.5:7b")[1:], "") {
		t.Errorf("剩下的不符合预期: %v %q", err, rest)
	}

	// HEAD：只有响应头；Content-Length 写的是本该有的应答体的长度（按 HEAD 的规矩，调用方不会去等它）
	get, err := srv.Client().Get(srv.URL + ollamaVersionPath)
	if err != nil {
		t.Fatalf("发请求: %v", err)
	}
	getBody, _ := io.ReadAll(get.Body)
	get.Body.Close()
	head, err := srv.Client().Head(srv.URL + ollamaVersionPath)
	if err != nil {
		t.Fatalf("发请求: %v", err)
	}
	headBody, _ := io.ReadAll(head.Body)
	head.Body.Close()

	if get.StatusCode != http.StatusOK || head.StatusCode != http.StatusOK || len(headBody) != 0 {
		t.Errorf("GET、HEAD 都应是 200，HEAD 没有应答体，实际 GET %d、HEAD %d %q", get.StatusCode, head.StatusCode, headBody)
	}
	if head.ContentLength != int64(len(getBody)) || head.Header.Get("Content-Type") != get.Header.Get("Content-Type") {
		t.Errorf("HEAD 的响应头不符合预期: Content-Length %d（GET 的应答体 %d 字节），Content-Type %q（GET 是 %q）",
			head.ContentLength, len(getBody), head.Header.Get("Content-Type"), get.Header.Get("Content-Type"))
	}
}
