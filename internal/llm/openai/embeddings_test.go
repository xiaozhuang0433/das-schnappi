package openai

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/xiaozhuang0433/das-schnappi/internal/llm"
)

func TestDecodeEmbedRequest(t *testing.T) {
	body := `{
		"model": "nomic-embed-text",
		"input": ["你好", "再见"],
		"encoding_format": "base64",
		"dimensions": 256,
		"user": "u-1"
	}`

	req, format, err := DecodeEmbedRequest([]byte(body))

	if err != nil {
		t.Fatalf("DecodeEmbedRequest() 报错: %v", err)
	}
	want := &llm.EmbedRequest{Model: "nomic-embed-text", Input: []string{"你好", "再见"}, Dimensions: i(256)}
	if !reflect.DeepEqual(req, want) {
		t.Errorf("解析结果不符合预期:\n实际 %+v\n期望 %+v", req, want)
	}
	if format != EncodingBase64 {
		t.Errorf("encoding_format = %d，期望 base64", format)
	}
}

func TestDecodeEmbedRequest_AcceptsVariants(t *testing.T) {
	const base = `"model":"m"`
	many := `"` + strings.Repeat("a", 10) + `"`
	tests := []struct {
		name  string
		body  string
		check func(t *testing.T, req *llm.EmbedRequest, format EncodingFormat)
	}{
		{
			name: "input 是单个字符串",
			body: `{` + base + `,"input":"你好"}`,
			check: func(t *testing.T, req *llm.EmbedRequest, _ EncodingFormat) {
				if !reflect.DeepEqual(req.Input, []string{"你好"}) {
					t.Errorf("Input = %#v，期望 [你好]", req.Input)
				}
			},
		},
		{
			name: "input 只有一条",
			body: `{` + base + `,"input":["你好"]}`,
			check: func(t *testing.T, req *llm.EmbedRequest, _ EncodingFormat) {
				if !reflect.DeepEqual(req.Input, []string{"你好"}) {
					t.Errorf("Input = %#v，期望 [你好]", req.Input)
				}
			},
		},
		{
			name: "input 里可以有空字符串",
			body: `{` + base + `,"input":["","你好"]}`,
			check: func(t *testing.T, req *llm.EmbedRequest, _ EncodingFormat) {
				if !reflect.DeepEqual(req.Input, []string{"", "你好"}) {
					t.Errorf("Input = %#v，期望 [\"\", 你好]", req.Input)
				}
			},
		},
		{
			name: "一次 2048 条是上限",
			body: `{` + base + `,"input":[` + strings.TrimSuffix(strings.Repeat(many+",", 2048), ",") + `]}`,
			check: func(t *testing.T, req *llm.EmbedRequest, _ EncodingFormat) {
				if len(req.Input) != 2048 {
					t.Errorf("Input 有 %d 条，期望 2048 条", len(req.Input))
				}
			},
		},
		{
			name: "encoding_format 没写时是 float",
			body: `{` + base + `,"input":"你好"}`,
			check: func(t *testing.T, _ *llm.EmbedRequest, format EncodingFormat) {
				if format != EncodingFloat {
					t.Errorf("encoding_format = %d，期望 float", format)
				}
			},
		},
		{
			name: "encoding_format 是 null",
			body: `{` + base + `,"input":"你好","encoding_format":null}`,
			check: func(t *testing.T, _ *llm.EmbedRequest, format EncodingFormat) {
				if format != EncodingFloat {
					t.Errorf("encoding_format = %d，期望 float", format)
				}
			},
		},
		{
			name: "encoding_format 是 float",
			body: `{` + base + `,"input":"你好","encoding_format":"float"}`,
			check: func(t *testing.T, _ *llm.EmbedRequest, format EncodingFormat) {
				if format != EncodingFloat {
					t.Errorf("encoding_format = %d，期望 float", format)
				}
			},
		},
		{
			name: "dimensions 没写",
			body: `{` + base + `,"input":"你好"}`,
			check: func(t *testing.T, req *llm.EmbedRequest, _ EncodingFormat) {
				if req.Dimensions != nil {
					t.Errorf("没写 dimensions 时应为 nil，实际 %v", *req.Dimensions)
				}
			},
		},
		{
			name: "dimensions 是 null",
			body: `{` + base + `,"input":"你好","dimensions":null}`,
			check: func(t *testing.T, req *llm.EmbedRequest, _ EncodingFormat) {
				if req.Dimensions != nil {
					t.Errorf("dimensions 为 null 时应为 nil，实际 %v", *req.Dimensions)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, format, err := DecodeEmbedRequest([]byte(tt.body))
			if err != nil {
				t.Fatalf("不应报错: %v", err)
			}
			if req.Model != "m" {
				t.Errorf("Model = %q，期望 m", req.Model)
			}
			tt.check(t, req, format)
		})
	}
}

func TestDecodeEmbedRequest_Rejects(t *testing.T) {
	const base = `"model":"m"`
	const inputs = `"input":["你好","再见"]`
	// many 是 2049 条输入：比上限多一条
	many := `"` + strings.Repeat("a", 10) + `"`
	tooMany := `[` + strings.TrimSuffix(strings.Repeat(many+",", 2049), ",") + `]`
	tests := []struct {
		name  string
		body  string
		want  string // 错误说明里应包含的内容
		param string
		code  string
	}{
		{"不是 JSON", `{model: m}`, "不是合法的 JSON", "", "invalid_json"},
		{"请求体是空的", ``, "不是合法的 JSON", "", "invalid_json"},
		{"不是对象", `["你好"]`, "必须是一个 JSON 对象", "", "invalid_json"},
		{"缺 model", `{"input":"你好"}`, "必须提供 model", "model", ""},
		{"model 是空的", `{"model":"","input":"你好"}`, "必须提供 model", "model", ""},
		{"缺 input", `{` + base + `}`, "必须提供 input", "input", ""},
		{"input 是 null", `{` + base + `,"input":null}`, "必须提供 input", "input", ""},
		{"input 是空数组", `{` + base + `,"input":[]}`, "input 不能是空数组", "input", ""},
		{"输入太多", `{` + base + `,"input":` + tooMany + `}`, "一次最多 2048 条输入，当前是 2049 条", "input", ""},
		{"input 是数字", `{` + base + `,"input":42}`, "参数 input 必须是字符串或者字符串数组", "input", ""},
		{"input 是对象", `{` + base + `,"input":{"text":"你好"}}`, "参数 input 必须是字符串或者字符串数组", "input", ""},
		{"input 是 token 数组", `{` + base + `,"input":[1212,318,257]}`, "暂不支持 token 数组形式的 input", "input", "unsupported"},
		{"input 是 token 数组的数组", `{` + base + `,"input":[[1212,318],[257,1332]]}`, "暂不支持 token 数组形式的 input", "input", "unsupported"},
		{"字符串里混着 token 数组", `{` + base + `,"input":["你好",[1212,318]]}`, "暂不支持 token 数组形式的 input", "input", "unsupported"},
		{"数组里有 null", `{` + base + `,"input":["你好",null]}`, "每一项必须是字符串", "input[1]", ""},
		{"数组里有对象", `{` + base + `,"input":[{"text":"你好"}]}`, "每一项必须是字符串", "input[0]", ""},
		{"参数拼错", `{` + base + `,` + inputs + `,"dimenstions":256}`, "无法识别的参数: dimenstions", "dimenstions", ""},
		{"dimensions 是 0", `{` + base + `,` + inputs + `,"dimensions":0}`, "不小于 1 的整数", "dimensions", ""},
		{"dimensions 是负数", `{` + base + `,` + inputs + `,"dimensions":-8}`, "不小于 1 的整数", "dimensions", ""},
		{"dimensions 不是整数", `{` + base + `,` + inputs + `,"dimensions":1.5}`, "参数 dimensions 的类型不对", "dimensions", ""},
		{"dimensions 是字符串", `{` + base + `,` + inputs + `,"dimensions":"256"}`, "参数 dimensions 的类型不对", "dimensions", ""},
		{"encoding_format 不认识", `{` + base + `,` + inputs + `,"encoding_format":"hex"}`, "参数 encoding_format 必须是 float 或 base64", "encoding_format", ""},
		{"encoding_format 类型不对", `{` + base + `,` + inputs + `,"encoding_format":1}`, "参数 encoding_format 的类型不对", "encoding_format", ""},
		{"input 类型不对时不先报条数", `{` + base + `,"input":[1,2]}`, "暂不支持 token 数组形式的 input", "input", "unsupported"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, _, err := DecodeEmbedRequest([]byte(tt.body))
			if err == nil {
				t.Fatalf("期望报错，实际解析出了 %+v", req)
			}
			var e *llm.Error
			if !errorsAs(err, &e) {
				t.Fatalf("应返回 *llm.Error，实际 %T: %v", err, err)
			}
			if e.Status != 400 || !strings.Contains(e.Message, tt.want) || e.Param != tt.param || e.Code != tt.code {
				t.Errorf("错误不符合预期:\n实际 status=%d param=%q code=%q %q\n期望 param=%q code=%q 包含 %q",
					e.Status, e.Param, e.Code, e.Message, tt.param, tt.code, tt.want)
			}
		})
	}
}

