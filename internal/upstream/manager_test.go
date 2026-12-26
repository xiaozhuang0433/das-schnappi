package upstream

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestNewManager(t *testing.T) {
	list := []Upstream{
		{ID: "first", Type: TypeOllama, BaseURL: "http://first:11434"},
		{ID: "second", Name: "第二个", Type: TypeOllama, BaseURL: "http://second:11434"},
	}
	m, err := NewManager(list)
	if err != nil {
		t.Fatalf("NewManager() 报错: %v", err)
	}

	got := m.List()
	if !slices.Equal(got, list) {
		t.Errorf("List() 应按配置顺序返回，实际 %+v", got)
	}
	if u, ok := m.Get("second"); !ok || u.Name != "第二个" {
		t.Errorf("Get(\"second\") = %+v, %v", u, ok)
	}
	if _, ok := m.Get("nope"); ok {
		t.Error("Get() 对不存在的 id 应返回 false")
	}
}

func TestNewManager_NoUpstreams(t *testing.T) {
	m, err := NewManager(nil)
	if err != nil {
		t.Fatalf("没有上游是合法配置，不应报错: %v", err)
	}
	list := m.List()
	if list == nil || len(list) != 0 {
		t.Errorf("没有上游时 List() 应返回空的切片（JSON 里是 []），实际 %#v", list)
	}
}

func TestManager_ListIsACopy(t *testing.T) {
	m, err := NewManager([]Upstream{{ID: "a", Type: TypeOllama, BaseURL: "http://a:11434"}})
	if err != nil {
		t.Fatalf("NewManager() 报错: %v", err)
	}

	m.List()[0].ID = "被改掉了"

	if _, ok := m.Get("被改掉了"); ok {
		t.Error("修改 List() 的返回值不应影响管理器内部的上游")
	}
}

func TestNewManager_RejectsBadConfig(t *testing.T) {
	tests := []struct {
		name string
		u    Upstream
		want string
	}{
		{"id 为空", Upstream{Type: TypeOllama, BaseURL: "http://a:11434"}, "id 只能由"},
		{"id 以符号开头", Upstream{ID: "-bad", Type: TypeOllama, BaseURL: "http://a:11434"}, "id 只能由"},
		{"id 带空格和斜杠", Upstream{ID: "my ollama/x", Type: TypeOllama, BaseURL: "http://a:11434"}, "id 只能由"},
		{"id 过长", Upstream{ID: strings.Repeat("a", 65), Type: TypeOllama, BaseURL: "http://a:11434"}, "id 只能由"},
		{"类型为空", Upstream{ID: "a", BaseURL: "http://a:11434"}, "type 必须是 ollama"},
		{"类型不支持", Upstream{ID: "a", Type: "vllm", BaseURL: "http://a:11434"}, "type 必须是 ollama"},
		{"地址为空", Upstream{ID: "a", Type: TypeOllama}, "baseUrl 必须是完整的"},
		{"地址没有协议", Upstream{ID: "a", Type: TypeOllama, BaseURL: "127.0.0.1:11434"}, "baseUrl 必须是完整的"},
		{"地址协议不对", Upstream{ID: "a", Type: TypeOllama, BaseURL: "ftp://a:11434"}, "baseUrl 必须是完整的"},
		{"地址没有主机", Upstream{ID: "a", Type: TypeOllama, BaseURL: "http://"}, "baseUrl 必须是完整的"},
		{"地址带账号密码", Upstream{ID: "a", Type: TypeOllama, BaseURL: "http://user:pass@host:11434"}, "不能带账号密码"},
		{"地址带查询参数", Upstream{ID: "a", Type: TypeOllama, BaseURL: "http://host:11434?x=1"}, "不能带查询参数"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewManager([]Upstream{tt.u})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("错误应包含 %q，实际: %v", tt.want, err)
			}
		})
	}
}

func TestNewManager_RejectsDuplicateID(t *testing.T) {
	list := []Upstream{
		{ID: "same", Type: TypeOllama, BaseURL: "http://a:11434"},
		{ID: "same", Type: TypeOllama, BaseURL: "http://b:11434"},
	}
	_, err := NewManager(list)
	if err == nil || !strings.Contains(err.Error(), `"same" 重复`) {
		t.Fatalf("id 重复应报错并指出是哪个 id，实际: %v", err)
	}
}

func TestNewManager_ErrorPointsToTheBadEntry(t *testing.T) {
	list := []Upstream{
		{ID: "ok", Type: TypeOllama, BaseURL: "http://a:11434"},
		{ID: "broken", Type: "nope", BaseURL: "http://b:11434"},
	}
	_, err := NewManager(list)
	if err == nil || !strings.Contains(err.Error(), "第 2 个") || !strings.Contains(err.Error(), `"broken"`) {
		t.Fatalf("错误应指出第几个、哪个 id 有问题，实际: %v", err)
	}
}

