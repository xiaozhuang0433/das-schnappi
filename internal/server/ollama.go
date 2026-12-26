package server

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/xiaozhuang0433/das-schnappi/internal/gateway"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
	"github.com/xiaozhuang0433/das-schnappi/internal/llm/ollama"
)

// Ollama 写法的接口，给只会说 Ollama 格式的客户端用（Open WebUI 这些）：把网关当成一台 Ollama 来连，
// 模型名可以用路由名，鉴权和别的数据面接口一样靠调用密钥。应答和错误都按 Ollama 的写法。
//
// 对话、生成、向量、模型详情四个按模型名选去处之后原样转发（见 relayOllama）；
// 模型列表、版本、加载着的模型三个由网关自己应答。管理模型的接口（/api/pull 这些）不在这里，照旧 404。
const (
	ollamaChatPath     = "/api/chat"
	ollamaGeneratePath = "/api/generate"
	ollamaEmbedPath    = "/api/embed"
	ollamaShowPath     = "/api/show"
	ollamaTagsPath     = "/api/tags"
	ollamaVersionPath  = "/api/version"
	ollamaPsPath       = "/api/ps"
)

// ollamaPaths 是开放了的 Ollama 写法的接口。它们在 /api/ 下，是数据面的（靠调用密钥鉴权），和管理接口是两套。
var ollamaPaths = []string{
	ollamaChatPath, ollamaGeneratePath, ollamaEmbedPath, ollamaShowPath,
	ollamaTagsPath, ollamaVersionPath, ollamaPsPath,
}

// handleOllamaChat 是 POST /api/chat：Ollama 写法的对话，原样转发给上游。
// 网关只看 model 和 stream（没写就是流式，Ollama 的默认值）。messages、tools、options、think、keep_alive 这些原样交给上游；
// **messages 不做结构转换**：Ollama 写法的消息转换规则还不认识，和 /v1/messages 一样等定（见文档）。
// 应答原样交回：流式是一行一个 JSON 对象，以 done 为 true 的一行收尾；经路由转发时每一行里的模型名换回路由名。
func (s *Server) handleOllamaChat(w http.ResponseWriter, r *http.Request) {
	s.relayOllama(w, r, llm.EndpointOllamaChat)
}

// handleOllamaGenerate 是 POST /api/generate：Ollama 写法的生成（给一段提示，模型接着往下写），原样转发给上游。
// 和 /api/chat 一样只看 model 和 stream，应答也是一行一个 JSON 对象。
func (s *Server) handleOllamaGenerate(w http.ResponseWriter, r *http.Request) {
	s.relayOllama(w, r, llm.EndpointOllamaGenerate)
}

// handleOllamaEmbed 是 POST /api/embed：Ollama 写法的向量，原样转发给上游。不是流式的，网关只看 model。
func (s *Server) handleOllamaEmbed(w http.ResponseWriter, r *http.Request) {
	s.relayOllama(w, r, llm.EndpointOllamaEmbed)
}

// handleOllamaShow 是 POST /api/show：查一个模型的详情，原样转发给上游（可以用路由名）。
// 网关只看要查哪个模型：先看 model，没有再看旧写法的 name；发给上游时写进 model。应答原样交回，里面没有模型名可换。
func (s *Server) handleOllamaShow(w http.ResponseWriter, r *http.Request) {
	s.relayOllama(w, r, llm.EndpointOllamaShow)
}

// relayOllama 是 Ollama 写法的四个转发接口共用的处理过程：读出请求体、解析、交给网关、把应答写给调用方。
// 和别的原样转发的接口一样走 relay：按模型名选去处（可以是路由名）、出错时换目标、要带调用密钥。
func (s *Server) relayOllama(w http.ResponseWriter, r *http.Request, endpoint llm.Endpoint) {
	body, err := readBody(w, r, maxBody)
	if err != nil {
		s.writeForwardError(w, r, ollamaFormat, nil, err, false)
		return
	}
	req, err := ollama.DecodeRequest(body, endpoint)
	if err != nil {
		s.writeForwardError(w, r, ollamaFormat, nil, err, false)
		return
	}
	s.relay(w, r, ollamaFormat, req)
}

