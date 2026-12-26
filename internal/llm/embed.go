package llm

// EmbedRequest 是一次向量请求的中间格式。
type EmbedRequest struct {
	// Model 是模型名。
	Model string
	// Input 是要转成向量的文本，至少一条。
	Input []string
	// Dimensions 是要求输出的向量维数；为 nil 时用模型自己的维数。
	Dimensions *int
}

// EmbedResponse 是一次向量请求的结果。
type EmbedResponse struct {
	// Embeddings 是每个输入对应的向量，顺序和输入一致。
	Embeddings [][]float64
	// Usage 是这次请求消耗的 token 数。
	Usage Usage
}