func TestManager_CheckAndListModels(t *testing.T) {
	_, u := newFakeOllama(t)
	m, err := NewManager([]Upstream{u})
	if err != nil {
		t.Fatalf("NewManager() 报错: %v", err)
	}

	status, err := m.Check(context.Background(), "fake")
	if err != nil {
		t.Fatalf("Check() 报错: %v", err)
	}
	if status.Version != "0.5.1" {
		t.Errorf("Version = %q，期望 0.5.1", status.Version)
	}

	models, err := m.ListModels(context.Background(), "fake")
	if err != nil {
		t.Fatalf("ListModels() 报错: %v", err)
	}
	if len(models) != 4 {
		t.Errorf("得到 %d 个模型，期望 4 个", len(models))
	}
}

func TestManager_UnknownID(t *testing.T) {
	m, err := NewManager(nil)
	if err != nil {
		t.Fatalf("NewManager() 报错: %v", err)
	}

	if _, err := m.Check(context.Background(), "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Check() 对不存在的 id 应返回 ErrNotFound，实际: %v", err)
	}
	if _, err := m.ListModels(context.Background(), "ghost"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ListModels() 对不存在的 id 应返回 ErrNotFound，实际: %v", err)
	}
}

func TestDisplayName(t *testing.T) {
	if got := (Upstream{ID: "a", Name: "名字"}).DisplayName(); got != "名字" {
		t.Errorf("有名称时显示名称，实际 %q", got)
	}
	if got := (Upstream{ID: "a"}).DisplayName(); got != "a" {
		t.Errorf("没有名称时显示 id，实际 %q", got)
	}
}

// 在控制台里增删改上游之后马上生效：新加的能用了，删掉的找不到了；换上的一组不合法时什么都不改。
func TestManager_Replace(t *testing.T) {
	a := Upstream{ID: "a", Type: TypeOllama, BaseURL: "http://127.0.0.1:11434"}
	m, err := NewManager([]Upstream{a})
	if err != nil {
		t.Fatalf("NewManager() 报错: %v", err)
	}

	changed := Upstream{ID: "a", Name: "改名", Type: TypeOllama, BaseURL: "http://10.0.0.1:11434"}
	b := Upstream{ID: "b", Type: TypeOllama, BaseURL: "http://10.0.0.2:11434"}
	if err := m.Replace([]Upstream{changed, b}); err != nil {
		t.Fatalf("Replace() 报错: %v", err)
	}
	if got, ok := m.Get("a"); !ok || got != changed {
		t.Errorf("改过的上游应立即生效，实际 %+v（存在: %v）", got, ok)
	}
	list := m.List()
	if len(list) != 2 || list[0].ID != "a" || list[1].ID != "b" {
		t.Errorf("新的一组 = %+v", list)
	}

	if err := m.Replace([]Upstream{b, {ID: "b", Type: TypeOllama, BaseURL: "http://x:1"}}); err == nil {
		t.Fatal("id 重复的一组应报错")
	}
	if err := m.Replace([]Upstream{b, {ID: "c", Type: "nope", BaseURL: "http://x:1"}}); err == nil {
		t.Fatal("类型不认识的一组应报错")
	}
	if list := m.List(); len(list) != 2 {
		t.Errorf("出错之后应保持原来的那组，实际 %+v", list)
	}

	// 全部删掉：一个上游都没有了
	if err := m.Replace(nil); err != nil {
		t.Fatalf("Replace(nil) 报错: %v", err)
	}
	if _, ok := m.Get("a"); ok {
		t.Error("删掉的上游不应当再找得到")
	}
	if list := m.List(); list == nil || len(list) != 0 {
		t.Errorf("没有上游时应返回空列表而不是 nil，实际 %#v", list)
	}
}

func TestManager_LoadedModels(t *testing.T) {
	m, err := NewManager([]Upstream{{ID: "a", Type: TypeOllama, BaseURL: "http://127.0.0.1:1"}})
	if err != nil {
		t.Fatalf("NewManager() 报错: %v", err)
	}
	if _, err := m.LoadedModels(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("没有这个 id 时应返回 ErrNotFound，实际 %v", err)
	}
	// 连不上：原样返回适配器的错误
	if _, err := m.LoadedModels(context.Background(), "a"); !errors.Is(err, ErrUnreachable) {
		t.Errorf("连不上时应返回 ErrUnreachable，实际 %v", err)
	}
}