// ollamaModelList 把各个条目拼成 Ollama 的模型列表（/api/tags、/api/ps）的应答体。
// 条目原样写进去，不重新编码：上游写法里的空白、字段的先后、转义的方式都留着。
func ollamaModelList(entries []json.RawMessage) []byte {
	out := bytes.NewBufferString(`{"models":[`)
	for i, e := range entries {
		if i > 0 {
			out.WriteByte(',')
		}
		// 条目两头多余的空白不留（它不是上游写的，是解码时可能带上的）
		out.Write(bytes.TrimSpace(e))
	}
	out.WriteString("]}")
	return out.Bytes()
}

// ollamaVersionBody 是 GET /api/version 的应答体。
type ollamaVersionBody struct {
	Version string `json:"version"`
}

// handleOllamaTags 是 GET /api/tags（HEAD 也一样）：网关对外提供的全部模型，Ollama 的写法。
// 名单和取舍跟 GET /v1/models 一致：路由排在前面，其余是各上游提供的模型，暂时问不到模型列表的上游会被跳过。
// 路由是网关自己的名字，条目里只有 name 和 model；上游的模型是上游的列表里那一项的原样写法。
func (s *Server) handleOllamaTags(w http.ResponseWriter, r *http.Request) {
	entries := s.gateway.Models(r.Context())
	models := make([]json.RawMessage, 0, len(entries))
	for _, e := range entries {
		models = append(models, ollamaModelEntry(e))
	}
	writeJSONBody(w, http.StatusOK, ollamaModelList(models))
}

// ollamaModelEntry 是一个模型在 Ollama 的模型列表里的那一项。
// 上游的模型照抄上游列表里的那一项（上游没给、或者给的不是一个 JSON 对象时按整理过的字段拼一个）；路由是网关自己的名字，只写名字。
func ollamaModelEntry(e gateway.ModelEntry) json.RawMessage {
	if e.Route != "" {
		out, _ := json.Marshal(struct {
			Name   string            `json:"name"`
			Model  string            `json:"model"`
			Detail map[string]string `json:"details"`
		}{Name: e.Model.ID, Model: e.Model.ID, Detail: map[string]string{}})
		return out
	}
	if raw := bytes.TrimSpace(json.RawMessage(e.Model.Raw)); json.Valid(raw) && len(raw) > 0 && raw[0] == '{' {
		return raw
	}
	entry := map[string]any{"name": e.Model.ID, "model": e.Model.ID, "size": e.Model.SizeBytes, "details": map[string]string{}}
	if !e.Model.ModifiedAt.IsZero() {
		entry["modified_at"] = e.Model.ModifiedAt
	}
	for key, value := range map[string]string{"family": e.Model.Family, "parameter_size": e.Model.ParameterSize, "quantization_level": e.Model.Quantization} {
		if value != "" {
			entry["details"].(map[string]string)[key] = value
		}
	}
	out, _ := json.Marshal(entry)
	return out
}

// handleOllamaVersion 是 GET /api/version（HEAD 也一样）：上游的版本号。哪个上游答的写在 X-Schnappi-Upstream 响应头里。
// 有多个上游时是配置顺序里第一个答得上来的（见 gateway.Service.Version）。
func (s *Server) handleOllamaVersion(w http.ResponseWriter, r *http.Request) {
	upstreamID, version, err := s.gateway.Version(r.Context())
	if err != nil {
		status, body := ollama.ErrorBody(err)
		s.logForwardError(upstreamID, "", err, status)
		writeJSON(w, status, body)
		return
	}
	w.Header().Set(upstreamHeader, upstreamID)
	writeJSON(w, http.StatusOK, ollamaVersionBody{Version: version})
}

// handleOllamaPs 是 GET /api/ps：各个上游此刻加载着的模型，Ollama 的写法，按上游的配置先后合在一起。
// 每一项是上游原样的条目，名字是上游那边的模型名。问不到的上游被跳过。
func (s *Server) handleOllamaPs(w http.ResponseWriter, r *http.Request) {
	writeJSONBody(w, http.StatusOK, ollamaModelList(s.gateway.LoadedModels(r.Context())))
}