func TestNewEmbeddingList_Float(t *testing.T) {
	res := &llm.EmbedResponse{
		Embeddings: [][]float64{{0.1, -2.5, 3}, {0.5}},
		Usage:      llm.Usage{PromptTokens: 8, TotalTokens: 8},
	}

	got, err := json.Marshal(NewEmbeddingList("m", res, EncodingFloat))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"object":"list","data":[{"object":"embedding","embedding":[0.1,-2.5,3],"index":0},` +
		`{"object":"embedding","embedding":[0.5],"index":1}],"model":"m","usage":{"prompt_tokens":8,"total_tokens":8}}`
	if string(got) != want {
		t.Errorf("编码结果不符合预期:\n实际 %s\n期望 %s", got, want)
	}
}

func TestNewEmbeddingList_Base64(t *testing.T) {
	vector := []float64{0.1, -2.5, 3, 1e-8}
	res := &llm.EmbedResponse{Embeddings: [][]float64{vector}}

	got, err := json.Marshal(NewEmbeddingList("m", res, EncodingBase64))
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Data []struct {
			Embedding json.RawMessage `json:"embedding"`
			Index     int             `json:"index"`
		} `json:"data"`
	}
	if err := json.Unmarshal(got, &decoded); err != nil || len(decoded.Data) != 1 {
		t.Fatalf("应答不符合预期: %s（%v）", got, err)
	}
	// 向量是一个字符串，不是数组
	var text string
	if json.Unmarshal(decoded.Data[0].Embedding, &text) != nil || text == "" {
		t.Fatalf("base64 时向量应是字符串，实际 %s", decoded.Data[0].Embedding)
	}

	// 换一种办法再算一遍：每个数按小端的 float32 排
	var buf bytes.Buffer
	for _, v := range []float32{0.1, -2.5, 3, 1e-8} {
		if err := binary.Write(&buf, binary.LittleEndian, v); err != nil {
			t.Fatal(err)
		}
	}
	if want := base64.StdEncoding.EncodeToString(buf.Bytes()); text != want {
		t.Errorf("base64 不符合预期:\n实际 %s\n期望 %s", text, want)
	}

	// 解回来是原来的数（按 float32 的精度）
	raw, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	var back []float32
	for len(raw) >= 4 {
		back = append(back, math.Float32frombits(binary.LittleEndian.Uint32(raw[:4])))
		raw = raw[4:]
	}
	for i, v := range back {
		if v != float32(vector[i]) {
			t.Errorf("第 %d 个数解回来是 %v，期望 %v", i+1, v, float32(vector[i]))
		}
	}
}

func TestNewEmbeddingList_Empty(t *testing.T) {
	got, err := json.Marshal(NewEmbeddingList("m", &llm.EmbedResponse{}, EncodingFloat))
	if err != nil {
		t.Fatal(err)
	}
	// 没有结果时 data 是空数组，不是 null
	want := `{"object":"list","data":[],"model":"m","usage":{"prompt_tokens":0,"total_tokens":0}}`
	if string(got) != want {
		t.Errorf("编码结果不符合预期:\n实际 %s\n期望 %s", got, want)
	}
}
